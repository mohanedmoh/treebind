# 0082. The agent may replace its own branch for a pull request, and nothing else

- Status: accepted
- Date: 2026-12-18
- Issue: #62
- Extended by: [0083](0083-a-treebind-asks-for-a-pull-request-of-its-commits.md), which puts the branch and the push behind a field of the Treebind
- Extended by: [0107](0107-a-merged-pull-request-of-the-agent-is-no-change-of-the-repository.md), on 2026-12-25, which keeps the commits
  that are pushed in a file before the push, and does not count them as a change of the repository when a person merges them
- Extends: [0033](0033-the-agent-pushes-the-commits-as-a-fast-forward-and-is-ready-after-its-first-push.md), whose
  rule that the agent never forces this makes one narrow exception to, and
  [0080](0080-the-agent-makes-the-installation-token-of-a-github-app.md), whose request for a token it extends in the steps that follow

## Context

A protected branch refuses the push of a `bidirectional` Treebind: the commits wait on the volume and `Synced` says `PushRejected`
(R-13). Pull request mode (#62) sends them to a branch of the agent's own instead, and a person merges them into the followed branch
with a pull request (FR-12). It is built in three steps: this record and the push step (the first), the calls that open the pull
request and the permission of the App (the second), and the field of the Treebind, the operator, the reasons and the docs (the third).
Nothing of the first step is reached by a Treebind yet.

The agent's own branch is written again, not only added to. A pull that finds the repository moved resolves with the policy of the
Treebind (ADR 0034), and `followRemote` makes its commits again on the new tip; a squash merge leaves the branch behind a base that
has the same tree. In both the history of the checkout is not a descendant of the branch, so a push of it is not a fast-forward, and
without a way to write the branch again the mode stalls at the first move of the base.

## Decision

**The agent pushes the commits of its checkout to the branch `treebind/<namespace>/<name>`, or the one the Treebind names, in place
of the followed branch.** The followed branch is not pushed to and its tracking ref is not moved. What is sent is checked against what
the Treebind syncs as for a push to the followed branch (ADR 0053): from the last known tip of that branch and from where the
repository says it is, because the tracking ref is a file that whoever planted a commit could move (ADR 0045), and a commit that reaches
any branch runs the workflows of the repository with its secrets. The branch passes the checks of the name of the followed branch, does
not clash with it (the same name in another case, or one in the directory of the other), and is not used with `spec.repository.path`,
which pushes commits that are made again.

**The branch is the agent's, and it is written in the ways that cannot lose what a person put there:**

- A branch that the repository does not have is made. One that is at the head already is left.
- A branch at a commit that the head has below it gets the commits as a fast-forward, with or without a note of what the agent pushed
  last, so a checkout that was made again carries on where the branch is.
- A branch that has to be replaced is replaced only where it is at the commit that the agent pushed there last, which the tracking
  ref of the own branch (`refs/remotes/origin/<branch>`) holds, and with a lease on that commit, so that one that a person pushes
  between the look and the push is not written over either. This is the one exception to "never force" (FR-4).
- Any other state of the branch is a commit that the agent did not push, which it does not write over. The push is refused as
  `PushRejected`, and the message says where the branch is and that a person looks at it. So is a branch that a person pushed to
  between the look and the push: for the followed branch the next pull puts a moved repository right, and for this one it does not.

**The exception is in one place, and narrow.** `Runner.PushReplacing` builds the command itself: `--force-with-lease=refs/heads/<own>:<commit>`
for the branch that the Runner was given as `Options.OwnBranch`, with the commit that is sent and the one that is expected given as full
object names. A Runner with no branch of its own refuses it. Every other way of asking the Runner for a force or a lease is refused as
before, whatever the Runner was given: `--force`, `-f`, `--force-with-lease` in any form, `--force-if-includes`, a refspec with a plus,
an empty source or a star, and a destination that is not a branch. The followed branch is never forced.

**A push to the own branch is no agreement with the followed branch.** The repository took the commits, and the followed branch is not
at them until the pull request is merged, so `lastSyncedCommit` is not recorded for it. The `Push` check says when a push replaced the
branch, and where the branch was and is.

## Not taken

- **Never forcing.** The branch stalls after a resolution that follows the repository under an open pull request, and after a squash
  merge when head branches are kept, which is what GitHub does unless told otherwise.
- **A new branch for every pull request.** Each move of the base would close one pull request and open another, with the same commits.
- **The lease on any branch, or on the followed one.** The Runner would hold a way to force that a caller could point anywhere.
- **A fast-forward only, with the branch deleted and made again.** It needs a permission to delete a branch, which the agent is never
  given, and leaves a moment with no branch under an open pull request, which GitHub closes.

## Consequences

- FR-4 holds in every command but this one, and the exception writes over only the commit that the agent itself pushed to a branch
  that it owns. A person's commit on the branch is never replaced.
- A checkout that is made again, a new claim, loses the note of what it pushed. A branch that has to be replaced is then refused until
  a person deletes it, which is said in the message. The same happens to two clusters that have the same namespace and name on one
  repository and so the same branch. A note that could not be made after a push that the repository took is put right at the next
  look, which finds the branch at the head.
- The mode is no guard. The token that makes the pull request keeps its permission to write to the repository, so only a protection
  rule that requires a review, which the App may not bypass, keeps the commits off the followed branch.
- The branch of a merged pull request is not deleted by the agent.
- The tests use a repository that Git serves. On 2026-12-25 it was tried against GitHub: the push with a lease replaced the branch, a
  commit that a person had put on it was not written over, a deleted branch was made again, and a push to a followed branch that asks for
  a review was refused as `PushRejected`. A branch protection rule on `treebind/*` was not tried.
