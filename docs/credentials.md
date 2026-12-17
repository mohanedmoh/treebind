# Credentials

The sync agent reaches a repository with one credential, in a Secret that the sync pod mounts and the operator never reads
([RBAC](rbac.md), [threat model](threat-model.md)):

| Address | `spec.repository.auth` | What it is |
| :-- | :-- | :-- |
| `ssh://` | `sshKeySecretRef` and `knownHostsConfigMapRef` | A deploy key, and the host keys that the host is checked against ([the quickstart](quickstart.md)) |
| `https://` | `tokenSecretRef` | A token of the Git host, given as a password |
| `https://`, public | nothing | No credential |

Whoever may create or change a Treebind in a namespace can use these credentials, and can send a token, or any other one-line
value of a Secret there, to a server of their choice: [what those rights give](rbac.md#what-the-right-to-create-a-treebind-gives).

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

The sync pod is not restarted. The Secret is mounted as a directory, never with a `subPath`, so the kubelet updates the file in the
pod, and the agent reads the token, or ssh reads the key, again at every command. The kubelet does not do it at once: it can take a
few minutes, by its sync period and how long it keeps the Secret in its cache. Before you revoke the old token:

1. Wait for the kubelet: five minutes after the Secret was applied covers its defaults. The agent never shows the token, and the
   agent image has no tool to read the file with, so the time is what to go by.
2. See a sync pass after that: in [the report](agent-status.md#see-what-the-operator-sees), `checkedAt` is later than the wait and
   the `Pull` check, and the `Push` check of a `bidirectional` Treebind, are `Passed`; `Synced` is `True`.
3. Revoke the old token at the host. A sync that fails with `AuthenticationFailed` after that is a pod that still had the old one:
   it clears by itself once the kubelet has updated the file.

The same holds for the key of `sshKeySecretRef`, for the known hosts of `knownHostsConfigMapRef`, for the allowed signers of
[`spec.repository.verification`](pull.md#it-verifies-what-it-pulls), which is a ConfigMap of public keys and holds no credential, and for the
[key that signs the commits](local-changes.md#it-signs-what-it-commits), which is a Secret of its own and not a credential
of the host. A Git host that
rotates its own key is [another matter](host-keys.md): verify the new key before you add it.

## When the host does not let the agent in

`Synced` is `False` with the reason `AuthenticationFailed`, and `Ready` is `False` with `NotSynced`, so that a token that expired or was
revoked is seen ([the status](agent-status.md#ready)). The `Checkout`, `Pull` or `Push` check has what Git said. It means one of:

- the token or the key is wrong, expired or revoked;
- a push with a token or a key that has no access to write: a `403` of a push over https, or, on GitHub, a deploy key that is marked
  read only;
- the repository asks for a credential and the Treebind gives none, as a private repository with no `auth`;
- the host redirected to another host, which asked for a credential that the agent does not give it.

Put a token or a key that the host takes in the Secret, give the Treebind one when it has none, or, when the host in the message is
not the one of `spec.repository.url`, correct the address: the host redirected there, and the agent gives no credential to another
host. The agent asks again by itself. A pull or a push waits longer each time, up to ten minutes; a checkout that was never made, on a
first start, tries again at least every minute. The first try that passes clears the reason, with no restart.

These are not `AuthenticationFailed`, because Git cannot tell them apart from other failures:

- GitHub answers *Repository not found* for a private repository that the token cannot see: `FetchFailed`.
- A `403` of a fetch: `FetchFailed`. It can be a token that the host forbids, and it can as well be a rate limit, an abuse block, an
  allow list of addresses or a firewall, which a new token would not put right. The message has the host's words.
- A host key that the known hosts do not have: `HostKeyMismatch` or `HostKeyUnknown` ([host keys](host-keys.md)).
- A certificate of an `https://` host that does not verify: `CertificateNotTrusted`, and no credential is sent
  ([reaching a Git host](restricted-networks.md#a-certificate-of-your-own-authority)).
- A proxy of the Treebind sees the name of the https host and not the token: Git asks it to open a connection with `CONNECT`,
  and TLS runs from the agent to the host through it ([reaching a Git host](restricted-networks.md#a-proxy-to-the-git-host)).
- A push with an ssh key that has no write access on another host than GitHub: what that host says, `PushRejected` or `PushFailed`.
