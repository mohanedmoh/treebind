# Pull requests

A `bidirectional` Treebind pushes what the application changed to the branch that it follows. With `spec.sync.pullRequest` it
pushes to a branch of its own instead, and opens a pull request of that branch into the followed one, so that a person merges the
changes. It is for a repository that does not take the push of the agent, as one with a protected branch, and for one where a
person wants to look at the changes before they reach the branch.

It works with GitHub, GitHub Enterprise Cloud with data residency (`*.ghe.com`) and GitHub Enterprise Server, through a
[GitHub App](credentials.md#a-github-app).

> **Tried against GitHub on 25 December 2026**, with the sync agent and an App on a test repository: the pull request is opened and
> updated, merged in each of the three ways while the application goes on, closed and reopened, its branch is deleted, and the
> followed branch asks for a review. On kind, the operator said in the conditions that a pull request was open, merged and closed, and
> had the next one opened. Not tried: a merge queue, auto-merge, and GitHub Enterprise Server.

## Turn it on

The App needs the repository permissions *Contents: Read and write* and *Pull requests: Read and write*, on the repository. See
[a GitHub App](credentials.md#a-github-app) for how to make and install one.

```yaml
spec:
  repository:
    url: https://github.com/acme/dashboards.git
    branch: main
    auth:
      githubApp:
        appID: 123456
        installationID: 7890123
        privateKeySecretRef: {name: dashboards-app, key: private-key.pem}
  sync:
    direction: bidirectional
    pullRequest: {}          # or {branch: sync/dashboards}
```

| Field | What it is |
| :-- | :-- |
| `sync.pullRequest` | Turns the mode on. The API server takes it only with `direction: bidirectional` and `auth.githubApp`, and not with `repository.path` |
| `sync.pullRequest.branch` | The branch of the agent's own, which the pull request is made from. It is `treebind/<namespace>/<name>` when it is not set, and then `repository.branch` must not be `treebind` or in it. Setting it needs `repository.branch`, which it must not be, the same in another case, or in the directory of. Name a new branch: one that is there already and that the followed branch contains is taken over |

The App needs the permission *Pull requests* before the field is set. Without it GitHub gives no token at all, so the
`Checkout`, `Pull` and `Push` checks say `AuthenticationFailed` and the Treebind stops pulling too.

## What the agent does

- **It commits as it does without the mode** ([local changes](local-changes.md)), on the checkout that follows the branch of the
  repository, and pushes those commits to its own branch. The followed branch is not pushed to, and `status.lastSyncedCommit`
  stays a commit of the followed branch.
- **It opens one pull request** of its own branch into the followed branch, when there is none that is open. The title is
  `Changes from the Treebind <namespace>/<name>` and the text is fixed, so that nothing that a person wrote goes out in the name of
  the App. A later push updates the branch, and so the pull request. The agent never merges or closes it, and never deletes the
  branch.
- **It looks at the pull request** after each push, and then at most every ten minutes while it is open or closed, to learn that
  a person merged it, closed it or reopened it.

## When the followed branch moves

The next pull brings the new commits, and resolves a difference with what the volume has by
[`spec.sync.conflictPolicy`](conflicts.md), as without the mode. The commits of the volume may then be made again, so that the
own branch is no longer behind them. The agent then replaces its own branch with a lease, over the commit that it pushed there
last. This is the one time that the agent forces a push, and it never forces the followed branch
([ADR 0082](adr/0082-the-agent-may-replace-its-own-branch-for-a-pull-request.md)).

**A commit that a person made on the branch is never written over.** When the own branch is at a commit that the agent did not
push, the push is refused with `PushRejected`, and the message says where the branch is. Bring the commit where you want it, and
delete the branch.

## What becomes of a pull request

| A person | What the agent does |
| :-- | :-- |
| Merges it | The next pull brings the merge. A merge commit moves the checkout forward, and a squash or rebase merge leaves the same files, so the checkout moves to it with no commit of its own. A change after that opens a new pull request |
| Merges it while the application goes on | What the application did since the push stays on the volume, with either [`conflictPolicy`](conflicts.md) and with each of the three ways that GitHub merges, and goes into a new pull request. A file that the person changed as well, in the merge or after it, is a conflict that the policy decides, and so are the rare cases that [ADR 0107](adr/0107-a-merged-pull-request-of-the-agent-is-no-change-of-the-repository.md#consequences) names |
| Closes it without a merge | Opens no other for the same change, also when the followed branch moves and the commits are made again. `Synced` is `False` with `PullRequestClosed`, and `Ready` is `False`. A change of a file makes a new change and so a new pull request, which holds the closed changes too |
| Reopens it | Notices it within ten minutes, and `Synced` is `True` with `PullRequestOpen` again. GitHub may not let you: it refuses to reopen a pull request whose branch was forced or made again since it was closed, as the agent does when the followed branch moves |
| Takes the change out of the volume, or out of the followed branch | The next pull sees the two agree, and the check says that no pull request waits |

A change that is the same is one that adds, changes and removes the same files with the same content, as against the followed
branch. A merge that GitHub makes with its button is signed with GitHub's own key: a Treebind with
`spec.repository.verification` lists it, or the merged commit is refused ([a commit that GitHub
made](pull.md#a-commit-that-github-made)). A rebase merge is not signed with it, so use a merge or a squash merge with such a
Treebind.

## Turn it off, or change the branch

Removing `sync.pullRequest`, or naming another branch, replaces the sync pod, which leaves the open pull request and the agent's own
branch behind: close the pull request and delete the branch by hand.

- **Without the field, the commits that wait go to the followed branch**, when it takes them, also those of a pull request that a
  person closed. Take out of the volume what must not reach the branch before you remove the field
  ([recovering](recovering-from-a-conflict-or-a-rejected-push.md)).
- **With another branch**, the agent opens a second pull request from it, with the same commits.

## What the status says

The check `PullRequest` follows `Push` in the report ([reading the status](agent-status.md#what-the-report-holds)).

| Outcome | Reason | What it means and what to do |
| :-- | :-- | :-- |
| `Passed` | `PullRequestOpen` | A pull request waits for a person. The message has its number and its address |
| `Passed` | | The pull request was merged. The message has its address |
| `Failed` | `PullRequestClosed` | A person closed it without a merge. The message has its address. Change a file to open a new one, or reopen it |
| `Failed` | `AuthenticationFailed` | GitHub did not take the token (`401`: it may have been revoked, or the clock of the node is wrong), or did not let the agent see or open pull requests (`403` or `404`: give the App *Pull requests: Read and write* on the repository) |
| `Failed` | `PushRejected` | GitHub refused to open the pull request, and the message has what it said |
| `Failed` | `PushFailed` | GitHub did not answer, limited the rate of the requests or failed, or the step could not be set up. The message says why |
| `Skipped` | `NotChecked` | Nothing is pushed to the branch of the agent's own yet |

A call that did not work is made again after the wait of a push that failed, up to ten minutes.

While a pull request waits, `Synced` is `True` with `PullRequestOpen`, in place of `InSync`, because the volume and the followed
branch do not agree until someone merges it. A step of the sync that failed is said first, once it has failed for four
intervals when its reason is one that the sync puts right by itself ([`Synced`](agent-status.md#synced)). `Ready` is not made
`False` by a pull request that waits.

## What it is not

- **It is no guard.** The App keeps the right to write to the repository, so only a protection rule that requires a review, and
  that the App may not bypass, keeps the commits off the followed branch. Do not let a review of the App count for that rule.
- **It is not for a Treebind with `spec.repository.path`,** which sends commits that are made again of the ones of the checkout.
- **It does not set labels, reviewers or auto-merge,** and it does not bring the commits that a person made on the own branch
  into the volume.
- **A claim that is made again loses the note of what the agent pushed,** so a branch that has to be replaced is refused until a
  person deletes it. Two clusters that have a Treebind of the same namespace and name on one repository use the same branch and
  meet the same refusal: name the branch in the spec of one.
- **Who may create a Treebind can open pull requests with the App.** See
  [what the right to create a Treebind gives](rbac.md#what-the-right-to-create-a-treebind-gives).
