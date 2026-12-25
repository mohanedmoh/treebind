# 0107. A merged pull request of the agent is no change of the repository

- Status: accepted
- Date: 2026-12-25
- Issue: #62
- Extends: [0034](0034-the-agent-resolves-a-conflict-by-the-policy-of-the-treebind-one-file-at-a-time-in-the-update-of-a-pull.md), which
  compares what each side changed since the commit that they share, and
  [0082](0082-the-agent-may-replace-its-own-branch-for-a-pull-request.md), whose push to the own branch now keeps which commit it sends

## Context

With `spec.sync.pullRequest` the agent pushes to a branch of its own, and a person merges it into the followed branch. The application
goes on meanwhile. Random work with a person who merges, squashes and rebases found that a merge could take back what the application did
since the push:

1. The application writes `v1` to a file that has `v0` on the followed branch. The agent commits it and pushes it to its own branch.
2. The application writes `v2`, or removes the file, or gives it another name.
3. A person merges the pull request, which has `v1`.
4. The next pull compares both sides with the commit that they share, where the file has `v0`. The repository "changed" it to `v1` and
   the volume to `v2`, so with `followRemote` the repository won: the volume was at `v1` again, and `v2` was only in a ref on the
   volume. A file that the application had made and removed since came back with either policy, because only the repository had
   "changed" it.

A merge commit was safe only as long as the pushed commit was in the history of the checkout. `followRemote` writes the commits of the
checkout anew at each move of the followed branch, and a squash or a rebase merge makes other commits in any case.

When the application took all of its change back, and the followed branch moved before that was pushed, the checkout has no commit of its
own at all. The merge was then a plain update, and it put the change back on the volume without a word.

## Decision

**What a merge brings back of the agent's own branch is the agent's own work, and is not counted as a change of the repository.** The
pull looks at the commits that the agent pushed. A change of a file that the followed branch has gained is the agent's own when the branch
has the file as one of those commits has it, and when **every version that the branch had of the file, from where that commit was begun to
the last pull, is one that the agent committed, in the same order**.

- To compare only the two ends is not enough in either direction. When two pull requests are merged one right after the other, the branch
  goes from one version of the application to its next one, which no pushed commit does as a whole. And a branch that has the pushed
  version can have had one of a person before.
- **A version that the agent did not commit is a person's.** A pull has put it on the volume. If the person then takes the version of the
  pull request in the merge, that is a choice of the person, and a change of the repository. A file that took the place of a directory of
  the path, or of the path when that is a directory, counts as one.
- **A version that comes back is a person's too.** The branch had it and lost it again, and who sets it once more is a person. It does
  not matter who set it the first time.
- **Where the volume has nothing newer, the branch is followed.** A person can set the versions that the application had, one after the
  other, as a value that is turned on and off, and that looks like the merges of two pull requests. So once the branch changed the file, a
  version counts as the agent's own only when the volume has changed the file since the last pull.
- Merges are not looked at, because they bring what other commits did. One that puts yet another version there is noticed, because the
  branch then has the file otherwise than after the last commit that changed it.

Such a file is compared from what was pushed. If the volume has it otherwise, that is a change that only the application made, whatever
the policy is, and it goes on top of the merge and into the next pull request. If the volume has it so, there is nothing to do. An update
of a checkout that has no commit of its own is looked at in the same way.

**The agent keeps which commits it pushed in a file of the state directory, before it pushes.** The file is `own-branch`. It has the
commit that is sent, and the commit that the branch was at before. These two are what the button of a Git host can have merged. The agent
does not push while the followed branch has a commit that the checkout lacks
([0053](0053-the-agent-pushes-only-commits-that-change-what-the-treebind-syncs.md)), so only a push that had asked just before the merge
can cross it. A pull that comes after a push that worked has seen such a merge, and forgets the earlier commit.

It is written before the push because the answer to a push can be lost, or the agent can be killed, after the repository took the commits.
It is a file and not a ref because Git refuses every fetch while one ref is torn, as after a power cut, and this is only something to
know. A file that is torn says nothing, and the pull goes on without it. A first checkout removes the file, which is of the checkout
before it. The tracking ref of the own branch (`refs/remotes/origin/<branch>`) is looked at too. Nothing is asked of the Git host.

## Not taken

- **Ask GitHub which commit was merged.** Its answer has the head of the pull request and the commit that the merge made. The answer is what
  the agent knows already, a pull would fail when GitHub's API does, and another Git host would need its own call.
- **Take the volume's version of every file of the pull request.** A change that a person made in the merge, or after it, would be lost.
- **Keep every commit that was ever pushed.** The older a commit is, the more likely it is that a person who makes its change means it.

## Consequences

- With an open pull request the application can go on writing the same files. Its newer version stays on the volume, whether the pull
  request is merged with a merge commit, a squash or a rebase, and the next pull request has it. Such a pull is no conflict
  ([0089](0089-a-pull-that-overrides-no-file-is-not-a-conflict.md)).
- A change that a person made to a file of the pull request, in the merge or after it, is a change of the repository as before, and the
  policy decides.
- What is left is counted as a change of the repository, as before this decision. If the application changed the same file since, that is a
  conflict: the policy decides, the `Conflict` check says so, and the version that lost is kept in a ref. It is so when a person merges an
  older state of the own branch by hand. When a second pull request is merged before the next pull, it is also so for a file that the
  volume has again as the first one brought it, for a file that the second one gives back as it was before the first, for a file that
  became a directory between the two, and for a version that is in no commit of the agent any more, because a commit of another person
  came to the followed branch before it was pushed.
- A person who makes exactly the change of the pull request by hand cannot be told from one who merges it. If the application has changed
  the file since, its version stays and goes into the next pull request.
- The push reads the file too. When the agent was killed after the repository took its commits and before it recorded that, and a pull then
  made the commits again, the own branch was at a commit that the agent did not know as its own, and it refused every push until a
  person deleted the branch. It now replaces the branch, over the commit that the file has.
- A checkout that was made by an earlier release has no `own-branch` until its next push. It has the tracking ref.
