# 0091. The operator gives the agents of a Git host a floor under their pull interval

- Status: accepted
- Date: 2026-12-22
- Issue: #249
- Extends: [0024](0024-the-agent-pulls-on-a-schedule-that-spreads-the-load-and-waits-longer-while-the-repository-fails.md),
  whose interval is now the shortest wait that the spec asks for and not the one the agent is held to, and
  [0011](0011-the-agent-status-endpoint.md), with a field of the report and a second file of the ConfigMap that the sync pod
  mounts

## Context

Every sync pod of a cluster, and every sidecar, asks its Git host about the repository once every `spec.sync.interval`, 30
seconds by default. The first pull of each is spread over the interval by a hash of the Treebind, so that the agents do not come
together, but the number of requests is not bounded: a thousand Treebinds that pull every 30 seconds are 2,000 polls a minute on
one host. Git hosts limit what one client may ask. GitHub recommends at most 15 Git read operations a second for one repository,
and GitLab.com allows 600 Git operations over SSH a minute for one user, project and command. A host that is asked too often
refuses the requests of every Treebind that uses it (R-19).

The agents have no connection to each other, and none to the Kubernetes API (NFR-16). Only the operator sees every Treebind of
the cluster.

## Decision

**The operator gives each agent a floor under its pull interval**: the shortest time that it may leave between two pulls. It
counts the Treebinds by the host of their repository, and when their intervals together ask a host for more polls a minute than
a budget allows, it gives the Treebinds that would ask for more than their share a longer wait. The agent waits the longer of
`spec.sync.interval` and the floor between two pulls. It reads the floor from a file, `pull-floor`, of the ConfigMap that the sync
pod and the sidecar already mount with the keys of the status endpoint ([0011](0011-the-agent-status-endpoint.md)), so the floor
reaches it with no connection to the operator, no restart and no change of the pod template. It reports the floor that it holds
as `pullFloorSeconds`.

**The budget** is 600 polls a minute for each host, which is 10 a second, under what GitHub recommends for one repository. The
installation can set it, for every host or for one, and 0 turns it off. No field of the spec of a Treebind changes it: whoever
may create a Treebind may not raise the share of their own.

**A host has its own budget, shared between the namespaces first and then between the Treebinds of each.** A namespace with many
Treebinds, or one with short intervals, does not take the share of the others. In each step, what a member does not use goes to
those that ask for more (max-min fairness). A Treebind that asks for less than its share keeps its interval.

**What the agents are told moves in steps.** A floor that rises is written a tenth higher than it is counted, and one that
falls is written again when it has fallen by a fifth, so that a Treebind that comes or goes does not rewrite every ConfigMap
of the host. A host that had floors and is within its budget again keeps floors while it is asked more than nine tenths of it,
counted anew against those nine tenths and never longer than before. On a host that is over its budget nothing is kept from
an earlier count, so a namespace that has come under its share loses its floor. A restart of the operator counts anew.

**The first pull is not floored.** It stays in the phase of `spec.sync.interval`, so that a sync pod is ready as soon as before,
and a replacement of the sync pods (ADR 0060) takes no longer. Until a pull has not failed, the failures are tried again
from the interval too, so that a start that cannot reach the host yet, as when the network of the pod is not ready, does not
wait out a long floor. A host that is down or that refuses the credentials is then asked with the wait of ADR 0024, which grows
to 10 minutes.

**A push that did not work waits the floored interval** before it is tried again, worked out from the floor as it is then.

**Pushes, the calls of a start and REST calls are not counted.** A push is made when there is a commit to send, and the commits of
an hour are bounded already (ADR 0035). A start asks the host once or twice, and agents start rarely. A pull request is
made after a push.

**A floor that cannot be read holds.** A file that is not there is no floor, so an agent of an operator that gives none pulls at
its interval. A file that is there and cannot be read keeps the last floor that was read.

## Consequences

- With a budget, the number of polls a minute on a host no longer grows with the number of Treebinds. It is bounded by the
  budget, give or take the jitter of each agent.
- The price is latency: past the budget, a change of the repository reaches the volume later. A delivery of a webhook (ADR 0088)
  still calls for a pull, but not sooner after the last one than the floor.
- A Treebind that pulls more slowly than its share is not slowed, and a cluster under the budget sees no change at all.
- A floor that falls lets the agents whose wait it ends pull within a minute or two, as the kubelet brings them the new file,
  which is a burst once. A pull that a webhook calls for comes at the floor with no jitter, so a host with many deliveries gets a
  little more than the budget. A floor is at most 24 hours, which holds the budget up to 1,440 Treebinds for each poll a minute.
- `Synced` waits four intervals for a step that heals itself (ADR 0090), and has to count with the floored interval, or a host
  with a floor would turn `Synced` `False` for a step that is tried again no sooner than the floor.
- An agent of an earlier release ignores the file and pulls at its interval until its sync pod is replaced.
- The floor is per cluster. Two clusters that use one host each have their own budget.

## The other ways

- **A lock or a token in a shared store that the agents ask before each fetch.** The agents would need a connection to it, and
  to the Kubernetes API or a new server, which NFR-16 keeps from them, and a fetch would wait for an answer that might not come.
- **A proxy that all Git traffic goes through, which limits it.** It would be a new component that every Treebind needs, with the
  credentials of every repository passing through it, and the SSH traffic of one repository would not be told from another's.
- **A longer default interval.** It costs every cluster, also the small ones, and bounds nothing.
- **An equal share for every Treebind.** A namespace with many Treebinds would take the share of one with few.
