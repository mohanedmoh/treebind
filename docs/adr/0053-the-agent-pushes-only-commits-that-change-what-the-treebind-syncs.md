# 0053. The agent pushes only commits that change what the Treebind syncs

- Status: accepted
- Date: 2026-11-29
- Issue: #89
- Extends: [ADR 0022](0022-the-agent-decides-what-it-syncs-with-gitignore-patterns-of-its-own.md), with a rule of its own,
  [ADR 0033](0033-the-agent-pushes-the-commits-as-a-fast-forward-and-is-ready-after-its-first-push.md), with a check before the
  push, and [ADR 0045](0045-the-agent-takes-back-a-state-directory-that-a-walk-for-fsgroup-opened.md), whose follow-up for a
  planted commit or index entry this is

## Context

The agent pushes with its own credentials what the branch of its checkout has and the repository lacks. ADR 0045 records that
the state directory on the claim can have been open to a group for a while, and that a member of the group could then have moved
the branch to a commit of its own, or added an index entry of any path or mode that the next commit takes. The agent would push
that commit as a fast-forward, with files outside `spec.paths` and outside `spec.repository.path`: the workflows of a monorepo,
whose host runs them with the repository's secrets, or a `.gitmodules` that every recursive clone follows. What a member of the
group can do inside the synced scope is no more than writing the synced files, which is accepted. Outside it is not.

Two more things decide the shape. Even inside the scope of a Treebind that syncs a whole repository, a few names at its top are
not the application's data but tell the host or a clone what to run or to fetch. And Git sends what the repository's branch
lacks, which the repository says when the push starts, and not what the tracking ref `refs/remotes/origin/<branch>` says, which
is a file of the state directory.

## Decision

### What may be pushed

The scope of a push is what the scan may commit: the `paths.Filter` that the scan is given (the rules that hold whatever the
spec says, then `spec.paths`), and for `spec.repository.path` the directory, inside which a path is given to the filter relative
to it. The Pusher is given the filter of the scan, and makes the filter of a Treebind with no patterns when it is given none, so
that the rules of ADR 0022 hold for every push. A gitlink, a submodule by another name, is outside it, as the scan never stages
one. There is one place where the rules are: `internal/agent/paths`.

### What is never pushed, and never committed

The filter has a new rule, `RepositoryControl`, after `Transient` and before `Secret`: a first segment that is, in any case,
`.gitmodules`, `.github`, `.gitlab`, `.gitlab-ci.yml`, `.gitea` or `.forgejo`. These are what a clone with
`--recurse-submodules` fetches and the directories of the workflows of GitHub, GitLab, Gitea and Forgejo, which the host runs
with the secrets of the repository. They are left out only at the top of the synced directory, because a host and a clone read
them nowhere else. The rule is in the filter, so the scan does not commit them either: a deny list for the push alone would let
the scan commit a workflow that the application writes and then refuse every push after it, a stuck sync with no way out but a
person on the volume. Pulls are not filtered (ADR 0022), so the files are still written to the volume, and a local edit of one
that the repository tracks blocks the pulls that change it, as for a secret name.

There is no field to turn the rule off. A Treebind that is meant to write into such a directory names it in
`spec.repository.path`, which a person chose on purpose: `.github/dashboards` is a directory of the repository like any other,
and inside it the rule looks at the top of the synced directory only. A Treebind that has to write `.gitmodules` or a workflow
at the top of a whole repository is not supported; if one is asked for, an optional field can be added to the API without
changing what the fields accept now (ADR 0041). The CI files of other systems are for `spec.paths.exclude`, and adding a name to
the rule is a change of behaviour that needs a record.

### Which commits are checked

Before a push, after the commits are made again as commits of the repository for a directory (ADR 0036), and after the writer
lock is checked, so that an agent that lost it does not ask the host, which it checks again immediately before the push:

1. The commits from the last tip of the repository that the checkout knows (the tracking ref, or for a directory the ref of the
   last fetched tip) to what would be sent are checked. This asks the host nothing, so a push that is refused for what the
   checkout knows of costs the host nothing at each try.
2. The repository is asked where its branch is (`git ls-remote`). When it is where the checkout thought, that was the range. When
   it has no such branch, the push would make it, and every commit of what is sent is checked. When it is at a commit that the
   checkout does not have, or that what is sent does not descend from, the push is not a fast-forward, and what it would send
   cannot be told: nothing is sent, with `NonFastForward`, and the next pull brings the commits. Otherwise the commits from that
   tip are checked.
3. The push names what is sent by its object name, not by the ref, so what is pushed is the commit that was checked whatever
   moves the ref in between.

Each commit of the range is checked, the oldest first, with `git diff-tree -r -c --root --no-renames --raw -z`, which lists the
paths where the commit differs from every parent at once, with their modes. Every path is checked, a removal as well as an
addition, so a commit that adds a path and a later one that removes it are refused for the first. For a merge, a path that is as
one parent has it is not a change of the merge: that parent's own commits are in the range and checked, or are the repository's.
This is what lets the merge of `followLocal` (ADR 0034) through when the repository changed its workflows. Since a merge can take
a path back as an older commit of the repository had it, what the two ends of the range differ in is checked too. The output is
held to the Runner's bound, one commit at a time, and the commits are listed 1 000 at a time (`rev-list --max-count --skip`
between the two object names), so that what is held is bounded and a long range is checked in full rather than refused:
commits pile up while the host does not answer or refuses the credentials, and those are the agent's own. A commit that changes
more paths than the output can hold is refused. All of it uses commands that the Runner allows already (ADR 0013).

The commits that the agent commits are not checked by this: the scan and the commit step take only what the filter takes, and
the check before the push is the one that holds whatever the Git directory says.

### The reason

`PushOutOfScope` is the reason of the `Push` check and of `Synced` `False`, in the sense of ADR 0004. It waits for a person, so
`Ready` is `False` with `NotSynced` (ADR 0037). The message names the first commit that leaves the scope, up to three of its
paths, quoted, each with the rule that leaves it out (`RepositoryControl`, `Secret`, `Excluded`, `NotIncluded`,
`NestedRepository`, or outside `spec.repository.path`), and says that such a commit is one made before `spec.paths` or
`spec.repository.path` changed, or one that the state directory was given while it was open to a group, and where the page that
says what to do is. The push is tried again after the interval, as for `PushRejected`, without a wait that grows: a refusal that
step 1 finds asks the host nothing, and one that step 2 finds asks one `ls-remote`, which is lighter than the fetch that every
pull makes. A tip that cannot be read, or a host that cannot be asked, is `PushFailed` or `AuthenticationFailed`, with the wait
that grows.

### On the volume, and the way back

Nothing changes on the volume. The commits wait on the branch of the checkout, the agent keeps committing on top of them, and the
tracking ref stays where it was. A person looks at the commits that wait and takes them off the branch with the commands of
`docs/recovering-from-a-conflict-or-a-rejected-push.md` (the commits kept under a ref of their own, the branch reset to what the
repository has, the files of the volume left as they are). The next scan commits again what is in the scope, and never what is
outside it, and the next push passes. The agent does not take the commits off itself: a commit that it did not make is a reason
for a person to look at who could write the claim.

## Consequences

- A commit planted in the branch, through a ref or the index, cannot get a path outside the scope pushed: what is checked is
  what Git sends, from where the repository says its branch is, and a tracking ref that was moved or removed changes nothing.
- A push asks the host one more question, an `ls-remote` of the branch, before it is sent.
- A Treebind of a whole repository whose application writes `.github/` or `.gitmodules` on the volume no longer commits them.
  That is a change of behaviour of this release, for the agent and not the API.
- A spec that leaves out a path after commits that change it were made, but not pushed, makes the push wait for a person.
- A merge can still hold, in a commit that is not the last, a path outside the scope as an older commit of the repository had it.
  That is content the repository's history has, and the branch ends as the repository has it outside the scope.
- The check costs one `diff-tree` per commit sent, about 1.5 ms each on a test repository, so a backlog of thousands of commits
  takes seconds at each try.
