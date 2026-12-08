# 0064. status.volume says what storage a sync runs on, and a claim of volumeMode Block is refused

- Status: accepted
- Date: 2026-12-08
- Issue: #98
- Extends: [ADR 0057](0057-the-treebind-refuses-a-volume-that-cannot-hold-a-checkout-safely.md), which left `status.volume` to
  #98, with that field and one more claim that the operator refuses
- Extended by: [0065](0065-status-volume-names-the-driver-of-the-volume-and-the-optional-role-that-reads-it-only-gets.md),
  which adds `driver` to `status.volume`, read with the optional role
- Extended by: [0066](0066-status-volume-gets-the-type-of-the-file-system-from-the-sync-agents-mount-table.md),
  which adds `fsType` to `status.volume`, from the report of the sync agent

## Context

FR-24 asks for two things: that a volume that cannot hold a checkout safely is refused, with a `VolumeReady` condition that
names the reason, and that what was found of the volume is published in `status.volume`. ADR 0057 did the first. `VolumeReady`
says whether the volume was accepted, and why not; it does not say what the volume is. That is in the claim, in the
PersistentVolume that the claim is bound to and in its StorageClass, and the last two are objects of the cluster that a user of
a namespace usually may not read. NFR-21 makes the right of the operator to read them optional.

The operator already reads the claim of every Treebind at every pass, with the `get` on claims that it has, from the API server
and not from a cache (ADR 0057). Until now it looked only at the access modes.

A claim also has a volume mode: `Filesystem`, the default, gives a pod a directory, and `Block` gives it a raw device, with no
file system, which a pod takes through `volumeDevices`. The sync pod names the claim in `volumeMounts`, as a directory, and the
operator made a sync pod for a claim of either mode. What Kubernetes does with that, from its source at `release-1.37`
(commit `5a96133`); the kubelet of `release-1.35` has the same check:

- The controller of the volumes binds a claim only to a PersistentVolume of the same volume mode: it passes over a volume for
  which
  [`CheckVolumeModeMismatches`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/staging/src/k8s.io/component-helpers/storage/volume/pv_helpers.go#L329-L343)
  is true
  ([`FindMatchingVolume`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/staging/src/k8s.io/component-helpers/storage/volume/pv_helpers.go#L234-L237)).
- The kubelet takes the volume mode of the PersistentVolume that the claim is bound to, and fails a volume whose mode is not
  `Filesystem` and that a container names in `volumeMounts`, with the error
  `volume <name> has volumeMode Block, but is specified in volumeMounts`
  ([`createVolumeSpec`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/kubelet/volumemanager/populator/desired_state_of_world_populator.go#L481-L498)).
  It keeps the error for the pod
  ([`processPodVolumes`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/kubelet/volumemanager/populator/desired_state_of_world_populator.go#L299-L306)),
  the wait for the volumes of the pod ends with it
  ([`verifyVolumesMountedFunc`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/kubelet/volumemanager/volume_manager.go#L580-L587)),
  and the kubelet records the `Warning` event `FailedMount`, `Unable to attach or mount volumes: ...`, and returns before it
  starts the containers of the pod
  ([`kubelet.go`](https://github.com/kubernetes/kubernetes/blob/5a96133c2e5723ce1e56fe14b0beebe597be36e3/pkg/kubelet/kubelet.go#L2229-L2242)).

So a sync pod of a claim of volumeMode `Block` is scheduled and its containers never start. `Ready` said `SyncPodNotReady`, and
only the events of the pod said why. None of this was run on a cluster: the test environment has no kubelet.

## Decision

### `status.volume`

A new optional field of the status, which the operator writes and a user never sets. It comes in three parts, one pull request
each:

| Field | From | Needs | Part |
| :-- | :-- | :-- | :-- |
| `accessModes`, `storageClassName`, `capacity` | the claim: `spec.accessModes`, `spec.storageClassName` and `status.capacity.storage` | the `get` on claims that the operator has | this record |
| `driver` | the PersistentVolume (its CSI driver, or the kind of an in-tree volume), or the provisioner of the StorageClass while the claim is not bound | the optional role to read volumes and classes | to come |
| `fsType` | the mount as the sync agent sees it | a new optional field of the agent's report | to come |

This record covers the fields of the claim and the refusal below. `driver` and `fsType` come with the parts that add them, and
the records of those parts say how. What is decided here for them already:

- **Only the name of the driver is copied from the objects of the cluster.** No volume handle, no attributes, no server, path or
  node affinity of the PersistentVolume, and no parameters of the StorageClass. Whoever may read a Treebind reads its status,
  the built-in `view` role too when the chart aggregates its helper roles (`rbac.helpers.aggregate`), and those fields can name
  the servers and paths of the storage and the Secrets that it uses.
- **Each writer keeps the fields of the other.** The reconcile of the spec writes the fields of the claim, and `driver`; the
  status poller will write `fsType` from the report.

**The fields of the claim.** The reconcile of the spec writes them from the read of the claim that it makes already, in the same
pass and the same write as `Ready` and `VolumeReady`: no new call and no new right. It writes the status only when something
changed, and compares a size by its value, so that `1Gi` and `1024Mi` are one size and a pass that finds the claim as it was
writes nothing.

- `accessModes` lists each mode once, in the order of the claim. Kubernetes checks that each mode of a claim is one that it
  knows, and not that each is there once; it knows four, and takes `ReadWriteOncePod` only alone, so the CRD takes at most four.
- `storageClassName` is absent when the claim names no class, and empty when it names `""`: Kubernetes gives the first the
  default class and binds the second only to a volume without one, so the two are kept apart as the claim keeps them.
- `capacity` is the size of the volume that the claim is bound to, which can be larger than the request and is what the sync
  has. It is absent while the claim is not `Bound`, and shows a resize at the next pass. A claim whose volume is lost keeps the
  size that it had in its status, which is not shown.

**A claim that is not there** has no `status.volume`: the field says what there is, and `VolumeReady` says `ClaimNotFound`.

**A read of the claim that fails keeps what was there.** The failure is of the read and not of the claim: an API server that
throttles or does not answer says nothing of the storage, and `VolumeReady` says `ClaimUnreadable` meanwhile. Clearing the
field would make it come and go with the API server, write the status twice for a failure of a moment, and show a reader
storage that went away when it did not. A reconciler without a reader, as tests make, keeps it too.

**A claim that is refused is described as well.** `status.volume` says what the claim is, and `VolumeReady` whether it is taken.

**The status poller** writes the whole status, as it read it, with the conditions that it owns changed. It keeps
`status.volume`, and a write of the reconcile in between makes its write a conflict, which it tries again, as for the
conditions. A test holds that it keeps the field.

### A claim of volumeMode Block is refused

The operator refuses a claim whose `spec.volumeMode` is `Block` as it refuses the claims of ADR 0057: `VolumeReady` is `False`
with the new reason `BlockVolume`, `Ready` is `False` with `VolumeNotReady`, no sync objects are made, and a pass is asked for
again after about 30 seconds. The message says that the claim asks for volumeMode `Block`, a raw device with no file system,
that the sync agent works on the files of a directory, and to use a claim of volumeMode `Filesystem`. The volume mode comes
before the access modes: whatever they are, no sync pod can use such a claim.

- **Why refuse it.** A sync pod for it never runs, and the only word of the cause was an event of the pod. FR-24 asks for the
  reason in `VolumeReady`, and the refusal says it there before any pod is made. A sync pod that took the claim through
  `volumeDevices` would get a device and not a directory, which the agent cannot sync either.
- **The claim's mode and not the volume's.** The operator reads `spec.volumeMode` of the claim, which cannot change after the
  claim is made, and needs no right to read volumes. A claim is bound only to a volume of its own mode, so the two agree.
- **The sync objects that are there are kept**, by the rule of ADR 0057 (`keepSyncObjectsOfRefusedClaim`), as for the other
  refusals. A sync pod of such a claim never started, so keeping it stops no sync, and one rule holds for every refusal.
- **`BlockVolume` is a reason of the operator's own**, which no step of the agent gives; a test holds the claim's reasons apart
  from the agent's.

## Consequences

- Whoever may read a Treebind sees the access modes, the storage class and the size of its claim in its status, with no right
  to read the claim: `kubectl get treebind <name> -o jsonpath='{.status.volume}'`.
- The pod template does not change, so no sync pod is replaced for this at the upgrade. The golden file of the templates and the
  pinned hashes are as they were.
- At the first pass after the upgrade, every Treebind whose claim is there gets `status.volume`, which is one write of its
  status in a pass that the operator makes anyway.
- A Treebind on a claim of volumeMode `Block` gets `VolumeReady` `False` with `BlockVolume` and a `Warning` event at the upgrade,
  and keeps its sync objects. Its message says that their sync pod cannot start, and not that a sync that runs is kept, because
  none ran. Delete its StatefulSet `<name>-sync` to take away the sync pod.
- Nothing watches the claim, so `status.volume` shows a change of it, such as a bind or a resize, at the next pass: within about
  30 seconds while no sync pod is ready, and otherwise within about 5 minutes, the refresh of the keys, or sooner when something
  else starts a pass.
- The Treebind of a claim that is deleted while the claim cannot be read keeps its last `status.volume` until a read works.
- The unit tests hold the mapping from a claim to the field and to the refusal. The test environment (Kubernetes 1.37.0) holds
  that the CRD keeps the field, that the reconcile writes it from a real claim and drops it once the claim is gone, that a read
  that fails keeps it, that the status poller keeps it, and that a claim of volumeMode `Block` gets `BlockVolume` and no
  StatefulSet. What the kubelet does with a sync pod of such a claim is from its source and was not run.
