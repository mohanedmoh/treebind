# Credentials

The sync agent reaches a repository with one credential, in a Secret that the sync pod mounts and the operator never reads
([RBAC](rbac.md), [threat model](threat-model.md)):

| Address | `spec.repository.auth` | What it is |
| :-- | :-- | :-- |
| `ssh://` | `sshKeySecretRef` and `knownHostsConfigMapRef` | A deploy key, and the host keys that the host is checked against ([the quickstart](quickstart.md)) |
| `https://` | `tokenSecretRef` | A token of the Git host, given as a password |
| `https://` on GitHub | `githubApp` | A [GitHub App](#a-github-app): the agent makes a token of one repository, and no token is made by a person |
| `https://`, public | nothing | No credential |

Whoever may create or change a Treebind in a namespace can use these credentials, and can send a token, or any other one-line
value of a Secret there, to a server of their choice: [what those rights give](rbac.md#what-the-right-to-create-a-treebind-gives).

A Treebind has a token, a key or a GitHub App, never two of them, and a token or an App only with an `https://` address: the API server refuses anything else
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
user: avoid it.

A deploy token (the project, Settings, Repository, Deploy tokens) can only read, so it is for `pull`. Its scope is `read_repository`.
GitLab gives it a user name, as `gitlab+deploy-token-7`, and needs that name:
[give it as `username`](#a-host-that-needs-a-user-name-with-the-token).

### Bitbucket Cloud

A repository access token (the repository, Repository settings, Access tokens), with the scope `repository` for `pull` and
`repository:write` as well for `bidirectional`. Its [`username`](#a-host-that-needs-a-user-name-with-the-token) is `x-token-auth`.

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

### A host that needs a user name with the token

Most hosts take any user name with a token. For one that needs its own, say it beside the token:

```yaml
spec:
  repository:
    url: https://gitlab.com/acme/dashboards.git
    branch: main
    auth:
      username: gitlab+deploy-token-7
      tokenSecretRef:
        name: dashboards-token
        key: token
```

The name can have up to 255 characters, and no colon, space, control character or letter beyond ASCII. It is not a secret, and
`kubectl get treebind -o yaml` shows it.

> `username` comes with the release after `v0.1.0-beta.2`. It was tried with a Git server that takes one user name only, and not
> against GitLab or Bitbucket Cloud. What this page says of them is what they document.

### What the agent does with it

- **It sends the token as the password of the user `x-access-token`**, or of the one in `spec.repository.auth.username`.
- **It sends it only to the host, the scheme and the port of `spec.repository.url`.** A redirect of the address of a repository that
  was renamed, on the same host, keeps working. A redirect to another host or port gets no token, and the check says that the token
  is only for the host of the address.
- **It never writes it down.** The token is in no URL, argument, environment variable, file of the claim, log line, status, Event or
  error. Git asks the agent's own binary for it, which reads the file of the Secret at that moment, and the certificate of the host is
  always verified. When a host or a proxy says the token back in an error, the message has `(left out: it holds the credential that
  the call was made with)` in the place of that line.

## A GitHub App

A GitHub App gives the sync access to one repository without the token of a person. The installation of the App chooses the
repositories and the permissions, and the token that the agent makes of it lives for an hour and is made again before it ends, so
there is no token to make, to rotate or to lose when a person leaves. It is for repositories of GitHub, of GitHub Enterprise Cloud
with data residency (`*.ghe.com`) and of GitHub Enterprise Server, through an `https://` address.

> **Tried against GitHub on 25 December 2026**: the agent cloned, pulled, pushed and made pull requests with the token of an App.
> Not tried: `*.ghe.com` and GitHub Enterprise Server.

### Make the App

On the account or the organization that owns the repository, under Settings, Developer settings, GitHub Apps, New GitHub App:

- **Webhook**: clear *Active*. The sync never receives one.
- **Repository permissions**: *Contents*, *Read-only* for a Treebind that only pulls, *Read and write* for one that is
  `bidirectional`. *Pull requests: Read and write* as well for a Treebind that makes [pull requests](pull-requests.md), and for
  no other. *Metadata: Read-only* is added by GitHub. Nothing else: the agent asks for no other permission, and the token is never
  larger than the installation allows.
- **Where can this GitHub App be installed**: only on this account.

Then, on the page of the App, note the **App ID** and make a **private key**, which GitHub downloads as a `.pem` file. Install the
App on the account, with *Only select repositories* and the one repository. The number at the end of the address of the settings
page of the installation, `https://github.com/settings/installations/<number>`, is the **installation ID**.

### The Secret and the Treebind

Put the key in a Secret in the namespace of the Treebind:

```sh
kubectl -n apps create secret generic dashboards-app --from-file=private-key.pem=./private-key.pem
```

```yaml
spec:
  repository:
    url: https://github.com/acme/dashboards.git
    branch: main
    auth:
      githubApp:
        appID: 123456
        installationID: 7890123
        privateKeySecretRef:
          name: dashboards-app
          key: private-key.pem
```

The address has to be of the form `https://host/owner/name`, with or without `.git`. `githubApp` is not set together with
`tokenSecretRef` or `sshKeySecretRef`. The key is taken as GitHub gives it (PKCS#1) or as `openssl` writes it (PKCS#8), and not
with a passphrase.

### What the agent does with it

- **It makes the token itself**, before the first command that asks the host and again when less than ten minutes of the hour are
  left. It signs a short JWT with the key and trades it for a token of the installation that is **limited to the one repository of
  the address and to the permission *Contents*, read for `pull` and write for `bidirectional`**, and to *Pull requests: write* as
  well for a Treebind that makes pull requests. The operator never reads the Secret.
- **It sends the token as the password of the user `x-access-token`**, only to the host, the scheme and the port of the address, as for
  any token. The token is in a file that only the agent reads, in a volume in memory of its own, which is not on the disk of the node, and in no argument,
  variable, log line, status or Event. The key is read at each token, and in no other way.
- **It asks the API of the host of the repository and of that host only**: `api.github.com` for `github.com`,
  `api.<name>.ghe.com` for `<name>.ghe.com`, and `https://<host>/api/v3` for any other host, which is taken to be a GitHub Enterprise
  Server. There is no field to say another address, so that the JWT of the App goes only where the repository is, and the operator
  makes a sync pod for an App only on [a host that the installation allows](#the-hosts-an-app-may-be-used-with). The calls use the
  proxy and the certificate authorities of the Treebind ([reaching a Git host](restricted-networks.md)).
- **It makes another token when the host refuses the one that it holds**, as when the token was revoked, and runs the command again
  once. When the App itself is refused, the `Checkout`, `Pull` or `Push` check says why, with `AuthenticationFailed`.

### The hosts an App may be used with

The JWT that the key of the App signs is not narrowed to a repository: GitHub trades it for a token of any installation of the App.
It goes to the API of the host of `spec.repository.url`, which whoever writes a Treebind chooses, so the operator makes a sync pod
for an App only on a host that the installation of the operator allows:

- **`github.com` and the hosts under `ghe.com`** (GitHub Enterprise Cloud with data residency) are always allowed. Nothing is set.
- **A GitHub Enterprise Server** is named once, for the whole install, in the chart value `agent.githubAppHosts`, as fully qualified
  host names (three labels or more, as `ghe.example.org`) with their port when it is not 443:

  ```sh
  helm upgrade treebind charts/treebind --reuse-values --set 'agent.githubAppHosts={ghe.example.org}'
  ```

  With the kustomize install, set the variable `AGENT_GITHUB_APP_HOSTS` of the operator, host names separated by commas. The chart
  refuses an entry that is not a host name, as `*.example.org` or one with a path, and so does the operator when it starts.
- **`*`** allows any host. Set it only where everyone who may create a Treebind is trusted with the keys of the Apps of its
  namespace: it gives back what the list protects ([the rights to create a Treebind](rbac.md#what-the-right-to-create-a-treebind-gives)).
  Quote it in YAML (`githubAppHosts: ['*']`), where a bare `*` is an alias.

On another host `Ready` is `False` with the reason `GitHubAppHostNotAllowed`, no sync pod is made or changed, and the message names
the setting.

The route of the call is checked too. A Treebind that names both its own proxy (`spec.agent.network.httpsProxy`) and its own
certificate authorities (`spec.agent.network.caBundleConfigMapRef`) could have the JWT read by that proxy, even on github.com, so with
an App it gets no sync pod, and `Ready` is `False` with the reason `GitHubAppNetworkNotAllowed`, unless `agent.githubAppHosts` holds
`*`. A proxy alone, or authorities alone, are not refused. A cluster whose proxy makes the certificates of the hosts with an authority
of its own needs `*` to use an App.

**The operator does not stop a sync pod that is running.** When a host is taken off the list, or the list is set, the pod that
the Treebind already has keeps its key and goes on making tokens: the operator makes and changes no sync object of a refused Treebind.
To stop it, delete the StatefulSet (`kubectl delete statefulset <name>-sync`) or the Treebind. See [ADR 0081](adr/0081-a-github-app-is-used-only-with-the-hosts-that-the-installation-allows.md).

### When GitHub does not give a token

| What the message says | What it means | What to do |
| :-- | :-- | :-- |
| `GitHub did not accept the signed request of the App (401)` | The `appID` is not the App's, the key is not one of its keys, or the clock of the node is far off | Check the App ID, make a key again, and check the time of the node |
| `GitHub does not know the installation ... (404)` | The `installationID` is wrong, or the App is not installed on the account of the repository | Check the number, and install the App on the account that owns the repository |
| `GitHub refused the request of the App (403)` | The installation is suspended | Unsuspend it in the settings of the installation |
| `GitHub cannot give a token for the repository ... (422)` | The repository is not one of the installation, or the App was not given *Contents* at that level, or *Pull requests* for a Treebind that makes [pull requests](pull-requests.md) | Add the repository to the installation, and give the App the permission |
| `the private key of the App in ... is no key that can be used` | The Secret has no key under that name, or the file is not a PEM key without a passphrase | Put the key in the Secret as GitHub gave it |
| `GitHub cannot be reached`, `GitHub limited the rate of the requests` | The API host does not answer, or a limit applies: the sync asks again, and `Ready` stays as it was | [Allow the egress to the API host](network-policies.md#the-git-host) |

Each is `AuthenticationFailed` except the last, which is `FetchFailed` and clears by itself. The next try reads the Secret and asks
again, with no restart.

### Rotating the key of an App

Make a second key in the settings of the App, apply it to the Secret as for [a token](#rotating-a-token-or-a-key), wait for the
kubelet, and delete the first key in the settings of the App once a sync has passed. The agent reads the file at each token.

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

The same holds for the key of `sshKeySecretRef`, for the known hosts of `knownHostsConfigMapRef`, for the public keys of
[`spec.repository.verification`](pull.md#it-verifies-what-it-pulls), which are ConfigMaps and hold no credential, and for the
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
