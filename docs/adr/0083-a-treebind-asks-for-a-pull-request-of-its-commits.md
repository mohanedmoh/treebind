# 0083. A Treebind asks for a pull request of its commits, and the operator says what became of it

- Status: accepted
- Date: 2026-12-19
- Issue: #62
- Extends: [0082](0082-the-agent-may-replace-its-own-branch-for-a-pull-request.md), whose branch and push this puts behind a field of the
  Treebind, and [0004](0004-treebind-status-conditions.md), which it gives two reasons

## Context

ADR 0082 lets the agent push its commits to a branch of its own, and the agent can open a pull request of that branch with the GitHub
App of [ADR 0080](0080-the-agent-makes-the-installation-token-of-a-github-app.md). Nothing of it could be asked for. What was open is
what the field is, who names the branch, what text goes out in the name of the App, what a person who closes or reopens a pull request
gets, and what the conditions say while commits wait for a person.

## Decision

**`spec.sync.pullRequest` turns the mode on, with one field, `branch`.** The API server takes it only with `direction: bidirectional`
and `auth.githubApp`, and not with `repository.path`, which pushes commits that are made again of the ones of the checkout. A branch
has the rules of `repository.branch`, needs `repository.branch` to be set, and is not that one, in another case, or in the directory of
it. With no branch of its own, the followed one must not be `treebind` or in it, so that a clash with the default branch is refused
when the Treebind is written and not found by an agent that cannot push.

**The operator computes the branch and passes it in `TREEBIND_PULL_REQUEST_BRANCH`**: the one the spec names, or
`treebind/<namespace>/<name>`, so that the default is in one place. A Treebind without the field has the pod that it had.

**The title and the text of the pull request are fixed**, with the namespace and the name of the Treebind and no text of its author,
because they go out in the name of the App. The agent asks for *Pull requests: write* beside *Contents: write* only for such a
Treebind. It opens one pull request into the followed branch, and never merges, closes or deletes anything.

**A pull request that a person closed with no merge stays closed for the same change**, the files that the commits add, change and
remove against the followed branch with their content, and not only for the same commit: a resolution that follows the repository
makes the commits again with other names when the followed branch moves. A change of a file opens a new one. A closed one is looked at
as often as an open one, every ten minutes, so that a person who reopens it is noticed. A pull that sees the volume and the followed
branch agree says that nothing waits, whatever the check said before.

**The conditions.** While a pull request is open, `Synced` is `True` with `PullRequestOpen` in place of `InSync` or `SyncPending`,
because the volume and the followed branch do not agree until a person merges it, and a step that failed is said first. A pull request
closed with no merge is `Synced` `False` with `PullRequestClosed`, and so `Ready` `False`, until a person changes a file or reopens it.
A call of GitHub that did not work is said with the reason of a push that failed. A merged pull request leaves `Synced` as the next
pull makes it. The messages are fixed, and name no number or address, which the check of the agent has.

## Not taken

- **A token of `tokenSecretRef` in place of the App.** It would send the token to `api.github.com` as well as to the host of the
  address. It can come with other hosts.
- **`Synced` `InSync` while a pull request waits.** It would say that the two agree when they do not.
- **Opening again at every move of the followed branch**, by the commit alone. A person who said no to a change would be asked again at
  every commit of the branch.
- **A second field for the title or the text.** Text that a Treebind author writes would go out in the name of the App.

## Consequences

- Who may create a Treebind can open pull requests with an App of the namespace, on any repository that the App is installed on
  ([the threat model](../threat-model.md), T-8).
- The mode is no guard: the App keeps the right to write to the repository, and only a protection rule that requires a review, which
  the App may not bypass, keeps the commits off the followed branch.
- A squash or rebase merge is taken in by the next pull without a commit of its own. A merge or squash made with GitHub's button is
  signed with GitHub's key, which a Treebind that verifies signatures has to list.
- It has not been tried against GitHub Enterprise Server, nor with a merge queue or auto-merge. On 2026-12-25 it was tried against GitHub,
  whose answers were the ones that the stand-in of the tests gives: to a second pull request for a branch, to one with nothing new, to a
  token without the permission, and to a closed one whose branch was made again, which it does not reopen.
