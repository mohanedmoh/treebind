# 0047. The operator deletes the sync pod when the application has moved to another node

- Status: accepted
- Date: 2026-11-28
- Issue: #113
- Extends: [0032](0032-the-operator-may-do-what-it-does-and-can-be-limited-to-namespaces.md), [0039](0039-ready-names-an-http-repository-address-and-a-sync-container-killed-for-memory-and-the-operator-may-get-a-pod.md), [0046](0046-the-sync-pod-runs-beside-the-application-on-a-claim-that-one-node-mounts.md)

## Context

With `spec.placement.appSelector` on a claim that one node mounts, the sync pod has a required pod affinity to the
application (ADR 0046). The scheduler looks at it only when it places the pod. When the application moves to another
node, the sync pod stays, keeps the volume on its node, and the new application pod cannot mount it: `Multi-Attach
error` for a volume that is attached to one node at a time. FR-26 asks for the sync pod to be made again then, and R-4 is
the risk. A person had to delete the pod.

What bears on it:

- The StatefulSet makes a pod again once the one of its ordinal is gone, and the affinity places the new one beside a
  pod that the selector selects, on any node that has one.
- The scheduler counts every pod on a node for affinity, a terminating one included, until it is gone. It does not count
  a pod that has ended (`Succeeded`, `Failed`), whose volumes the kubelet has unmounted. A pod that the kubelet evicted
  has ended.
- A Deployment with `RollingUpdate` and one replica makes the new pod first and removes the old one only when the new
  one is ready (`maxUnavailable` rounds down to 0). With a `ReadWriteOnce` claim and the new pod on another node, the old
  pod holds the volume on its node and the new one is never ready, with or without a sync pod: the rollout stops. With
  `Recreate` the old pod is gone before the new one is made. A StatefulSet ends its pod before it makes the new one.
- The scheduler does not place a pod whose `ReadWriteOncePod` claim another pod uses. Such an application pod has no node
  while the sync pod has the claim, and a new sync pod would be placed only after a selected pod has a node.
- The agent stops gently on SIGTERM: a pull that applies an update is given 10 seconds to finish, Git is stopped with
  SIGTERM so that it removes its own locks, a cut-off update is undone by the next agent from its journal, and the writer
  lock is given up after the pull has stopped (ADR 0028, ADR 0023). Every lock and every file is on the volume, and two
  agents never write at once (ADR 0012). So a delete with the grace period of the pod, 30 seconds, loses no commit and no
  file: what was not committed or pushed yet is on the volume, and the next agent takes it up, as after any restart.
- The operator could get a pod and list none. It did not watch pods, and a cache of every pod of the cluster is what
  ADR 0039 kept out.
- Only the leader of the operator reconciles, and the leader can change at any time.

## Decision

**The operator deletes the sync pod when it helps, and only then.** At each pass, for a Treebind whose sync pod moves
with the application (below), it gets the sync pod and, when it may move, lists the pods that the affinity selects: the
selector of `appSelector` with sync pods left out, in the namespace, without the pods that have ended. It deletes the sync
pod when all of these hold:

1. **The sync pod may move.** It has the affinity, has a node, is not terminating and has not ended, and its node is not
   known to be not ready (`SyncPodNodeNotReady`): a delete does not end a pod on a node that does not answer, and forcing
   one is #121 and #90, not this.
2. **It has run for 2 minutes** (`followMinLife`), by its creation. Each replacement is a new pod, so the sync pod of a
   Treebind is deleted at most once in 2 minutes for this reason, whatever the application does.
3. **No selected pod is on its node** that has not ended, terminating or not. Such a pod holds the volume there, and the
   new sync pod could be placed there again. So the sync pod stays during a rolling update, while the old pod runs or
   ends, and goes once it is gone.
4. **A selected pod has been on another node for 30 seconds** (`followSettle`), by the time of its `PodScheduled`
   condition, or of its creation without one, and is not terminating. A pod without a node is not followed: the cause is
   not the sync pod, and for `ReadWriteOncePod` a new sync pod would only take the claim back, or never run beside it.

With pods on several other nodes, the sync pod is deleted all the same, and the scheduler picks one of their nodes.

**Nothing is kept between passes.** Each condition is read from the pods, so an operator that restarts, or another
replica that takes the lead, decides the same. Two that overlap delete one pod at most, by its UID, and the second finds
it terminating. The waits compare the times on the pods, the creation that the API server writes and the `PodScheduled`
condition that the scheduler writes, with the clock of the operator: they are 30 seconds and 2 minutes only as far as
those clocks agree, and a skew makes them longer or shorter by as much. The clocks of a cluster are kept in step for
its certificates and leases already.

**Only the StatefulSet's pod.** The operator gets the pod by the name that the StatefulSet gives it, and leaves one of
that name that the StatefulSet does not control, whatever its labels and its affinity.

**The delete is gentle and of that pod.** It has the UID of the pod that was read as a precondition, so that a newer pod
of the same name, which the StatefulSet may have made since, is never deleted. It has the grace period of the pod, and
the operator never forces a delete or sets a node.

**Which Treebinds.** Only one with `appSelector` whose StatefulSet's template has the required pod affinity, which is a
claim that one node mounts (ADR 0046). For any other, nothing changes: the operator reads no pod for this, and asks for
no pass sooner. The template, the hash that the agent is given and the annotation of the StatefulSet do not change.

**How often it looks.** Nothing watches the pods of the application, so a pass of such a Treebind is asked for again
about every 30 seconds, and sooner when the sync pod or a selected pod becomes old enough before then. Each pass reads
the claim, as every pass of a Treebind with `appSelector` does (ADR 0046), gets the sync pod and, when it may move, lists
the selected pods: about three reads every 30 seconds for each such Treebind, from the API server.

**When it does not look.** The sync pod does not follow the application while the operator cannot do the rest of a
pass, and a person may delete it by hand meanwhile:

- A pass that fails, as when the operator may not read the claim or cannot update the StatefulSet: `Ready` is `False`
  with `ReconcileFailed`, and the pass is tried again with a growing delay, up to about 16 minutes.
- A spec that the operator refuses, an `http://` address (`UnsupportedRepositoryScheme`) or user 0
  (`UnsupportedAgentUser`): it leaves the StatefulSet as it is, and its pod where it is, until the spec is put right.
- A claim that cannot be read for now: that pass looks, and the next one comes with the growing delay of a failed pass.

Following from the StatefulSet that is there in those cases was the other choice. It would act for a spec that is
refused or not applied, and it is a person who puts those right.

**The operator may `list` and `delete` pods**, beside `get`. It lists from the API server and not from a cache, with the
selector of the affinity and a field selector that leaves out ended pods, and watches no pod: a watch would need a cache
of every pod where the role applies, since the selectors are the Treebinds' and change, and the pods of a cluster are
many. The role cannot name the pods, so it may list and delete any pod where it applies; the code deletes only the sync
pod of a Treebind, by its name and UID.

**People are told.** An event of the type `Normal` and the reason `SyncPodFollowsApplication`, with the action
`DeleteSyncPod`, on the Treebind, names the pod, its node and as many nodes of the application as fit in the 1024 bytes
that `events.k8s.io` takes in a note, with how many more there are, and the log of the operator names them all. `Ready` follows the StatefulSet as always: `SyncPodNotReady` while the new pod starts. A read or a delete
that fails is logged and changes no condition, because the sync runs on, and the next pass tries again.

## Consequences

- An application that moves no longer waits for a person: its pod waits about 30 seconds after it was placed, and up to
  about 2 minutes after the sync pod started, then the detach and the attach of the volume, and the start of the new sync
  pod. The sync stops meanwhile, and a pull or a push resumes where it was.
- **A Deployment with a `ReadWriteOnce` claim should use `strategy: type: Recreate`.** With `RollingUpdate` the old pod
  keeps the volume on its node until a new one on another node is ready, which it cannot be; the sync pod stays beside
  the old pod, and the rollout stops, as it would without Treebind.
- A selected pod that is stuck terminating on the node of the sync pod, as on a lost node, keeps the sync pod there.
- A selector that also selects pods that do not mount the claim, on other nodes, can move the sync pod away from the
  application, at most once in 2 minutes. ADR 0046 already asks for a selector that names only pods that mount the claim.
- The operator can now see every pod where its role applies, list them and delete them, where it could get them by name.
  `docs/rbac.md` says so.
- Whether the volume moves as meant, how long a detach and an attach take, and how the scheduler places the new pod,
  need a cluster of several nodes with a volume that one node mounts. The tests of the operator have no scheduler and no
  kubelet, and set the nodes and the status of the pods themselves.
