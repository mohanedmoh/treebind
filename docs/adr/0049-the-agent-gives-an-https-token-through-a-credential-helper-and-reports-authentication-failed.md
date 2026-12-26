# 0049. The agent gives an https token through a credential helper, and reports AuthenticationFailed

- Status: accepted
- Date: 2026-11-28
- Issue: #58, #79
- Extended by: [0056](0056-the-agent-says-that-ssh-refused-a-host-key-and-whether-the-key-changed-or-the-host-is-unknown.md), which gives a host key that is not in the known hosts reasons
  of its own, where this record leaves it `FetchFailed`;
  [0110](0110-a-treebind-can-name-the-user-of-its-token.md), which lets a Treebind say another user name than `x-access-token`
- Extends: [0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md),
  [0018](0018-the-operator-tells-the-agent-which-repository-to-sync-with.md),
  [0007](0007-ssh-key-is-mounted-readable-by-the-agent.md),
  [0004](0004-treebind-status-conditions.md)
- Implements: the shape of `spec.repository.auth.tokenSecretRef` that
  [0041](0041-what-the-breaking-release-before-beta-changes-in-the-api.md) decided

## Context

The agent authenticated only with an ssh deploy key (FR-8 asks for an https token too). A token is a password: anything that
writes it down where an application, a log, an Event or a status can read it gives the repository away. Git takes a password in
four ways, and three of them write it down: in the URL (Git prints URLs, and keeps the remote's in `FETCH_HEAD` and the config), in
`http.extraHeader` (a `-c` argument, which every process of the pod can read in `/proc`), and through an askpass program, which is
asked with a prompt that has to be parsed to know which host wants it. The fourth is a credential helper, which Git asks with the
protocol and the host on its standard input and which answers on its standard output.

A credential can also expire or be revoked, and a Secret that is mounted with `subPath` is never updated by the kubelet (R-32).
FR-21 asks for the files of the Secret to be read again at every sync, so that rotating a key needs no restart. And a failure to
authenticate looked like a host that cannot be reached: `FetchFailed`, which keeps `Ready` `True` (#79).

## Decision

### The API

`spec.repository.auth.tokenSecretRef` is a `KeySelector`, as ADR 0041 decided. Two CEL rules on `spec.repository`, which constrain
only the new field: it is not set together with `sshKeySecretRef`, and it needs a `url` whose scheme is `https`. No field that exists
accepts anything else than before. `knownHostsConfigMapRef` may stay beside it and is ignored for https, as before.

### The pod

The operator mounts the Secret as its own volume `token` at `/etc/treebind/token`, read-only, as a directory with the one key as an
item and no `subPath`, so that the kubelet swaps the file in place when the Secret changes. The mode is 0444, for the reason of ADR
0007: the kubelet makes root the owner, and the agent runs as another user without an `fsGroup`. The agent is told the file in
`TREEBIND_TOKEN_FILE`, a path and never the token (ADR 0018). A Treebind without the field has neither, so its pod template, and its
hash, are what they were. The operator never reads the Secret, and its role has no grant on Secrets (ADR 0032).

The agent refuses `TREEBIND_TOKEN_FILE` at start, with exit code 2, for an address that is not `https://` and beside
`TREEBIND_SSH_KEY_FILE`, as the CRD does.

### The credential helper

The Runner takes a `Token`: the file, the address of the repository and the program to run as the helper, which is the agent's own
binary (`os.Executable`), started as `<agent> git-credential <operation>`. The Runner adds `-c credential.helper=<agent>
git-credential` after the empty `credential.helper` of the fixed settings, which drops every helper that a config names (ADR 0013),
and puts `TREEBIND_GIT_TOKEN_FILE` and `TREEBIND_GIT_TOKEN_ORIGIN` in the environment that it builds from nothing. Neither holds the
token. The agent process gives the token to nobody.

It opens the file for one thing. A Git host, or a proxy before it, can say back what it was sent, in the page of an error or in the reason
that it gives for a refused push, and what Git writes goes to the log, the status and the Events. So when a command of Git wrote
something, the agent reads the file and leaves out each line in which a piece of the token is, or of the header that it was sent in.

The helper, for `get`:

- reads the question of Git and takes its `protocol` and `host`, the host with its port;
- answers only when `protocol` is `https` and the host is the one of `spec.repository.url`, compared in lower case and with `:443`
  the same as no port. To any other question it answers nothing, and says on its standard error, which Git passes on, that the token
  is only for that origin;
- reads the file at that moment, every time, so that a rotated Secret is used by the next command. Spaces and newlines at the ends
  are dropped; an empty file, a token with a space or a control character inside (which would end the answer and start another
  attribute) and a file over 16 KiB are refused with a message that names the file and not its content;
- answers `username=x-access-token` and `password=<token>`.

`store` and `erase` do nothing: the token stays in its file. The helper never writes the token anywhere but to Git's pipe.

### The user name

The CRD refuses a user in an `https://` address (`http and https urls must not embed credentials`), and that rule stays, so the user
name cannot come from the URL. It is fixed: `x-access-token`. GitHub takes any user name with a classic or a fine-grained personal
access token and needs this one with the token of an app (#60). GitLab takes any user name that is not empty with a personal, a project
or a group access token. Azure DevOps takes any user name with a personal access token. Hosts that need a particular user name are not
supported by this change: a GitLab deploy token (its own `gitlab+deploy-token-<n>`), Bitbucket Cloud (`x-token-auth` for an access
token, the account's name for an app password), and Gitea or Forgejo, which this change was not tried with. An optional field for the
user name can be added later without breaking anyone.

### Redirects

`http.followRedirects` is pinned to `initial` among the fixed settings, Git's own default, so that a config cannot make Git follow a
redirect in the middle of a fetch or a push. A redirect of the first request is still followed, because GitHub and GitLab redirect the
address of a repository that was renamed. What keeps the token at home is the helper: after a redirect Git asks for the credential of
the new address, and the helper gives nothing for another host, port or scheme. Git keeps the credential that it already has only for
the host it got it for, and libcurl does not send it to another host or port. The tests show it with real Git and a real server, for a
redirect to another host and to another port of the same host, before the token was asked for and after, and with a repository there
that needs no token; the second host never sees a login. A redirect to `http://` is refused, because `GIT_ALLOW_PROTOCOL` is
`ssh:https` (ADR 0013).

`http.sslVerify=true` stays among the fixed settings, `GIT_SSL_NO_VERIFY` of the agent's environment never reaches Git, and nothing
that this change adds turns either off. The tests trust their authority through `CABundle`, an option that the agent sets only when the Treebind names a CA bundle
([ADR 0071](0071-a-treebind-names-the-certificate-authorities-of-its-git-host.md)).

### What the claim can reach

Nothing that the application can write runs while Git holds the token or can read the file: hooks are `/dev/null`, a helper or an
askpass that a config names is dropped, the config of the Git directory is checked before every command (ADR 0019), and the file is on a
volume that only the sync container mounts. A test plants a helper for every URL, one for the URL of the repository, an askpass and a
`pre-push` hook in the config of the repository, with the check of the Git directory off, and none of them runs; with the check on,
Git does not start.

### AuthenticationFailed

An `Error` of the Runner has `Auth` set when the standard error of a command that failed has one of these lines, which Git and ssh write
with `LC_ALL=C`, and not a line that Git starts with `remote:`, which the host chooses:

| Words | What happened |
| :-- | :-- |
| `fatal: Authentication failed for` | https: the host refused the token (401 after the helper answered) |
| `fatal: could not read Username for`, `... Password for` | https: the host asked for a credential and there was none for it: a private repository without a token, or a host that a redirect led to |
| `The requested URL returned error: 401` | https: Git got the status itself |
| `The requested URL returned error: 403`, of a push only | https: a token that the host took and that has no access to write |
| `: Permission denied (` | ssh: `user@host: Permission denied (publickey).`, a key that the host refuses |
| `Too many authentication failures` | ssh |
| `ERROR: The key you are authenticating with has been marked as read only.`, at the start of a line, of a push only | ssh, GitHub: a deploy key without write access. ssh passes the host's words on without `remote:`, so the line is read; it can only make a push that failed say this reason |

**A 403 is read only for a push.** For a push it is a credential without the access to write, which a person puts right with
another token. For a fetch a 403 is as well a rate limit, an abuse block, an allow list of addresses or a firewall in front of the
host, which a new token does not put right, and which the host words in its own way. Calling it `AuthenticationFailed` would turn `Ready`
`False` and tell the person to replace a token that works, even on a public repository with no token at all. So a 403 of a fetch
stays `FetchFailed`, which keeps `Ready` `True` and retries; the cost is that a fetch with a token that the host knows and forbids is
not named as an authentication failure. A push of another host than GitHub with an ssh key that has no write access says what that
host says, and is `PushRejected` or `PushFailed`.

`git.AuthenticationFailed(err)` says it. The checkout, the pull and the push give the reason `AuthenticationFailed` in place of
`FetchFailed` and `PushFailed` for such an error, with what Git said and how to put it right. It is in the API, and `Synced` is `False`
with it. It is a reason that waits for a person, so `Ready` is `False` with `NotSynced`, which is the alert that R-32 asks for. The message
says what to put right for each cause: the Secret that `spec.repository.auth` names, a credential that a Treebind without one needs, or
`spec.repository.url` when the host in Git's words is another than its own. The agent asks again as for `FetchFailed`: a pull or a push
with the wait that grows to ten minutes, and a checkout that has not been made yet, on a first start, with the wait of the checkout,
which grows to one minute and stays there. The first try that the host lets in clears it: no restart, because the token and the ssh
key are read again at every command.

These stay `FetchFailed`: a host that cannot be reached, a host key that is not trusted (`Host key verification failed.`, #80), a
certificate that is not trusted, and a repository that the host says is not there. GitHub answers 404 for a private repository that a
token cannot see, so a token without access to the repository shows as `FetchFailed` with GitHub's "Repository not found".

### Not taken

- **The token in the URL**, which Git prints and writes into `FETCH_HEAD`, and which the CRD refuses.
- **`http.extraHeader` with the token**, which puts it in a process argument.
- **An askpass program**, which is asked with a prompt to parse and not with the host.
- **`http.followRedirects=false`**, which would refuse the redirect of a renamed repository and adds nothing that the helper does not
  already guarantee.
- **The token in the environment of the agent** (`valueFrom.secretKeyRef`), which a restart would be needed to change and which every
  process of the container could read.

## Consequences

- An `https://` repository can be private, with a token in a Secret. Rotating it is `kubectl apply` of the Secret; the kubelet updates
  the file within about a minute and the next command uses it.
- `AuthenticationFailed` is a new reason of the API, of `Synced` and of the `Checkout`, `Pull` and `Push` checks of the report. A tool that
  matched `FetchFailed` or `PushFailed` for a refused key no longer sees them for it, and `Ready` turns `False` for it where it stayed `True`.
- An ssh key that the host refuses is `AuthenticationFailed` too, whatever the Treebind uses.
- The Runner's command line has one more fixed setting for every Treebind, `http.followRedirects=initial`, which is Git's default.
- The agent image needs `/bin/sh`, because Git runs a credential helper through the shell. It has one (ADR 0010, 0013).
- Not tried against a real host when this was written: that GitHub and GitLab take `x-access-token` with each kind of token, and
  the words of their refusals. The words that this record lists are Git's and ssh's. The tests of the Runner run real Git against
  `git http-backend` behind TLS with basic authentication; they were run with Git 2.34.1 and libcurl 7.81.0, and CI runs them with
  its own Git.
