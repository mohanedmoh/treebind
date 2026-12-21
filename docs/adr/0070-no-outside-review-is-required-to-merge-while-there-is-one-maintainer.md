# 0070. No outside review is required to merge while there is one maintainer

- Status: accepted
- Date: 2026-12-09
- Issue: #293

## Context

[GOVERNANCE.md](https://github.com/mohanedmoh/treebind/blob/main/GOVERNANCE.md) said that changes to the API, the lock protocol and anything security-related are
reviewed by a contributor before they merge. Of the last 100 merged pull requests (#251 to #395) none has a review from
another account. The `main` ruleset requires zero approvals, because an author cannot approve their own pull request, and
the project has one maintainer.

Three rules were considered:

- Keep those pull requests open for a few working days under a label, so that anyone can review, and merge after the wait.
- Require a review from another account before they merge.
- Say what is true, and keep outside review as a welcome, not a condition.

## Decision

The sentence is changed to say what is true. While there is one maintainer, the gate is CI, the DCO check, resolved
conversations and the maintainer's own review. No review from another account is a condition of merging. Review from anyone
is welcome on every pull request, and most wanted on changes to the API, the lock protocol and anything security-related.

When a second maintainer joins, required approvals go up to 1 and code owner review turns on, as GOVERNANCE.md already says.

## Consequences

- The text matches the practice, so a reader of GOVERNANCE.md is not told of a review that does not happen.
- A change to the API, the lock protocol or the security model reaches `main` with no second pair of eyes. What stands in
  for it is CI: the linter, the check for known vulnerabilities, CodeQL, the unit and envtest suites, and the end-to-end
  suites on kind.
- Nothing can stall waiting for a reviewer, and a fix for a private security report is not held up.
- Whether a pull request got an outside review is visible on the pull request, and not recorded anywhere else.
