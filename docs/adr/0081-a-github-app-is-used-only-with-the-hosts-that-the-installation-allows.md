# 0081. A GitHub App is used only with the hosts that the installation of the operator allows

- Status: accepted
- Date: 2026-12-18
- Issue: #60
- Extends: [0080](0080-the-agent-makes-the-installation-token-of-a-github-app.md), whose JWT this limits the hosts of,
  [0039](0039-ready-names-an-http-repository-address-and-a-sync-container-killed-for-memory-and-the-operator-may-get-a-pod.md),
  whose refusal in `Ready` it follows, and [0042](0042-the-sync-pod-can-write-a-passwd-entry-for-its-user-in-an-init-container.md),
  whose way of giving the operator a setting it follows

## Context

The review of the pull request of ADR 0080 found that whoever may create a Treebind in a namespace can name the key of any App of the
namespace and a Git host of their own. The agent signs a JWT with that key and sends it to the API of the host of the repository,
`https://<host>/api/v3` for a host that is not GitHub's. GitHub trades the JWT, for about ten minutes, for a token of any installation
of the App, with every permission that the installation was granted and on every repository of it. That is wider than what the same
person puts at stake with `tokenSecretRef`, which is one token of one repository. The key is not sent, and the JWT is, to a server
that its author runs.

## Decision

**A Treebind with `auth.githubApp` gets a sync pod only when the host of its repository is allowed**, and the rest is the operator's:

- `github.com` and every host under `.ghe.com` (GitHub Enterprise Cloud with data residency), at the port of https, are always
  allowed. Nothing is set for them.
- Any other host, which is a GitHub Enterprise Server, is allowed when the installation of the operator names it: the chart value
  `agent.githubAppHosts`, which is the variable `AGENT_GITHUB_APP_HOSTS` of the operator, also in `config/manager`, a list of host names
  separated by commas, each with its port when it is not 443.
- `*` alone, in that list, allows any host. It is the way back to what ADR 0080 had, for an installation where everyone who may create
  a Treebind is trusted with the keys of the Apps of its namespace, and it is one value. It is not the default.
- There is no other pattern. `*.example.org` is refused when the operator starts, as is anything that is not a host name, with or
  without a port, and `*` beside letters.

**The operator decides, and the agent does not.** `githubapp.HostAllowed` reads the address the way `githubapp.APIBase` does, so a
host that is allowed is the host that the JWT goes to. A host that merely looks like one of GitHub's is not: `ghe.com`, `evilghe.com`,
`github.com.example.org` and `github.com:8443` are not allowed by the built-in rule. A listed host without a port is allowed at the port
of https and a listed host with a port at that port only. For a Treebind that is refused, the operator makes no sync object and
changes none, as for an `http://` address (ADR 0039), and `Ready` is `False` with the reason `GitHubAppHostNotAllowed`. The message
names the setting and not the address.

**The setting is not in the pod.** It is not part of the template of the sync pod, so no sync pod is replaced when it changes. The
agent is not given the list: it would put a variable in the pod of every App Treebind, and the operator has to refuse the Treebind to
say why in any case.

## Not taken

- **A list in the Treebind.** Its author writes it, so it protects nothing.
- **A rule of the CRD that only takes github.com.** It cannot be opened by the owner of the installation, and a GitHub Enterprise Server
  could not use an App at all.
- **A cluster policy object.** More than a list of host names needs.
- **Allowing every host by default.** It leaves the reach of ADR 0080 open to everyone, and an installation that wants it says `*`.

## Consequences

- On github.com, and on GitHub Enterprise Cloud with data residency, nothing changes. A GitHub Enterprise Server needs one value for the
  whole install, and until it is set `Ready` says why.
- The App was not in a release when this was decided, so no Treebind has stopped working because of it.
- A sync pod that is running when its host is taken off the list, or when the list is set, is not stopped: the operator makes and changes
  no sync object of a refused Treebind, and the pod is replaced the next time that its spec or another setting of the operator changes.
- What is left of the reach of a Treebind author is the use of an App of the namespace on the repositories that it is installed on, which
  is the reach of a deploy key (`docs/rbac.md`). With `*` the JWT goes to a host of the author's choice again.
- The reach of `tokenSecretRef`, which sends one token of one repository to the host that its author writes, is not changed.
- It has not been tried against a GitHub Enterprise Server.
