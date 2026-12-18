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
  without a port, and `*` beside letters. A listed host has three labels or more (`ghe.example.org`, not `ghe` or `example.org`): a
  name of one or two labels is completed by the search path of the DNS of the pod, and whoever writes a Treebind could make it mean
  another host than the one the installation meant. The chart refuses such an entry too (`values.schema.json`), so it fails at
  install and not when the operator starts. `ghe.example.org:443` is the host `ghe.example.org`.

**The operator decides, and the agent does not.** `githubapp.HostAllowed` reads the address the way `githubapp.APIBase` does, so a
host that is allowed is the host that the JWT goes to. A host that merely looks like one of GitHub's is not: `ghe.com`, `evilghe.com`,
`github.com.example.org` and `github.com:8443` are not allowed by the built-in rule. A listed host without a port is allowed at the port
of https and a listed host with a port at that port only. For a Treebind that is refused, the operator makes no sync object and
changes none, as for an `http://` address (ADR 0039), and `Ready` is `False` with the reason `GitHubAppHostNotAllowed`. The message
names the setting and not the address.

**The route of the call is checked as well as the host.** A Treebind names its own proxy (`spec.agent.network.httpsProxy`) and its
own certificate authorities (`spec.agent.network.caBundleConfigMapRef`). A proxy alone only carries a connection that TLS to the real
host protects, and authorities alone only judge the certificate of the host that is called, so neither can read the JWT. Together
they can: the proxy takes the request to open a connection to `api.github.com`, answers with a certificate that the authorities of
the Treebind trust, and reads the JWT, on github.com as on any host, so the host rule alone would not protect it. A Treebind with an
App and both is refused, with the reason `GitHubAppNetworkNotAllowed`, unless the setting holds `*`. A proxy with the authorities of
the cluster, or authorities with no proxy, are not refused.

**The setting is not in the pod.** It is not part of the template of the sync pod, so no sync pod is replaced when it changes. The
agent is not given the list: it would put a variable in the pod of every App Treebind, and the operator has to refuse the Treebind to
say why in any case.

## Not taken

- **A list in the Treebind.** Its author writes it, so it protects nothing.
- **A rule of the CRD that only takes github.com.** It cannot be opened by the owner of the installation, and a GitHub Enterprise Server
  could not use an App at all.
- **A cluster policy object.** More than a list of host names needs.
- **Refusing a proxy of a Treebind with an App altogether.** Only the two together can read the JWT, and a proxy alone is how a
  cluster behind one reaches GitHub at all.
- **Allowing every host by default.** It leaves the reach of ADR 0080 open to everyone, and an installation that wants it says `*`.

## Consequences

- On github.com, and on GitHub Enterprise Cloud with data residency, nothing changes. A GitHub Enterprise Server needs one value for the
  whole install, and until it is set `Ready` says why.
- The App was not in a release when this was decided, so no Treebind has stopped working because of it.
- A sync pod that is running when its host is taken off the list, or when the list is set, is not stopped and not replaced: the operator
  makes and changes no sync object of a refused Treebind, so the pod keeps its key and goes on making tokens until it is deleted
  (`kubectl delete statefulset <name>-sync`) or the Treebind is. The refusal protects what is made from now on, and a
  pod that is already running is the choice of whoever ran it when it was allowed.
- A Treebind with an App that names a proxy and certificate authorities of its own gets no sync pod where the installation does not hold
  `*`. The agent uses no proxy from its environment (`docs/restricted-networks.md`), so a cluster behind a proxy that intercepts TLS
  and makes the certificates of the hosts with its own authority has no other way to a GitHub App than `*`. Where the proxy only
  tunnels, or the certificate of GitHub is one of the public authorities, the App works with no value.
- What is left of the reach of a Treebind author is the use of an App of the namespace on the repositories that it is installed on, which
  is the reach of a deploy key (`docs/rbac.md`). With `*` the JWT goes to a host of the author's choice again.
- The reach of `tokenSecretRef`, which sends one token of one repository to the host that its author writes, is not changed.
- It has not been tried against a GitHub Enterprise Server.
