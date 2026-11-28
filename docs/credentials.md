# Credentials

The sync agent reaches a repository with one credential, in a Secret that the sync pod mounts and the operator never reads
([RBAC](rbac.md)):

| Address | `spec.repository.auth` | What it is |
| :-- | :-- | :-- |
| `ssh://` | `sshKeySecretRef` and `knownHostsConfigMapRef` | A deploy key, and the host keys that the host is checked against ([the quickstart](quickstart.md)) |
| `https://` | `tokenSecretRef` | A token of the Git host, given as a password |
| `https://`, public | nothing | No credential |

A Treebind has a token or a key, never both, and a token only with an `https://` address: the API server refuses anything else
when the Treebind is applied. How the token is handled is in
[ADR 0049](adr/0049-the-agent-gives-an-https-token-through-a-credential-helper-and-reports-authentication-failed.md).

## A token for https

Make the token with the least access the sync needs: one repository, read for a Treebind that only pulls, read and write for one
that is `bidirectional`. Give it an expiry, and rotate it before then ([below](#rotating-a-token-or-a-key)).

### GitHub

A fine-grained personal access token (Settings, Developer settings, Personal access tokens, Fine-grained tokens):

- **Resource owner**: the account or organization of the repository. An organization may have to approve the token first.
- **Repository access**: *Only select repositories*, and the one repository.
- **Repository permissions**: *Contents*, *Read-only* for `pull`, *Read and write* for `bidirectional`. *Metadata: Read-only* is added
  by GitHub and is all else it needs.

A classic token with the `repo` scope also works, and reaches every repository of the account: avoid it. A branch protection rule
still applies to a push with the token, and a push that it refuses is `PushRejected`.

### GitLab

A project access token (the project, Settings, Access tokens):

- **Role**: *Reporter* for `pull`, *Developer* for `bidirectional`. A protected branch needs the role that its rule allows to push.
- **Scopes**: `read_repository` for `pull`, `write_repository` for `bidirectional`, and nothing else.
- **Expiration date**: GitLab requires one.

A group access token works the same for every project of the group. A personal access token works, and has all the access of its
user: avoid it. A deploy token does not work yet, because GitLab needs its own user name with it (below).

### The Secret and the Treebind

Put the token in a Secret in the namespace of the Treebind. Reading it from the standard input keeps it out of the shell history and
out of the arguments of `kubectl`:

```sh
read -rs TOKEN    # paste the token, then Enter
printf '%s' "$TOKEN" | kubectl -n apps create secret generic dashboards-token --from-file=token=/dev/stdin
unset TOKEN
```

```yaml
spec:
  repository:
    url: https://github.com/acme/dashboards.git
    branch: main
    auth:
      tokenSecretRef:
        name: dashboards-token
        key: token
```

Spaces and a newline at the ends of the value are dropped. A value with a space or a control character inside, an empty value and a
value over 16 KiB are refused, and the `Checkout` or `Pull` check says so, naming the file and not its content.

### What the agent does with it

- **It sends the token as the password of the user `x-access-token`**, which GitHub and GitLab take with the tokens above. A host that
  needs another user name, such as a GitLab deploy token or Bitbucket Cloud, is not supported yet.
- **It sends it only to the host, the scheme and the port of `spec.repository.url`.** A redirect of the address of a repository that
  was renamed, on the same host, keeps working. A redirect to another host or port gets no token, and the check says that the token
  is only for the host of the address.
- **It never writes it down.** The token is in no URL, argument, environment variable, file of the claim, log line, status, Event or
  error. Git asks the agent's own binary for it, which reads the file of the Secret at that moment, and the certificate of the host is
  always verified.

## Rotating a token or a key

Replace the value in the Secret, for example:

```sh
read -rs TOKEN
printf '%s' "$TOKEN" | kubectl -n apps create secret generic dashboards-token --from-file=token=/dev/stdin \
  --dry-run=client -o yaml | kubectl apply -f -
unset TOKEN
```

The sync pod is not restarted. The Secret is mounted as a directory, never with a `subPath`, so the kubelet updates the file, within
about a minute, and the agent reads the token, or ssh reads the key, again at every command. Revoke the old token at the host once the
next sync has passed. The same holds for the key of `sshKeySecretRef` and for the known hosts of `knownHostsConfigMapRef`.

## When the host does not let the agent in

`Synced` is `False` with the reason `AuthenticationFailed`, and `Ready` is `False` with `NotSynced`, so that a token that expired or was
revoked is seen ([the status](agent-status.md#ready)). The `Checkout`, `Pull` or `Push` check has what Git said. It means one of:

- the token or the key is wrong, expired or revoked;
- the token has no access to the repository, or no access to write for a push (`403`);
- the repository asks for a credential and the Treebind gives none, as a private repository with no `auth`;
- the host redirected to another host, which asked for a credential that the agent does not give it.

Put a token or a key that the host takes in the Secret. The agent asks again with a wait that grows, up to ten minutes, and the first
try that passes clears the reason, with no restart. Two causes are not `AuthenticationFailed`, because Git cannot tell them apart from
others: GitHub answers *Repository not found* for a private repository that the token cannot see, and that is `FetchFailed`; and a host
key that is not in the known hosts is `FetchFailed` too.
