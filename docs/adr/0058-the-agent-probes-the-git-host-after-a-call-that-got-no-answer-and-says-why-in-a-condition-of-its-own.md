# 0058. The agent probes the Git host after a call that got no answer, and says why in a condition of its own

- Status: accepted
- Date: 2026-12-01
- Issue: #77
- Extends: [0004](0004-treebind-status-conditions.md), with a condition of its own,
  [0011](0011-the-agent-status-endpoint.md), with a field of the report,
  [0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md), with a hook of the Runner,
  [0030](0030-the-agent-is-ready-after-its-first-pull-and-stays-ready-while-it-runs.md), whose heartbeat knows the probe,
  [0038](0038-the-operator-records-an-event-and-a-metric-where-it-writes-a-condition-of-the-sync.md), with the events and the
  series of that condition, and [0054](0054-the-treebind-says-that-changed-files-are-left-out-in-a-condition-that-names-none.md),
  whose condition this one is made like

## Context

FR-20 asks that every call to the Git host has a timeout and that a host that cannot be reached is a condition with the
cause; R-33 is a network policy that blocks the sync pod's egress and a sync that then fails in a way that nobody can read.

Every Git call already has a deadline: the Runner gives each command the timeout of the call or its own, 2 minutes, and 30
for a fetch or a push (ADR 0013), and ssh ends a connection to a silent host in 30 to 75 seconds (#229). What was missing is
the cause. A host that cannot be reached made `Synced` `False` with `FetchFailed`, the reason that a missing repository and
a 403 have too, and the message sent the reader to the log of the sync pod.

The words of Git do not tell the causes apart. With the Git (2.56.1) and the ssh (OpenSSH 10.6) of the agent image, against a
closed port, a name that does not exist, no network, a listener that never accepts and one that accepts and says nothing:

| Cause | ssh | https |
| :-- | :-- | :-- |
| the name does not resolve | `Could not resolve hostname` | `Could not resolve host` |
| the port is closed | `Connection refused` | `Could not connect to server` |
| there is no route | `Network is unreachable` | `Could not connect to server` |
| the packets are dropped | `Connection timed out` after 30 seconds | nothing for 30 seconds, then the deadline of the Runner |
| the host accepts and says nothing | ends at `ConnectTimeout` | still running after 55 seconds with `http.lowSpeedLimit` and `http.lowSpeedTime` set |

Reading them would be one list of strings for each transport, tied to the version of Git, and would still miss causes.

## Decision

### A probe after a call that got no answer

The Runner tells the agent how each command that asks the repository ended, `ls-remote`, `fetch` and `push`, which are all the
calls to the host that the checkout, the pulls and the pushes make (`git.Options.Asked`). What the end says of the host:

- **It answered**: the command succeeded; the host refused the credential (`AuthenticationFailed`, ADR 0049); ssh did not
  accept the key that the host offered (`HostKeyMismatch`, `HostKeyUnknown`, ADR 0056); Git refused its certificate
  (`CertificateNotTrusted`, ADR 0071); the command wrote more than its limit;
  or it failed after it wrote to its standard output, which Git does only once the repository has answered: the refs of
  `ls-remote`, and the status of the refs of a push that a protected branch, a hook or a rule refused, or that was not a
  fast-forward. A connection was made for each of them.
- **It says nothing of the host**: the command was stopped because its caller gave up, could not start, was not allowed, the
  look at the Git directory refused it, or the volume refused a write (`diskspace.Exhausted`, `git.VolumeRefused`). The
  volume's failures are the volume's, and a fetch that the volume refused had an answer from a `ls-remote` before it.
- **It failed unexplained**: an exit status otherwise, or the deadline of the Runner. The host may not have been reached, or it
  may have said no, as for a repository that is not there or a 403. The words are not read for it.

After each try of the checkout, of a pull and of a push, the agent looks at what the calls of the try said, and the last call
that said anything decides. An answer makes the host reachable, with no probe. A failure that is unexplained is followed by
one probe. A try whose calls said nothing, or that made none, as a pull that could not read the checkout, leaves what the
report says.

The probe looks up the host of `spec.repository.url` with Go's resolver (the agent is built without cgo) and opens a TCP
connection to the port: the one of the address, or 22 for `ssh://` and 443 for `https://` (the CRD admits no other scheme
but `http://`, which the agent refuses, ADR 0018). It sends nothing and closes it. The lookup has 5 seconds, and then the
connection 5 seconds for all the addresses, which are tried in turn, each with its share of what is left and at least 2
seconds, as Go's dialer shares them. The causes come from the errors of Go:

| Error | Reason |
| :-- | :-- |
| a `net.DNSError`: no such name, no answer in time, a server that failed | `HostNotResolved` |
| `ECONNREFUSED` | `ConnectionRefused` |
| `ENETUNREACH`, `EHOSTUNREACH` | `NetworkUnreachable` |
| `ETIMEDOUT`, or the 5 seconds of the step | `ConnectionTimedOut` |
| any address opens | `Reachable` |

When all the addresses fail, the reason is the one that says most of the host: a refusal, then a timeout, then a missing
route. An error of the connection that is none of these is a probe that could not tell: a process that has no file
descriptor left, and `EPERM`, `EACCES` and `EADDRNOTAVAIL`, which a rule of the node or the pod, a security module or a
missing source address give, and which the probe cannot tell from one another. Every error of the lookup is
`HostNotResolved`: Go wraps them all in a `DNSError` and lets only its own timeouts through, so a fault of the pod's own that
strikes the lookup, as no file descriptor left, reads as one of DNS; it fails Git as well.

The time of the connection is shared as Go's dialer shares it, so of a name with many addresses whose first ones drop the
packets, the later ones may not be tried: with 5 seconds and at least 2 for each, a fourth address is not reached when the
first three drop, and the probe says `ConnectionTimedOut` although the fourth would open. ssh, with its 30 seconds for each
address, can reach it.

**When it runs.** In the loop, after the try and before its result is published, so that the report never shows the failure
of a try beside what the host was before it. Never beside a call: a call that hangs is ended by its own deadline first, and
the probe follows it. Once for each try that failed, and a try that failed for the host waits longer before the next (ADR
0024), so the probe never asks the host more often than the agent does already (R-19). Before it the loop promises the
liveness probe the 15 seconds that it may take (`reach.Timeout`: 10 for the lookup and the connection, and 5 more for the
answer of a proxy), as it promises a Git command its timeout (ADR 0030). It returns when its
steps have had their time, and nothing that it started writes to the report afterwards.

### The report: a field of its own

The report gets `reachability`, a check named `Reachability`: `Passed` with `Reachable`, or `Failed` with the cause, and a
message with the host, the port, the addresses and the words of Go, for the report and the log. It is absent until a call to
the host has said anything since the agent started, and after a probe that could not tell, because what it said before the
call that failed is no longer known to hold.

**It is not one of the checks**, as the approach on #77 said it would be. An operator of an earlier release makes `Synced`
`False` from every check that failed, and takes a reason that it does not know for `SyncFailed`, which waits for a person: a
host that cannot be reached would have made `Ready` `False` while it wrote `SyncFailed` in place of `FetchFailed`. That
happens wherever the operator and the agent are of different releases with the same pod template: an agent image that is
pinned apart from the operator, as `agent.image` of the chart or `AGENT_IMAGE`, and kept while the operator is rolled
back. A field of its own is ignored by such an operator (ADR 0011), and a
check is no step of the sync. A test of the operator holds the reason with its own `failedStep`.

### The condition

The status poller writes `GitHostReachable` from it, as it writes `FilesLeftOut` (ADR 0054):

| Status | Reason | When |
| :-- | :-- | :-- |
| `True` | `Reachable` | The last call to the host got an answer, or failed and the probe opened a connection |
| `False` | `HostNotResolved`, `ConnectionRefused`, `NetworkUnreachable`, `ConnectionTimedOut` | The probe found the cause |
| `False` | `OtherReason` | The agent, of another release, found a cause that this operator does not know |
| `Unknown` | `SyncPending` | The report has no `reachability`: no call has said anything since the agent started, the probe could not tell, or the agent is of a release before this one |
| `Unknown` | `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated` | As for `Synced` |

- **The reasons are new**, one for each cause. `TimedOut` is the volume's (ADR 0009) and `ConnectionFailed` is the operator's
  when it cannot reach the agent (ADR 0015), so neither is used again.
- **The messages are fixed sentences** for the reason. They name neither the host nor an address, and hold nothing that the
  agent wrote (ADR 0037): the report and the log of the sync pod do.
- **`Synced` and `Ready` do not change.** `Synced` keeps `FetchFailed` or `PushFailed`, which wait for the repository, so a
  Treebind that has synced stays `Ready` while its host cannot be reached.
- **What clears it** is any later call that gets an answer: the `ls-remote` that every pull and the checkout begin with, or
  a push. The agent keeps it in memory, so after a restart it is `SyncPending` until the first call.
- **Events and the metric** are those of the other conditions of the poller (ADR 0038): a `Warning` when it turns `False` or
  changes its cause while `False`, a `Normal` when it turns `True` from `False`, none when it turns `True` from `Unknown` or turns
  `Unknown`, and a series in `treebind_status_condition` and `treebind_sync_outcome_changes_total`.

### Timeouts

Every Git call has a deadline already, and this record adds no other: the agent starts git only through the Runner (ADR
0013), and the Runner gives each command the timeout of its call, its own when the call gives none, and `DefaultTimeout` when
its options give none. A test of package `git` holds both: each way of the Runner to run a command gets a deadline, and
nothing in the agent but the Runner starts a program. No call without one was found.

## What was tried

On kind (Kubernetes 1.37, kindnet, which enforces NetworkPolicy), from a pod with the labels of the sync pod, the image of the
agent's base with the probe of the agent and Git 2.56.1 in it, and the pod's `resolv.conf` (`ndots:5`, four search domains):

| Case | The probe | Git in the same pod |
| :-- | :-- | :-- |
| A name that does not exist, with DNS | `HostNotResolved` in 5 to 23 ms | ssh `Could not resolve hostname`, https `Could not resolve host`, at once |
| DNS dropped by a policy | `HostNotResolved` at 5 s; Go's resolver alone gave up after 40 s | ssh `Temporary failure in name resolution` after 20 s, https `Could not resolve host` after 22 s |
| The Git host dropped by a policy | `ConnectionTimedOut` at 5 s; Go's dial alone had no answer after 60 s | ssh `Connection timed out` after 30 s; https `Could not connect to server` after 2 minutes 10, past the deadline of `ls-remote` |
| A closed port of a pod | `ConnectionRefused` at once | ssh `Connection refused`, https `Could not connect to server`, at once |
| An IPv6 address in the IPv4 cluster | `NetworkUnreachable` at once | ssh `Network is unreachable` |
| A port that a Service does not have, and `203.0.113.10` | `ConnectionTimedOut` at 5 s | ssh `Connection refused`, https `Could not connect to server`, after 21 s, and Go's dial alone the same: a refusal from outside the cluster, upstream of the machine of the test |

So 5 seconds give the answer of DNS whether it answers or not, and a name that DNS does not answer for is `HostNotResolved`
like one that does not exist. The last row is the one where the probe and Git disagree: a path that drops for longer than 5
seconds and then refuses is a timeout for the probe. The agent itself, on the same cluster, with `sync-agent-egress` of
[the network policies](../network-policies.md) on a Treebind over ssh: `HostNotResolved` 49 seconds after the policy without the
DNS rule was applied, `ConnectionTimedOut` 80 seconds after the DNS rule was added, `Reachable` 59 seconds after the rule for the
Git server was added, and `ConnectionRefused` for a port that nothing listens on; `Synced` said `FetchFailed` and `Ready` stayed
`True` throughout. The tests of the probe use loopback: a closed port, a listener whose queue is full, which drops the first
packet as a firewall does, and a DNS server of the test that says there is no such name or does not answer, with two
addresses of which one opens, an IPv6 address and a name in capitals.

Not tried: an https Treebind with the agent (the development Git servers are ssh and `git://`), a CNI other than kindnet, a
firewall outside the cluster that drops, a cluster of IPv6 or of both families, NodeLocal DNSCache, a resolver with a first
nameserver that does not answer and a second that does (5 seconds are one timeout of a nameserver, so the probe would say
`HostNotResolved` where the C library of Git goes on to the second), an operator of an earlier release with an agent of this
one, and Helm.

## Consequences

- A host that cannot be reached shows in `kubectl describe treebind` with its cause, and an alert can match on
  `treebind_status_condition{condition="GitHostReachable", status="False"}`.
- The cause comes within 10 seconds of the end of the call that failed, or 15 through a proxy. The call itself ends when Git gives up or at its
  deadline: about 30 seconds for ssh to a host whose packets are dropped, and the 2 minutes of `ls-remote` for https.
- A host that accepts the connection and then says nothing is `Reachable`, with a `FetchFailed` whose message says that Git
  timed out. A certificate that the agent does not trust is `Reachable` too: the connection opens, and the check of the step
  says why the call failed, `CertificateNotTrusted` ([ADR 0071](0071-a-treebind-names-the-certificate-authorities-of-its-git-host.md)),
  and the CA bundle that the Treebind names is what cures it.
- Without a proxy the probe goes straight to the host, as Git does. With the proxy of a Treebind it connects to the proxy and
  asks it for the host with `CONNECT`, because it would otherwise say `ConnectionTimedOut` for a host that the proxy reaches
  ([ADR 0072](0072-a-treebind-names-the-https-proxy-of-its-git-host.md)).
- A name that resolves to several addresses is reachable when one of them opens, which is what ssh and Go's dialer do; the
  message of the report lists the addresses.
- An agent of a release before this one sends no `reachability`, and the condition stays `Unknown` with `SyncPending` until
  the operator replaces it, which it does when it upgrades, unless the agent image is pinned. An operator of a release before
  this one ignores the field.

## Alternatives

- **The words of Git as reasons of `Synced`**, as for the host keys (ADR 0056). One condition fewer, and the words cannot tell a
  closed port from a missing route over https, nor say anything for dropped packets.
- **A probe at every interval**, or while a call runs. It would ask the host when the sync works, for a result that nobody
  uses, and a probe beside a call is a second connection while the first one holds.
- **The check among the others.** See above: an operator of an earlier release would make `Ready` `False` for it.
