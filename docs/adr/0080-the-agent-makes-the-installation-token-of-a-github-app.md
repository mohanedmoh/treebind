# 0080. The agent makes the installation token of a GitHub App, and the operator never reads the key

- Status: accepted
- Date: 2026-12-18
- Issue: #60
- Extends: [0049](0049-the-agent-gives-an-https-token-through-a-credential-helper-and-reports-authentication-failed.md), whose
  helper gives the token that this record makes, [0032](0032-the-operator-may-do-what-it-does-and-can-be-limited-to-namespaces.md),
  whose role has no grant on Secrets, [0007](0007-ssh-key-is-mounted-readable-by-the-agent.md), whose mount the key has,
  [0071](0071-a-treebind-names-the-certificate-authorities-of-its-git-host.md) and
  [0072](0072-a-treebind-names-the-https-proxy-of-its-git-host.md), whose settings the call to the API takes
- Extended by: [0081](0081-a-github-app-is-used-only-with-the-hosts-that-the-installation-allows.md), which limits the hosts the JWT goes to, and #62, which asks the same request for the permission to open a pull request

## Context

`spec.repository.auth.tokenSecretRef` takes a token that somebody makes and rotates by hand, and a personal token is the token of
a person. A GitHub App is how an automation is given one repository: the installation of the App chooses the repositories and the
permissions, and the token that it makes lives for an hour. ADR 0049 chose the user name `x-access-token` for it.

An App has a private key, and what GitHub gives for it is a token that has to be made again every hour from a JWT that the key signs.
Somebody has to hold the key and make the token.

## Decision

### The API

`spec.repository.auth.githubApp` has `appID`, `installationID` and `privateKeySecretRef`. Three rules on `spec.repository`: it is not
set with `sshKeySecretRef` or with `tokenSecretRef`, and it needs an address of the form `https://host/owner/name`, with or without
`.git`, because a token is made for that one repository. No field that exists accepts anything else than before.

### The agent makes the token, and the operator does not

The operator mounts the Secret of the key as it mounts the one of a token: read-only, as a directory with the one key as an item and
no `subPath`, with the mode 0444 (ADR 0007, 0049), and gives the agent the two numbers and the path of the file in
`TREEBIND_GITHUB_APP_ID`, `TREEBIND_GITHUB_APP_INSTALLATION_ID` and `TREEBIND_GITHUB_APP_KEY_FILE`. It never reads the Secret, and its
role has no grant on Secrets. The pod gets a volume in memory of its own, of 64 KiB, which only the agent container mounts, where the agent puts the
token, so that it is not written to the disk of the node. A Treebind without the field has none of this, and its pod template and its hash are what they were.

The agent reads the key at each token, signs a JWT (RS256, issued a minute back and ending nine minutes on, `iss` the App), and asks
`POST /app/installations/{id}/access_tokens` for a token that is **narrowed to the repository of the address and to
`contents: read` for a Treebind that only pulls, `contents: write` for one that syncs in both directions**. A key in PKCS#1 or PKCS#8
form is taken, and one with a passphrase is not. There is no new dependency: the signing is `crypto/rsa`.

### The credential helper stays as it is

The agent writes the token to a file of that volume, `/tmp/treebind-github-app`, mode 0600, by a rename, and the
helper of ADR 0049 reads that file at every question, as it reads the Secret of a token. The agent keeps when the token ends and not
the token. The Runner asks a source before `ls-remote`, `fetch` and `push`, which makes a token when there is none or when less than
ten minutes are left. A token that the host refuses is made again once and the command is run again, which the source refuses within a
minute of the last token. When that second call is refused by GitHub, the person is told why, and not only that Git was refused.

### Where the token is asked

The API is the one of the host of the repository and of that host only: `api.<host>` for `github.com` and for `*.ghe.com`, and
`https://<host>/api/v3` for any other host, which is a GitHub Enterprise Server. There is no field for the address, so that the JWT of
the App goes only where the repository is. The call uses the proxy and the file of certificate authorities of the Treebind, made again
for each token, takes nothing of the environment of the pod, follows no redirect and has a time of its own of 30 seconds.

### Failures

No reason is added. A key that cannot be read, a JWT that GitHub refuses (401), an installation that is not found (404), a repository
or a permission that the installation lacks (422) and a suspended installation (403) are `AuthenticationFailed`, each with its own
sentence and what to do. A host that does not answer, a failure of GitHub and a limit of the rate are `FetchFailed`. A failed call is
not made again for half a minute, and the token held is used meanwhile while it has more than a minute left.

## Not taken

- **The operator makes the token and writes a Secret.** It would hold the private key of every Treebind, need to read and write Secrets,
  and wait for the kubelet to carry each token, with a restart for the first.
- **The helper makes the token at each question.** It would call the API for each command of Git.
- **A field for the address of the API.** It sends the JWT wherever the author of the Treebind says.
- **The token of the whole installation.** It would reach every repository of the account.

## Consequences

- A Treebind on GitHub needs no token that a person makes or rotates. Rotating the key is a second key in the App and an apply of the
  Secret.
- The egress of the sync pod includes the API of the host, on port 443.
- Whoever can read the Secret of the key, or run a command in the sync pod, can make tokens for every repository of the installation
  until the key is deleted in the App. The App should be installed on the one repository.
- **It has not been tried against GitHub Enterprise Server.** The tests run the real Git and the real credential helper against a server
  that asks for the token and a stand-in of the API that checks the JWT with the public key and the body of the request. On 2026-12-25
  the agent cloned, pulled and pushed with a token of an App on GitHub itself. Whether an older Server takes the version header and the
  narrowing is not shown.
- **The JWT goes to the host of the repository, which the author of the Treebind chooses.** Whoever may create a Treebind in the
  namespace can name the Secret of any RSA key and a Git host of their own, and the agent sends that host a JWT that GitHub trades for
  a token of any installation of the App, with its permissions, for about ten minutes. The key is not sent. This is wider than the
  same reach of `tokenSecretRef`, which puts one token of one repository at stake, and it is in `docs/rbac.md`. What limits it is how
  the App is made: one purpose, the permission *Contents* only, installed on the repositories that are needed. This record left it
  open, and [ADR 0081](0081-a-github-app-is-used-only-with-the-hosts-that-the-installation-allows.md) closes it: the operator makes
  no sync pod for an App on a host that the installation does not allow, nor for one that names both a proxy and certificate
  authorities of its own.
- The owner of the address is not compared with the account of the installation: a repository of that name in another account is one that
  the installation does not have, and GitHub says 422 or 404.
