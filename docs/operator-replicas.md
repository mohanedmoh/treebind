# Operator replicas and leader election

The operator runs as two replicas with leader election. This page says what that
gives you, how a failover goes and how long it takes, where the replicas are
placed, and how to run one replica for development.

## What two replicas give

Availability of the control loop. They do not reconcile in parallel: one replica,
the leader, reconciles every Treebind, and the other waits as a standby. If the
leader's pod or node goes away, the standby takes over within seconds, and an
update of the operator or a drain of a node never leaves the cluster without a
replica that can take the lease.

The sync pods that the operator creates do not depend on the operator once they
run, so a failover does not interrupt a sync. What waits during a failover is the
reconciling itself: a Treebind that you create or change in that window is handled
as soon as a leader exists.

Both replicas serve the health probes and the metrics endpoint, and a standby
reports ready: `/readyz` does not depend on holding the lease. A ready pod therefore
does not tell you who leads; the lease does (see [Checking](#checking)). The metrics
Service selects both pods, so a request through the Service reaches either one, and
only the leader's reconcile counters move. The metrics of the Treebinds, and their
events, come from the leader alone: the standby serves none of them, and a new leader
makes them again at its first poll of each Treebind
([metrics and events](metrics-and-events.md#metrics)). The one exception is the receiver of the webhook of the Git host, when it is
turned on (`receiver.enabled`): both replicas serve it, since a Service sends a delivery to either one, and each counts
`treebind_webhook_deliveries_total` for the deliveries that it answered.

## How failover works

Every replica runs with `--leader-elect`. It asks for a Lease named
`c4984a8a.example.org` in the namespace the operator runs in. The replica that holds
it reconciles and renews it; the others keep trying to take it. The Role that allows
this is namespaced, so leader election adds no cluster-wide permission.

The timings are set in `cmd/operator/main.go`, and a test keeps this table in step
with them:

| Setting | Value | What it does |
| :-- | :-- | :-- |
| Lease duration | 15 seconds | How long a standby waits after the last renewal it saw before it takes the lease. |
| Renew deadline | 10 seconds | How long the leader keeps trying to renew before it gives up and exits. |
| Retry period | 2 seconds | How often every replica tries to acquire or renew. Each wait is lengthened by up to 120%, so a retry comes 2 to 4.4 seconds after the last. |

There are two kinds of failover.

- **A planned handover**: a rolling update, a drain or a deleted pod. The leader
  stops its controllers when it gets the termination signal, and then gives the lease
  up, so a waiting replica takes it at its next retry: within about 4.4 seconds, and
  at once for a replica that has just started. A leader whose controllers are still
  busy when the 10 second termination grace period ends is killed, and then the
  handover is the second kind below. Measured on a kind cluster, the lease
  changed hands in under a second, and a Treebind created right after the delete was
  reconciled about a second later.
- **A crash or a lost node**: the lease is not released, so the standby waits for it
  to run out, 15 seconds after the last renewal it saw, and then one retry. Measured
  on a kind cluster with the leader's process killed, a Treebind created right after
  was reconciled 15.6 to 18.5 seconds later.

The renew deadline is shorter than the lease duration on purpose. A leader that
loses contact with the API server stops reconciling after 10 seconds and exits, and
the kubelet restarts it as a standby; a standby cannot take the lease before 15
seconds have passed, so two replicas never reconcile at the same time.

## Where the replicas run

- **Spread**: a soft topology spread constraint prefers different nodes. It does not
  require them, so both replicas still start on a cluster with one node, such as kind
  or k3s. It counts only the pods of the same revision, which keeps the replicas
  apart across an update too. [ADR 0014](adr/0014-operator-replicas-and-their-placement.md)
  gives the reasons.
- **Rolling update**: `maxSurge: 1` and `maxUnavailable: 0`. An update starts a third
  pod, waits for it to be ready, and only then stops an old one, so two replicas are
  ready throughout.
- **PodDisruptionBudget**: `maxUnavailable: 1`, so a drain evicts one replica at a
  time and waits for it to be replaced before it evicts the other. A replica that is
  not ready can always be evicted, so a broken replica never holds a node. A budget
  of `maxUnavailable` and not `minAvailable` stays at one when you run a single
  replica, so it never blocks a drain.

The Helm chart takes each of these from a value, and `config/manager` carries the
same settings for `kubectl` and `kustomize`:

| Value | Default | What it sets |
| :-- | :-- | :-- |
| `manager.replicas` | `2` | The number of replicas. |
| `manager.strategy` | rolling update, surge 1, unavailable 0 | The Deployment strategy. |
| `manager.podDisruptionBudget.enabled` | `true` | Whether the chart installs the PodDisruptionBudget. |
| `manager.podDisruptionBudget.maxUnavailable` | `1` | How many replicas a drain may evict at once. |
| `manager.topologySpreadConstraints` | soft spread over nodes | Set it to `[]` to leave the placement to the scheduler, or to your own list, such as the required spread of [After a node was lost or drained](#after-a-node-was-lost-or-drained). |
| `manager.affinity` | none | Your own affinity rules. For replicas that must not share a node, use the required spread of [After a node was lost or drained](#after-a-node-was-lost-or-drained), which keeps `manager.strategy` as it is. |

## After a node was lost or drained

The spread of the replicas over nodes is a preference of the scheduler when it places
a pod, and nothing moves a pod that runs. The replica of a node that is lost or
drained is replaced on a node that is there, which can be the node of the other
replica, and both stay on it after the first node is back. The loss of that one node
then takes both, and until a replica runs again no Treebind is reconciled and no
status is updated, although the sync pods on the other nodes keep syncing. Once every
node is back, look where the replicas are, and when they share a node, replace them:

```sh
kubectl -n treebind-system get pods -o wide
kubectl -n treebind-system rollout restart deployment/treebind-controller-manager
```

The column NODE of the first command names the node of each replica. The restart
replaces them one at a time, as an update does, and the spread prefers different
nodes for the new ones.

On a cluster that always has two nodes or more for the operator, you can make the
spread required instead, so that the scheduler does not place a replica on the node
of the other one. This values file is the default spread of the chart with
`whenUnsatisfiable: DoNotSchedule` in place of `ScheduleAnyway`:

```yaml
manager:
  topologySpreadConstraints:
    - maxSkew: 1
      topologyKey: kubernetes.io/hostname
      whenUnsatisfiable: DoNotSchedule
      labelSelector:
        matchLabels:
          app.kubernetes.io/name: '{{ include "treebind.name" . }}'
          control-plane: controller-manager
      matchLabelKeys:
        - pod-template-hash
```

Pass it to `helm upgrade --install` with `--values`. Helm replaces a list as a whole,
so the file gives the whole constraint: a `--set` of the one field would leave out the
rest. With it, the replica of a lost or drained node is not placed beside the other
one. When no node without a replica can take it, it stays Pending until its node is
back, and then starts there, so the replicas need no restart. An update still starts
its extra pod first, on two nodes too, because the constraint counts only the pods of
the new revision. What it costs:

- A node counts even when the replicas cannot run on it: a node that is cordoned or
  not ready, or that has a taint the operator does not tolerate, such as a
  control-plane node. With one other node, the second replica stays Pending and the
  operator runs as one replica. A node that `manager.nodeSelector`, or a required
  node affinity in `manager.affinity`, leaves out does not count, and where only one
  node counts, as on a cluster of a single node, both replicas run on it.
- A drain of one of two nodes evicts its replica, because the PodDisruptionBudget lets
  one replica be unavailable, and goes on. The new replica stays Pending until the
  node is uncordoned, and until then the budget allows no disruption, so a drain of
  the other node waits.
- A node that is deleted no longer counts. When a node is deleted and a new one takes
  its place, as a cluster autoscaler or a managed node group does, the replicas can
  still end up on one node, and you replace them as above.

The [descheduler](https://github.com/kubernetes-sigs/descheduler) can do the restart
for you on a cluster that runs it. Its `RemoveDuplicates` plugin evicts the second pod
of a ReplicaSet on one node, through the budget, and the spread prefers another node
for the new one. Its `RemovePodsViolatingTopologySpreadConstraint` plugin does the
same for the required spread, and for the default one only when its `constraints`
argument names `ScheduleAnyway`, because it leaves soft constraints alone by default.

A sync pod on a node that is lost is not replaced as a replica is, because it is the
one pod of a StatefulSet:
[when the node of a sync pod is drained or lost](node-loss-and-drain.md) says what to
do for the sync pods.

## Running one replica

One replica is enough to develop on, and the operator still works with it: it holds
the lease on its own.

```sh
# a cluster from make dev, or one installed from config/
kubectl -n treebind-system scale deployment/treebind-controller-manager --replicas=1

# the Helm chart
helm upgrade --install treebind oci://ghcr.io/mohanedmoh/charts/treebind --version <version> \
  --namespace treebind-system --create-namespace --reuse-values --set manager.replicas=1
```

`<version>` is the version of the release without the leading `v`. The chart and the release have the same version, so for an
installed release it is the APP VERSION of `helm list --namespace treebind-system`, and for a new one the version that
[the quickstart](quickstart.md#1-install-the-operator) installs.

`make deploy` and `make dev` set the count back to two the next time they run.
To run the operator from your machine, use `make run`: it does not pass
`--leader-elect`, so it takes no lease and reconciles at once. Stop the in-cluster
operator first, or both reconcile.

## Checking

```sh
kubectl -n treebind-system get pods -l control-plane=controller-manager
kubectl -n treebind-system get lease    # HOLDER names the pod that leads
kubectl -n treebind-system get pdb      # ALLOWED DISRUPTIONS is 1
kubectl -n treebind-system logs -l control-plane=controller-manager --prefix
```

A standby logs its start-up and `Attempting to acquire leader lease`, and nothing about
reconciling until it leads (with the receiver on it also logs a delivery that it could not give to an agent). When both replicas start at the same moment, the one that loses the race to create
the lease logs `Error initially creating lease lock ... already exists`. That is
expected, and it keeps waiting.
