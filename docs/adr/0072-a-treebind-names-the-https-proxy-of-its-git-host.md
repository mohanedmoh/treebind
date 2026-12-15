# 0072. A Treebind names the HTTPS proxy of its Git host

- Status: accepted
- Date: 2026-12-15
- Issue: #116
- Extends: [0004](0004-treebind-status-conditions.md), [0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md),
  [0058](0058-the-agent-probes-the-git-host-after-a-call-that-got-no-answer-and-says-why-in-a-condition-of-its-own.md),
  [0071](0071-a-treebind-names-the-certificate-authorities-of-its-git-host.md)

## Context

A cluster whose pods may reach only the proxy of the company cannot sync with a Git host (FR-29). The Runner builds the
environment of Git from nothing, so no proxy variable of the agent reaches Git, and it passes an empty `-c http.proxy=` on
every command, so that a proxy that the config of the repository names, which an application can write, is not used
([ADR 0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md)). The probe that follows a call that got no
answer connects straight to the host, and [ADR 0058](0058-the-agent-probes-the-git-host-after-a-call-that-got-no-answer-and-says-why-in-a-condition-of-its-own.md)
says that a proxy has to change it too: it would say `ConnectionTimedOut` for a host that the proxy reaches.

## Decision

**`spec.agent.network.httpsProxy` is `http://host:port`**, with a port and no user, password, path, query or fragment, and
the API server takes it only with an `https://` url. The operator puts it in `TREEBIND_HTTPS_PROXY`, and the Runner passes it
as `-c http.proxy=<address>` after the empty one, which it then beats. Nothing else gives Git a proxy: no variable of the
agent's environment, no setting of the repository's config. Git asks the proxy to open the connection with
`CONNECT host:port`, so TLS runs from the agent to the host and the proxy sees the name of the host and not the token.

**The probe asks the proxy for the host.** It connects to the proxy, writes `CONNECT host:port` and a `Host` header, reads the
first line of the answer within 5 seconds and closes the connection. A 2xx is `Reachable`. Any other line, a line that is no
status line, a line that does not end within 512 bytes and a closed connection are the new reason `ProxyRefused`, and no answer in time
is `ConnectionTimedOut`. The causes of a proxy that cannot be reached are the ones of a host, with sentences that say "the
proxy". The line that the proxy sent is quoted in the log of the agent after it is cut to 100 characters and every byte
that is not printable ASCII is made a question mark. A probe that only connected to the proxy would call the host reachable
while the proxy answers `403` or `502`. The longest a probe takes grows from two steps to three.

**`ProxyRefused` is a reason of `GitHostReachable` and not of `Synced`.** `Synced` stays `FetchFailed`, and the log of the sync
pod has the words of Git (`CONNECT tunnel failed, response 403` in the agent image), as the condition message is a fixed
sentence ([ADR 0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md)). A Treebind with no proxy has no proxy to refuse, so the operator
writes `OtherReason` for it from an agent of another release.

Not chosen:

- **A proxy of the whole cluster, in the chart.** A default that a Treebind overrides can be added to this field later
  without breaking it. Hosts inside the cluster would need a list of hosts that skip the proxy.
- **A Secret for a proxy that asks for a login.** It can be added to `network` later. A `407` is `ProxyRefused` meanwhile.
- **`HTTPS_PROXY` in the pod.** Git would then read the variables of the agent's environment, which the Runner builds from
  nothing so that none of them reaches Git.
- **`ProxyRefused` on `Synced` too.** It would make three more places of the agent say the new reason, and `Synced` already
  says that the fetch failed, and the log of the sync pod has the proxy's words.
- **TLS to the proxy, SOCKS, ssh through a proxy.** A host that offers ssh over port 443 needs none of them
  ([reaching a Git host](../restricted-networks.md#ssh-over-port-443)).

## Consequences

- A Treebind without the field has the pod template of today, so nothing restarts when the operator is updated.
- A proxy that is set for a host that it does not reach makes `Synced` `False` with `FetchFailed` and `GitHostReachable`
  `False` with `ProxyRefused`, which tells the proxy's rules from the host.
- The proxy sees the name of the host and the volume of the traffic, and not the token. A proxy whose authority is put in
  `caBundleConfigMapRef` reads the token ([ADR 0071](0071-a-treebind-names-the-certificate-authorities-of-its-git-host.md)).
- A setting for an address in the config of the repository (`http.<url>.proxy`), or for the remote that the address names
  (`remote.<url>.proxy`), beats a proxy of the Runner, as Git orders settings. The check of the Git directory refuses the
  sections that hold them before Git starts, as it does for `http.<url>.sslVerify`.
- The host of the address is an IPv4 address of four decimal numbers with no leading zero, a name whose last part begins
  with a letter, or an IPv6 address in brackets. libcurl reads `010.0.0.1` as 8.0.0.1 and `127.1` as 127.0.0.1, and the
  probe would look the same text up as a name, so these are refused. One expression holds the API's rule and the agent's
  check to the same addresses, and a test compares the two.
