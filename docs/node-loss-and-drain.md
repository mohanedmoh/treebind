# When the node of a sync pod is drained or lost

Each Treebind has one sync pod, the one replica of the StatefulSet `<name>-sync`, and a writer lock on the volume keeps a second
agent from writing while the first one holds it
([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)). While that pod is gone, nothing is synced.
This page is for the person on call when the node of a sync pod is drained or lost: what happens, what to check, what to do, and
how long the sync stops on each kind of storage.

The two cases differ in one thing. A drain tells the agent to stop, and it gives the lock up, so the next sync pod takes over
within seconds. A node that is lost tells nobody anything: Kubernetes does not replace the sync pod until the node is back or a
person has confirmed that it is down, and the next agent then waits a TTL of the lock, 30 seconds, before it takes over.

The replicas of the operator run on nodes too, and
[after a node was lost or drained](operator-replicas.md#after-a-node-was-lost-or-drained) says what to check for them. The times
on this page that are marked measured come from
[the end-to-end specs on three nodes](development.md#the-end-to-end-specs-on-three-nodes), on kind, and
[recovery time per storage type](#recovery-time-per-storage-type) says what is measured and what is not.

## Which sync pods run on a node

Every sync pod has the label `app.kubernetes.io/managed-by=treebind-operator` and is called `<name>-sync-0`, after its Treebind.
The first command lists the sync pods of a node, and the second shows `Ready`, `Synced` and `Conflict` of every Treebind:

```sh
kubectl get pods -A -l app.kubernetes.io/managed-by=treebind-operator --field-selector spec.nodeName=<node> -o wide
kubectl get treebinds -A
```

## A planned drain

`kubectl drain` cordons the node and evicts its pods through the eviction API, which respects PodDisruptionBudgets and gives each
pod its grace period ([safely drain a node](https://kubernetes.io/docs/tasks/administer-cluster/safely-drain-node/)):

```sh
kubectl drain <node> --ignore-daemonsets
```

**No PodDisruptionBudget holds the sync pod.** The operator makes none. A budget for a single pod can only let it go or hold every
drain: one that allows no eviction, such as `minAvailable: 1` or `maxUnavailable: 0`, keeps a drain of its node from ever
finishing, which is what such a budget means to Kubernetes
([specifying a PodDisruptionBudget](https://kubernetes.io/docs/tasks/run-application/configure-pdb/#specifying-a-poddisruptionbudget)).
Do not make one that selects a sync pod, and leave the sync pods out of a policy that gives every workload a budget. A drain that
such a budget holds says `Cannot evict pod as it would violate the pod's disruption budget` again and again, and
`kubectl get pdb -A` shows the budget with `0` under `ALLOWED DISRUPTIONS`.

What happens to the sync pod:

1. The agent is told to stop and has the grace period of the pod, the 30 seconds that Kubernetes gives by default. It finishes
   an update that it is writing into your directory, for up to 10 seconds, stops Git so that Git removes its own lock files,
   gives the writer lock up, and logs `the agent stopped on request`
   ([ADR 0028](adr/0028-the-agent-stops-git-gently-and-removes-the-lock-files-that-a-stopped-git-leaves.md),
   [ADR 0023](adr/0023-the-agent-holds-the-writer-lock-from-before-the-checkout.md)). What was not committed or pushed yet stays on
   the volume, and the next agent takes it up.
2. The StatefulSet makes the pod again once the old one is gone, and the scheduler places it where the claim lets it run
   ([below](#where-the-new-sync-pod-goes)).
3. The new agent finds the lock given up and takes it at its first look, opens the checkout and pulls. The pod is ready after the
   first pull that passes, and the Treebind is `Synced` again at the operator's next read of the report. That read comes every 30
   seconds while the reads succeed, and about a minute after one failed, as one does while the old pod stops.

Measured on kind, with a claim that every node mounts and with files written in the application and commits pushed from Git all
along: the drain was done in 2 to 7 seconds, the new agent took the lock 2.5 to 8 seconds after the old one had stopped, the
Treebind was `Synced` again about 60 seconds after the drain began, and every file was on both sides, added once.

Two flags of the drain matter:

- A sync pod with the `passwd` init container, which [any user ID](pod-security.md#any-user-id) and a `spec.agent.runAsUser` other
  than 65532 give it, has an `emptyDir`, and `kubectl drain` refuses it without `--delete-emptydir-data`. The volume holds only a
  passwd file, which is written again when the pod starts. So does a sync pod of a Treebind with
  [`spec.commit.signing`](local-changes.md#it-signs-what-it-commits) or
  [`spec.repository.verification`](pull.md#it-verifies-what-it-pulls): its `emptyDir` is the 16 MiB of the temporary files of a
  signature or of its check. The cluster autoscaler may take their node down: both pods list their volumes in
  `cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes`.
- Leave `--grace-period` out, so that the grace period of the pod applies. An agent that is killed before it has given the lock
  up makes the next one wait a TTL, and an update that it was writing is undone by the next agent and applied again.

### Where the new sync pod goes

| The claim | The new sync pod | What it waits for |
| :-- | :-- | :-- |
| `ReadWriteMany` | Runs on any node that takes it | Nothing: the lock is handed over at once |
| `ReadWriteOnce`, with `spec.placement.appSelector` | Runs on the node of a pod that `appSelector` selects, which after the drain is the application's new pod, through its required pod affinity ([where the sync pod runs](storage-support.md#access-modes-and-where-the-sync-pod-runs)) | A selected pod with a node: until there is one it is `Pending`, and `Ready` says `SyncPodUnschedulable` ([no application pod](storage-support.md#when-there-is-no-application-pod)). A disk that one node attaches at a time also has to be unmounted on the drained node, once both pods there are gone, detached from it and attached to the new one |
| `ReadWriteOnce`, without `appSelector` | Runs wherever the scheduler puts it, which on a cluster of several nodes can be away from the application, so that one of the two cannot mount the claim | Set `appSelector` |
| A local volume: `local-path`, a local PersistentVolume | Cannot run on another node, because the volume is on the drained one | `kubectl uncordon <node>` after the maintenance. Until then it is `Pending`, `Ready` says `SyncPodUnschedulable` with the scheduler's words `volume node affinity conflict`, and nothing is synced |

When the application's pods run on the drained node too, the drain evicts them with the sync pod, so the operator does not have to
[follow the application](storage-support.md#when-the-application-moves) here: both are made again, and the affinity places the
sync pod beside the application.

### After the drain

```sh
kubectl get pod <name>-sync-0 -n <namespace> -o wide
kubectl wait --for=condition=Ready treebind/<name> -n <namespace> --timeout=5m
kubectl get treebind <name> -n <namespace>
```

The first names the node of the new sync pod, the second waits for its first pull, and the third shows `Ready`, `Synced` and
`Conflict`. On a local volume the new sync pod cannot start before the node is uncordoned, so run `kubectl uncordon <node>` first
there, once the maintenance is done, or the wait runs out. After every start of a sync pod `Synced` is `Unknown` with `SyncPending` until the agent has seen the volume and the
repository agree ([Synced](agent-status.md#synced)). Once the maintenance is done, run `kubectl uncordon <node>`, and see whether
the replicas of the operator now share a node ([operator replicas](operator-replicas.md#after-a-node-was-lost-or-drained)).

### A shutdown that the node sees coming

A node that is shut down, or a spot or preemptible machine that its provider takes back with a notice, is like a drain for the
sync pod when something ends the pods before the machine stops: the kubelet's
[graceful node shutdown](https://kubernetes.io/docs/concepts/cluster-administration/node-shutdown/#graceful-node-shutdown), which is
off until its `shutdownGracePeriod` and `shutdownGracePeriodCriticalPods` are set, or a termination handler of your provider that
drains the node. The agent is then told to stop, and gives the lock up as above if the shutdown gives it the time. Check that a new
sync pod runs on another node. When the old one stays `Running` or `Terminating` on a node that is `NotReady`, the node was lost.

## A node that is lost

A node is lost when it stops without a drain: it lost its power, its machine was taken back without a notice, it froze, or the
network cut it off. Nothing tells the agent to stop. If the node is down, the agent's heartbeat on the lock stops with it; if the
node still runs, so may the agent.

### Recognise it

- `kubectl get nodes` shows the node `NotReady`, and its condition `Ready` is `Unknown`. Kubernetes marks a node so when its
  kubelet has not reported for 50 seconds, the default of `--node-monitor-grace-period`
  ([kube-controller-manager](https://kubernetes.io/docs/reference/command-line-tools-reference/kube-controller-manager/)).
- `Ready` of the Treebind is `False` with `SyncPodNodeNotReady`, and its message names the node and the pod
  ([the probes](agent-status.md#the-probes)). That is said only of a sync pod that was ready when its node was lost: one that was
  not ready yet, such as one before its first pull, or one with a readiness gate, keeps `SyncPodNotReady`. `kubectl get nodes` is
  the sign that always holds. After 3 minutes `AgentUnreachable` is `True` with `ConnectionFailed`, and `Synced` is
  `Unknown` with `AgentUnreachable`.
- The sync pod is `Running` on that node, and turns `Terminating` 5 minutes after the node was marked: Kubernetes evicts the pods
  of a node that stays unreachable
  ([taint based evictions](https://kubernetes.io/docs/concepts/scheduling-eviction/taint-and-toleration/#taint-based-evictions)), but
  cannot end them there.

```sh
kubectl get nodes
kubectl get treebind <name> -n <namespace> -o jsonpath='{range .status.conditions[?(@.type=="Ready")]}{.status}{"\t"}{.reason}{"\t"}{.message}{"\n"}{end}'
kubectl get pod <name>-sync-0 -n <namespace> -o wide
```

Measured on kind, with the container of the node paused: the node was `NotReady` about 42 seconds after the loss, and `Ready` said
`SyncPodNodeNotReady` at once. To be told of it, alert on
`treebind_status_condition{condition="Ready", reason="SyncPodNodeNotReady"} == 1` ([metrics](metrics-and-events.md#metrics)), and
on nodes that are not ready, for the sync pods that were not ready yet.

**Kubernetes does not replace the sync pod by itself.** A pod of a StatefulSet on a node that does not answer stays until the
kubelet comes back and ends it, until the Node is deleted, or until it is deleted by force, and the StatefulSet makes no second pod
of the same name meanwhile
([force delete StatefulSet pods](https://kubernetes.io/docs/tasks/run-application/force-delete-stateful-set-pod/)). The operator
does not delete it either, not even to [follow the application](storage-support.md#when-the-application-moves). The sync stops
until the node is back or a person acts. On a cloud the node controller deletes the Node of a machine that the provider says is
gone ([node controller](https://kubernetes.io/docs/concepts/architecture/nodes/#node-controller)), Kubernetes then deletes the pods
of that node ([pod garbage collection](https://kubernetes.io/docs/concepts/workloads/pods/pod-termination/#pod-garbage-collection)),
and the StatefulSet makes the sync pod again without anyone's help.

### Decide whether the node is down

Act only once you know that the node is down or fenced: its provider or its console says that the machine is stopped or deleted,
its power is off, or it is cut off from the network and from the storage so that nothing on it can write. `NotReady` is not
enough. It says only that the kubelet has not reported, which a network partition, an overloaded node and a node in the middle of
a restart show too. Kubernetes asks the same before the taint below: the node has to be shut down or powered off, and not
restarting ([non-graceful node shutdown](https://kubernetes.io/docs/concepts/cluster-administration/node-shutdown/#non-graceful-node-shutdown)).

What goes wrong when the node still runs:

- **The taint acts on the whole node.** It deletes by force every pod on the node that does not tolerate it, of every application,
  and has Kubernetes detach their volumes at once. A StatefulSet whose pod still runs there gets a second pod of the same name,
  which [the StatefulSet documentation](https://kubernetes.io/docs/tasks/run-application/force-delete-stateful-set-pod/) warns
  can lose data.
- **A disk that one node attaches can be corrupted.** The disk is detached from a node that can still be writing to it, and the
  next node mounts it. Kubernetes warns that volumes detached by force from a node where they are still in use can be corrupted
  ([forced storage detach](https://kubernetes.io/docs/concepts/cluster-administration/node-shutdown/#storage-force-detach-on-timeout)).
  The writer lock is a file on that same file system, and cannot guard a file system that two machines mount at once.
- **On a shared file system the lock keeps the agents apart, as far as a lease can.** An agent that still runs and reaches the
  volume renews the lock every 10 seconds, so the new agent waits for it and writes nothing, however long that is. An agent whose volume
  answers its renewals with errors for a TTL of its own clock counts the lock as lost and stops. One whose mount hangs, as a hard
  NFS mount does when its server cannot be reached, is held where it is until the mount answers again, as a frozen one is. And the
  lock is a lease and not a fence
  ([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)): an agent that was frozen or cut off after its
  last check of the lock, in the middle of a step, finishes that step when it wakes up.
  - A push is a compare-and-swap: the Git host moves the branch only while it is still at the commit that the agent read, and the
    agent never forces the branch that it follows, so an agent that wakes up does not write over what the new one pushed.
  - A commit and the fast-forward of a pull are compare-and-swaps of the branch of the checkout, and fail when the new agent has
    moved it.
  - The files that an update writes into your directory, and three updates of refs that ADR 0012 names, are not guarded by a
    compare-and-swap: Git writes the files before it checks the branch. An agent that wakes up can still write the files of an
    update that it had begun, under the new agent.
  - Before its next step it checks the lock, finds it lost, logs `the writer lock was lost to another agent, and this one stops`,
    and exits.

The end-to-end spec froze the agent between two steps, and once it woke up it made no slot of the lock, no commit and no push. An
agent frozen in the middle of a step is not measured.

### Move the sync pod

**When the node is down**, give it the out-of-service taint, as Kubernetes documents for a node that was shut down without its
kubelet noticing
([Kubernetes 1.28: non-graceful node shutdown](https://kubernetes.io/blog/2023/08/16/kubernetes-1-28-non-graceful-node-shutdown-ga/)):

```sh
kubectl taint nodes <node> node.kubernetes.io/out-of-service=nodeshutdown:NoExecute
```

Kubernetes then deletes by force the pods of the node that do not tolerate the taint, and detaches their volumes at once
([`node.kubernetes.io/out-of-service`](https://kubernetes.io/docs/reference/labels-annotations-taints/#node-kubernetes-io-out-of-service)).
That is every such pod of the node, the application's too, and it is what lets a disk that one node attaches move to another node.
A sync pod with a toleration that matches the taint, such as one in `spec.agent.tolerations` with `operator: Exists` and no key,
is not deleted by it: delete that one by force.

**To move the sync pod alone**, as when you may not taint nodes, delete it by force:

```sh
kubectl delete pod <name>-sync-0 -n <namespace> --grace-period=0 --force
```

The same rule holds: only for a node that is down
([force deletion](https://kubernetes.io/docs/tasks/run-application/force-delete-stateful-set-pod/#force-deletion)). A force delete
does not detach the volume at once, as the taint does. A disk that one node attaches stays attached to the lost node until
Kubernetes detaches it by force on timeout, which waits 6 minutes and which a cluster can turn off with
`disable-force-detach-on-timeout` of the kube-controller-manager
([forced storage detach](https://kubernetes.io/docs/concepts/cluster-administration/node-shutdown/#storage-force-detach-on-timeout)).
The new sync pod waits for it meanwhile, and `kubectl describe pod` says `Multi-Attach error`. Use the taint for such a disk.

**A node that will not come back** can be deleted with `kubectl delete node <node>`: Kubernetes deletes the pods of a node that no
longer exists, and the StatefulSet makes the sync pod again. Deleting the Node is what the
[StatefulSet documentation](https://kubernetes.io/docs/tasks/run-application/force-delete-stateful-set-pod/) recommends for a
node that is confirmed dead, with the same rule. With a disk that one node attaches, give the node the taint first, and delete it
once the sync pod runs on another node.

**On a local volume** none of this moves the sync: the new sync pod can run only on the lost node, where its data is, and stays
`Pending` with `SyncPodUnschedulable`. Bring the node back
([by storage](#by-storage) says what to do when it will not come back).

### What happens next

1. The old pod is deleted, and the StatefulSet makes a new one, which the scheduler places as after a drain
   ([where the new sync pod goes](#where-the-new-sync-pod-goes)). With `appSelector` it goes beside the application's new pod, made
   again after the taint deleted the old one.
2. The new pod is `Running` and `0/1` while its agent waits for the writer lock. The agent on the lost node did not give it up, and
   the new agent cannot tell a holder that is gone from a slow one, so it waits until it has seen no heartbeat for a TTL of 30
   seconds of its own clock, counted from its first look, and takes the lock at its next look, within 10 more seconds
   ([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)). Do not delete the pod while it waits: the
   next one waits again from the start. Never remove the files of the lock on the volume, which can let two agents hold it.
3. The agent opens the checkout, takes up what was not committed or pushed yet, and pulls. The pod is ready after its first pull,
   and `Synced` is `True` again at the operator's next read of the report, which comes about a minute after its reads of the lost
   pod failed, and every 30 seconds once they succeed.

```sh
kubectl get pod <name>-sync-0 -n <namespace> -o wide -w
kubectl logs <name>-sync-0 -n <namespace> | grep 'msg="writer lock"'
```

The second command prints a line with `check=Lock outcome=Passed` and `from epoch <n>` once the new agent holds the lock. The
agent looks at the lock only after the checks of its volume have passed, so first see that `VolumeReady` of the Treebind is
`True`: a new sync pod whose volume checks fail writes no such line either, and `VolumeReady` says why. When the checks have passed
and the new agent still waits a minute after it started, the old agent still renews the lock: its node, or at least its agent, still runs
and reaches the volume, and the node was not down. Find out why it is cut off from the cluster, and leave the lock alone.

Measured on kind: the new agent took the lock 39 seconds after the taint, about 80 seconds after the loss, and the Treebind was
`Synced` about 2 minutes after the loss. Every file written in the application and pushed from Git while the node was away was on
both sides, added once.

### When the node is back

The kubelet of the node that comes back stops the containers of the pod that was deleted. An agent that still ran there finds the
lock lost and stops, as above. Measured on kind, the agent that had been frozen wrote nothing after it woke up. Take the taint away
once the node is `Ready` again: Kubernetes leaves that to whoever put it there, and while it is there no pod without a matching
toleration runs on the node.

```sh
kubectl get node <node>
kubectl taint nodes <node> node.kubernetes.io/out-of-service-
```

A node that was deleted has no taint to take away. Then see whether the replicas of the operator share a node
([operator replicas](operator-replicas.md#after-a-node-was-lost-or-drained)).

## Recovery time per storage type

How long the sync stops depends on what Kubernetes has to do with the volume before the new sync pod can mount it, and on the
writer lock. **Only one setup is measured**: the end-to-end specs on kind, with three nodes on one machine and a `ReadWriteMany`
claim of a directory that every node mounts, which nothing attaches or detaches. The rest is what the Kubernetes documentation and
Treebind's own settings give, and none of it is measured.

### The steps of a lost node

| Step | How long | Source |
| :-- | :-- | :-- |
| The node is `NotReady` | At least 50 seconds after its kubelet last reported (`--node-monitor-grace-period`), and up to about 55, as the controller looks every 5 seconds (`--node-monitor-period`) | Kubernetes documentation |
| The node is `NotReady` | About 42 seconds after the loss | Measured |
| `Ready` of the Treebind says `SyncPodNodeNotReady` | At once | Measured |
| Without the taint, the sync pod is evicted and shows `Terminating` | 5 minutes after the node was marked `NotReady`, and it is not replaced | Kubernetes documentation |
| You confirm that the node is down, and taint it | Your time | |
| The pod is deleted by force, and the StatefulSet makes a new one | At the next look of the pod garbage collector, which looks every 20 seconds, inside the 39 seconds below | Kubernetes, and measured |
| The volumes of the pod are detached | Once the pod is deleted | Kubernetes documentation |
| A disk that one node attaches is attached to the new node | The time that your provider takes | Not in the Kubernetes documentation, and not measured |
| The new agent waits for the writer lock and takes it | 30 to 40 seconds after its first look: a TTL, and one more look | Treebind's settings ([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)) |
| The new agent takes the lock | 39 seconds after the taint, about 80 seconds after the loss | Measured |
| The first pull, and `Synced` | `Synced` about 2 minutes after the loss | Measured |

### By storage

| Storage | A drain | A lost node, from the taint | Source |
| :-- | :-- | :-- | :-- |
| A `ReadWriteMany` claim of a directory that every node mounts, on kind | The lock is taken 2.5 to 8 seconds after the old agent stopped, and `Synced` comes about 60 seconds after the drain began | The lock is taken 39 seconds after the taint, and `Synced` comes about 2 minutes after the loss | Measured |
| `ReadWriteMany` network file systems: NFS, CephFS, Amazon EFS, Azure Files, Filestore | As above, and the mount on the new node. Nothing is detached when the CSI driver needs no attach | The TTL of the lock dominates. Nothing is detached when the CSI driver needs no attach | Kubernetes documentation, for the attach. Not measured |
| `ReadWriteOnce` block storage that one node attaches: Amazon EBS, Azure Disk, Persistent Disk, Ceph RBD | The disk is unmounted on the drained node once its pods are gone, detached, and attached to the new node, in the time that your provider takes; the lock is then handed over at once | The taint detaches the disk at once, the new node attaches it, and the new agent waits the TTL. A force delete without the taint leaves the disk attached until the detach on timeout, 6 minutes, or for good where that is turned off | Kubernetes documentation. The time to detach and attach a disk is not in it, and nothing is measured |
| Local volumes: `local-path`, local PersistentVolumes | The new sync pod is `Pending` until the node is uncordoned | No new sync pod can run until the node is back, because the data is on it | Kubernetes documentation, for local PersistentVolumes. The drain of a `local-path` claim was seen in a release test on kind ([ADR 0040](adr/0040-ready-names-a-sync-pod-that-cannot-be-placed-and-a-node-that-is-not-ready-and-synced-is-unknown-without-a-report.md)), not timed |

Whether a CSI driver needs an attach is its field `attachRequired`
([CSIDriver](https://kubernetes.io/docs/reference/kubernetes-api/config-and-storage-resources/csi-driver-v1/)), which
`kubectl get csidriver` shows in the column `ATTACHREQUIRED`. The volumes that are attached to a node are its VolumeAttachments:

```sh
kubectl get csidriver
kubectl get volumeattachments -o custom-columns=PV:.spec.source.persistentVolumeName,NODE:.spec.nodeName,ATTACHED:.status.attached
```

A local volume is on the disk of one node, and a pod that uses it cannot run while that node is unhealthy
([local volumes](https://kubernetes.io/docs/reference/storage/volume-types/#local)). If the node will not come back, its data is
lost with it: what the agent pushed is on the Git host, and what was not committed or pushed yet is gone. Delete the old Treebind
([deleting a Treebind](deleting-a-treebind.md)) and the Node of the machine that is gone (`kubectl delete node <node>`), so that
the old sync pod goes with it and stops making `Ready` say so. Then make a new claim, point the application at it, and make a new
Treebind for it, since `spec.target.claimName` cannot be changed: its first checkout fills the empty directory from the branch
([the checkout](checkout.md)).

If you drain or lose a node on other storage, the times you saw are welcome in
[Discussions](https://github.com/mohanedmoh/treebind/discussions): the storage and its CSI driver, the Kubernetes version and the
provider, and the times from the loss to `NotReady`, to the taint, to the line `writer lock` of the new sync pod, and to `Synced`.

## What Treebind does not do

- **It never gives a node the out-of-service taint, never deletes a pod by force and never deletes a Node.** Whether a node is
  down is known to its provider and to the person who looks, and not to the operator, which may not read nodes. The taint also
  acts on every pod of the node, and not on the sync pods alone.
- **It does not delete a sync pod whose node is not ready**, not even to follow the application: a delete does not end a pod on a
  node that does not answer
  ([ADR 0047](adr/0047-the-operator-deletes-the-sync-pod-when-the-application-has-moved-to-another-node.md)).
- **It runs one sync pod for each Treebind**, with no standby that takes over by itself, and makes no PodDisruptionBudget for it.
- **The next agent always waits a TTL** after an agent that did not give the lock up, whatever the cause.
- **A recovery that needs no person is not built yet.** It is planned for a later release. Until then a lost node stops the sync
  of its Treebinds until a person acts or the node is back, except where the provider has Kubernetes delete the Node of a machine
  that is gone, as a cloud does: then Kubernetes deletes the sync pod and the StatefulSet makes it again
  ([above](#a-node-that-is-lost)).
