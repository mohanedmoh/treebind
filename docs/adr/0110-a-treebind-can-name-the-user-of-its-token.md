# 0110. A Treebind can name the user of its token

- Status: accepted
- Date: 2026-12-25
- Issue: #58
- Extends: [0049](0049-the-agent-gives-an-https-token-through-a-credential-helper-and-reports-authentication-failed.md), which fixed the
  user name and left this for later

## Context

The agent gives the token of an `https://` repository to Git with the user name `x-access-token`. GitHub, GitLab and Azure DevOps take that
with their usual tokens. GitLab does not take it with a deploy token, which has a user name of its own, and Bitbucket Cloud wants
`x-token-auth` with an access token. Who has only such a token could not use Treebind over https.

## Decision

**`spec.repository.auth.username` is the user name that goes with `tokenSecretRef`.** It is `x-access-token` when it is not set.

- It is a plain field. A user name is no secret, and hosts print it in their documentation.
- It needs `tokenSecretRef`, and the API refuses it without one: an ssh address has its user in the URL, and the token of a GitHub App
  needs `x-access-token`.
- It has 1 to 255 ASCII characters with no colon, space or control character. HTTP ends the name with a colon, and Git reads the answer of
  the credential helper line by line, so a line break would let the name set the password.
- The operator tells it to the agent in `TREEBIND_TOKEN_USERNAME`, and sets that only when the field is set. So the sync pods of the
  Treebinds that exist are not replaced for it.

Not chosen:

- **A key `username` in the Secret**, as the Secrets of the type `kubernetes.io/basic-auth` have. The agent would have to know whether the
  key is there, and the operator does not read Secrets. A person would have to look into the Secret to see which user it is.
- **The user in the URL.** The API refuses it, because a password is so easily written beside it.
- **To choose the name by the host.** It works for `bitbucket.org` alone: the name of a deploy token is different for each token.

## Consequences

- One field more, which nobody needs who uses GitHub, or GitLab with an access token.
- A wrong name looks as a wrong token does: the host refuses both with the same answer, and the check says `AuthenticationFailed`.
