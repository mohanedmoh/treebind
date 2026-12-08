# 0057. The Treebind refuses a volume that cannot hold a checkout safely, and says why in VolumeReady

- Status: accepted
- Date: 2026-12-01
- Issue: #100, #103
- Extends: [0004](0004-treebind-status-conditions.md), with a condition of its own,
  [0009](0009-volume-preflight-checks-and-their-reasons.md), whose reasons become those of that condition,
  [0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md),
  [0038](0038-the-operator-records-an-event-and-a-metric-where-it-writes-a-condition-of-the-sync.md) and
  [0046](0046-the-sync-pod-runs-beside-the-application-on-a-claim-that-one-node-mounts.md), whose `ReadWriteOncePod`, `ReadOnlyMany`
  and missing claims now get no sync pod
- Extended by: [0064](0064-status-volume-says-what-storage-a-sync-runs-on-and-a-claim-of-volumemode-block-is-refused.md),
  which refuses a claim of volumeMode `Block` with the reason `BlockVolume` too

## Context

FR-24 asks that a volume that cannot hold a checkout safely is refused, with a `VolumeReady` condition that names the reason.
Two risks are behind it. R-4: the sync pod and the application cannot share some claims, a `ReadWriteOncePod` claim at all,
and a claim that asks only for `ReadOnlyMany` does not promise the writes that the agent makes. R-48: an object store that is
mounted through FUSE (s3fs, gcsfuse, blobfuse, Mountpoint for Amazon S3) is offered as a claim like any other, and renames a
file by a copy and a delete. Git writes its index, its refs and its packs through a lock file that it renames over the old
one, and the writer lock of the volume (ADR 0012) is a file created exclusively: on such a volume two agents can both take
the lock, and a reader can see a ref or an index halfway.

ADR 0009 named `VolumeReady` as the condition that the reasons of the checks of the volume were meant for, and left its owner
to later. ADR 0037 then made a failed check of the volume `Synced` `False` with its reason, and no condition of its own.
Until now the operator read the claim only of a Treebind with `appSelector`, to place its sync pod (ADR 0046), and made a sync
pod for every claim.

## Decision

### `VolumeReady`, which the reconcile owns

The reconcile of the spec writes `VolumeReady`, in the same write as `Ready`, from two inputs: the claim, which it reads at
every pass, and `Synced`, which the status poller writes from the agent's report. It is one owner, as ADR 0004 asks, and the
pattern is the one of `Ready`, which the reconcile already makes from `Synced`: a write of the poller asks for a pass of the
reconcile.

| Status | Reasons | When |
| :-- | :-- | :-- |
| `True` | `VolumeChecked` | The claim lets the sync pod write, and `Synced` of the current generation is `True`, or `False` with a reason that this release defines and that is not one of the volume: the agent has gone past its checks of the volume to a later step |
| `False` | `ClaimNotFound`, `ReadOnlyClaim`, `ReadWriteOncePodClaim` | The operator refuses the claim. This comes first, whatever `Synced` says |
| `False` | `MountPathInvalid`, `NotMounted`, `ObjectStoreVolume`, `NotWritable`, `ReadOnlyVolume`, `WriteFailed`, `InsufficientSpace`, `GitDirUnsafe`, `NoExclusiveCreate`, `NoAtomicRename`, `TimedOut` | `Synced` is `False` with it, for the current generation |
| `Unknown` | `ClaimUnreadable` | The claim could not be read |
| `Unknown` | `SyncPending`, `SyncFailed`, `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated` | `Synced` is `Unknown` with the same reason, or `False` with `SyncFailed`, which could be of a check of the volume of an agent of another release; a `Synced` that is not there or of an earlier generation is `AwaitingAgentReport` |

**The reasons of the volume are all the reasons of the checks of the volume,** which package `preflight` gives, and a test holds
the list to that package. That is how reasons are defined today: a reason names a cause and not a step, one reason for one
cause (ADR 0004), and ADR 0009 meant these for `VolumeReady`. So `InsufficientSpace` of a pull and `GitDirUnsafe` of the
checkout make it `False` too, which is right: the volume is full, and the state directory on it is not the agent's, whichever
step found it. `GitDirUnsafe` is in because the `GitDir` check runs before the probe below: a volume whose `GitDir` check
failed was not probed, and `True` would say that it was.

**The messages are fixed sentences** and the name of the claim, which the spec gives: nothing that the agent wrote (ADR 0037).
`SyncPending` cannot tell a start that is still in the checks of the volume from one that has passed them and waits for the
lock, so it stays `Unknown` until a later step has passed or failed. That is the cost of reading `Synced` and not the report.

### The claims that the operator refuses

The operator reads the claim of every Treebind with the `get` that it has (ADR 0032; no list, no watch, and not the optional
role to read volumes), and makes no sync objects for:

- **a claim that is not there**, `ClaimNotFound`: ADR 0046 made the sync pod and let it wait. A claim that comes later as
  `ReadWriteOncePod` would then have a sync pod that the rule below keeps, which is the case that the refusal is for;
- **a claim that asks only for `ReadOnlyMany`**, `ReadOnlyClaim`: the agent writes to the volume;
- **a claim that asks for `ReadWriteOncePod`**, `ReadWriteOncePodClaim`, until a sync pod can run in the application's pod
  (`spec.placement.mode: sidecar`, which the message names as not implemented yet). Kubernetes takes `ReadWriteOncePod` alone.

`Ready` is then `False` with a reason of its own, `VolumeNotReady`, as ADR 0004 asks of a condition that can make it `False`:
`No sync pod is made while VolumeReady is False: <reason>`. The operator asks for a pass again after about 30 seconds, since it
watches no claim. While no sync pod is ready and `VolumeReady` is `False` for any reason, `Ready` says `VolumeNotReady` too, in
place of `SyncPodNotReady` and the reasons that ADR 0040 gives it, because the volume says why better than the pod. A sync pod
that is ready keeps `Ready` as before.

**An upgrade does not stop a sync that runs.** A Treebind whose StatefulSet is there keeps it when its claim is refused, and the
operator goes on updating it: `VolumeReady` is `False` with the reason and a sentence that says so, and its change to `False`
is a `Warning` event. This is the default of the maintainers, one constant in `internal/controller/volume_ready.go`
(`keepSyncObjectsOfRefusedClaim`): without it the operator leaves the objects as they are and makes none once they are gone.
Keeping them is safe for the claims above: none of them can corrupt data, they only keep the sync pod or the application from
running, and the agent refuses a volume that does not take its writes.

### The checks of the agent

**The mount check refuses an object store that it knows by its mount**, with `ObjectStoreVolume`, before anything is written.
`/proc/self/mountinfo` gives a FUSE mount the type `fuse`, or `fuse.<subtype>` when the program gives a subtype, and the source
that the program gives as its `fsname`. libfuse gives the name of the program as the subtype when the program gives neither a
subtype nor an `fsname`, and no default subtype when it gives one
([lib/helper.c](https://github.com/libfuse/libfuse/blob/b3f0fac436931223bf67f4484e8fede2ab2eecef/lib/helper.c#L56-L60),
[and below](https://github.com/libfuse/libfuse/blob/b3f0fac436931223bf67f4484e8fede2ab2eecef/lib/helper.c#L223-L229)). Each
string is taken from the source of the program:

| Program | The mount shows | Source |
| :-- | :-- | :-- |
| s3fs | type `fuse.s3fs` | it calls `fuse_main` with neither ([src/s3fs.cpp](https://github.com/s3fs-fuse/s3fs-fuse/blob/da03c2596bc82eb5360eeaccfb2260dc779c2b00/src/s3fs.cpp#L6470)), and its README mounts it as `fuse.s3fs` and says that it has "no atomic renames of files or directories" ([README.md](https://github.com/s3fs-fuse/s3fs-fuse/blob/0e5256f4fd0f59eedc14506e2e60d3c54469a97e/README.md#L134), [line 165](https://github.com/s3fs-fuse/s3fs-fuse/blob/0e5256f4fd0f59eedc14506e2e60d3c54469a97e/README.md#L165)) |
| gcsfuse | type `fuse.gcsfuse` | `Subtype: "gcsfuse"` ([cmd/mount.go](https://github.com/GoogleCloudPlatform/gcsfuse/blob/0a2cca9ae90097c362fe7d2668406eb8b7bd8b64/cmd/mount.go#L183-L186)), which jacobsa/fuse mounts as `fuse.` and the subtype ([mount_linux.go](https://github.com/jacobsa/fuse/blob/b8f47b05858b6d8b6ba83df84ce26a7e13442663/mount_linux.go#L89-L92)) |
| goofys | type `fuse.goofys` | `Subtype: "goofys"` with jacobsa/fuse ([api/api.go](https://github.com/kahing/goofys/blob/f8792cd9aac35837ab58715e32b611ee865bf735/api/api.go#L31-L32)) |
| geesefs | type `fuse.geesefs` | `Subtype: "geesefs"` ([core/goofys_fuse.go](https://github.com/yandex-cloud/geesefs/blob/be37a984fbe684baf2e0bd98c2cf1b600d57979b/core/goofys_fuse.go#L988-L989)), with a fork of jacobsa/fuse that builds the type the same way |
| blobfuse2 | type `fuse`, source `blobfuse2` | it passes `-ofsname=blobfuse2` to libfuse ([component/libfuse/libfuse_handler.go](https://github.com/Azure/azure-storage-fuse/blob/f56f90aefd36f5cfe080ff0fa7dd97ee217bd218/component/libfuse/libfuse_handler.go#L183-L186)), so libfuse gives no subtype |
| Mountpoint for Amazon S3 | type `fuse`, source `mountpoint-s3` | `FSName("mountpoint-s3")` and no subtype ([mountpoint-s3-fs/src/fuse/config.rs](https://github.com/awslabs/mountpoint-s3/blob/830e8a9d7c7d13d79fa8e143b87bd811d31a1d77/mountpoint-s3-fs/src/fuse/config.rs#L38-L41)); its CSI driver mounts the same name with the type `fuse` ([pkg/mountpoint/mounter/mount_linux.go](https://github.com/awslabs/mountpoint-s3-csi-driver/blob/e36bd45d2eee62fea14db1e446f3e397c1703274/pkg/mountpoint/mounter/mount_linux.go#L68), [mount.go](https://github.com/awslabs/mountpoint-s3-csi-driver/blob/7c7650fe8a5ecda7ee0b89af5018218307fd014f/pkg/mountpoint/mounter/mount.go#L17)) |

A source counts only for a mount of the type `fuse` or `fuse.*`, and only as the whole string. The check keeps whether the
source names one of these and never the source itself, which can name a bucket or a server (ADR 0009).

**A new check, `POSIX`, probes the volume** after the `GitDir` check and before the writer lock, which counts on what it
probes, and before the checkout. In a directory of its own, `.treebind/probe-<name of the sync pod>_<number of the run>`, it creates a file
exclusively and then again, which has to fail with `EEXIST`, and renames a file over another, which has to replace it and
leave no file under the old name. A second create that succeeds, or an error that says that the volume does not do the
operation (`EOPNOTSUPP`, `ENOSYS`, and `EEXIST` for the rename), is `NoExclusiveCreate` or `NoAtomicRename`; any other error is
the reason that the writable check gives for it, such as `InsufficientSpace`.

- **It never touches a file of the application**: the state directory is the agent's and private, the `GitDir` check has just
  found it so, and it is never synced. The probe opens it through an `os.Root` of the claim.
- **It leaves nothing behind.** It removes its directory when it ends, whatever the outcome, and removes what an earlier run of
  the same pod left first. A run on a slow volume can be given up on and go on in the background, so each run has a number in
  the name of its directory, and a late run ends by removing its own and not the one of the run that follows it. A pod of a StatefulSet has one name, and two pods of one name do not run at once, so what it finds
  under its name is its own and was left by a kill. A link where its directory goes is removed, and not what it points at.
- **A probe cannot prove that a rename is atomic.** An object store that renames by a copy still replaces the file in the end,
  and passes. That is why the mount check above is what refuses the object stores that it knows.

The agent refuses such a volume also after an upgrade that replaces a sync pod that synced before, and the sync stops. Unlike
the claims above, going on is not safe: two agents can take the lock, and Git can lose or tear a ref. The files on the volume
are left as they are.

### Events and metrics

As ADR 0038 does for the conditions of the sync, where the condition is written: a `Warning` event when `VolumeReady` turns
`False` or to another reason while `False`, and a `Normal` event when it turns `True`, with the reason of the condition and the
action `VolumeReady`; none when it turns `Unknown`. A volume that the agent refused and that passes later goes through
`SyncPending`, so a `Normal` event only from `False` would almost never be made: it is made after every start, as the one of
`Synced` to `InSync` is. Each is counted in
`treebind_sync_outcome_changes_total`, and the reconcile records `VolumeReady` in `treebind_status_condition` with `Ready` and
`SpecSupported`.

### Not here

`status.volume`, what the probe found and chose (FR-24), is #98. The probe of what the volume does with file events and the
executable bit, and the conformance suite, are not here either.

## Consequences

- Every pass of the reconcile reads the claim of its Treebind, also without `appSelector`: one `get` more per pass, and per
  30 seconds while no sync pod is ready. A claim that cannot be read keeps a Treebind that has no StatefulSet from getting one,
  as it already did with `appSelector`.
- A Treebind that is made before its claim, as some tools apply them, gets its sync pod within about 30 seconds of the claim,
  and not at once.
- An object store that the mount check does not know is not refused, and passes the probe. Known to be missed: the Cloud
  Storage FUSE CSI driver of GKE, which mounts gcsfuse with the type `fuse` and the bucket as the source
  ([pkg/csi_driver/node.go](https://github.com/GoogleCloudPlatform/gcs-fuse-csi-driver/blob/0b0605e10705e133c2ae58183760c0dc88f23bd3/pkg/csi_driver/node.go#L60));
  a program that is given another subtype or `fsname`; rclone; blobfuse before version 2, whose mount was not checked.
- The checks run once at each start of the agent. A volume that changes under a running agent is not checked again.
- `SyncPending` keeps `VolumeReady` `Unknown` through a start until the first pull, also for a volume that passed.
- A probe of an earlier agent, of a pinned image, does not run, and its `VolumeChecked` says less.
- A sync pod that was killed in a probe leaves its directory until it starts again; one of a Treebind that is deleted then
  stays in the state directory, which is never synced.

## Alternatives

- **The status poller owns `VolumeReady`**, from the report, where it can tell a skipped check from a passed one and the
  checks of the volume from later steps. The claim would have to be read by the poller too, at every poll of every Treebind,
  or reach it from the reconcile, which decides the refusal: two reads of the claim or two writers of one condition.
- **`VolumeReady` only for the checks of the agent, and the claim in `Ready` alone.** The issue asks for the claim's reasons in
  `VolumeReady`, and a user would have to look in two places for one question.
- **Refuse the claim also when a sync pod is there.** It would stop at the upgrade a sync that runs, for a claim that corrupts
  nothing.
- **A probe in the root of the claim,** as the writable check does. A probe that a kill leaves there is in the synced
  directory of a Treebind that syncs the whole claim, where the scan would commit it.
- **Read the source of every mount.** Matching more than the names above would match bucket and server names, and the check
  promises to name no storage server.
