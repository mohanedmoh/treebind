# Storage support matrix

Treebind syncs files through a PVC, so how well it works depends on the storage
behind that PVC: locking, atomic rename, file events and the executable bit all
differ between local disks, NFS and cloud file systems.

**Status: little measured yet.** Four setups have a result: two of kind on one
machine, `local-path` on a cluster of one node and NFS from the server of the
Linux kernel on a cluster of three, and two of Amazon EKS, EBS and EFS, each
from one run. No other is listed as supported. The matrix
below fills in as people [report results](#report-a-result) of
[the conformance suite](conformance.md).

| Storage | Access mode | Result | Treebind version | Date | Tested on | Report |
| :-- | :-- | :-- | :-- | :-- | :-- | :-- |
| local-path (`rancher.io/local-path`) | ReadWriteOnce | Supported | v0.0.1-alpha.7 | 2026-12-03 | Kubernetes 1.37.0, kind, 1 node | [#359](https://github.com/treebind/treebind/issues/359) |
| NFS, Linux kernel server (`nfs.csi.k8s.io`), `nfsvers=4.1`, `mountPermissions: "0777"` | ReadWriteMany | Supported | v0.0.1-alpha.7 | 2026-12-03 | Kubernetes 1.37.0, kind, 3 nodes | [#363](https://github.com/treebind/treebind/issues/363) |
| CephFS / RBD | | Not tested | | | | |
| AWS EBS (`ebs.csi.aws.com`), `gp3`, ext4, `fsGroup: 65532` on the application's pod | ReadWriteOnce | Supported | v0.0.1-alpha.8 | 2026-12-14 | Kubernetes 1.37.1, Amazon EKS with a managed node group, 2 nodes | [#409](https://github.com/treebind/treebind/issues/409) |
| AWS EFS (`efs.csi.aws.com`), access points with `uid` and `gid` `65532` | ReadWriteMany | Supported | v0.0.1-alpha.8 | 2026-12-14 | Kubernetes 1.37.1, Amazon EKS with a managed node group, 2 nodes | [#408](https://github.com/treebind/treebind/issues/408) |
| Azure Files / Disk | | Not tested | | | | |
| GCP Filestore / PD | | Not tested | | | | |

## Status values

- **Supported**: The conformance suite has successfully passed on that storage
  class. This is the only condition under which a storage class may be marked
  Supported.
- **Partial**: Some checks passed, but others failed. The row must explicitly
  identify which checks failed.
- **Failed**: The conformance run failed.
- **Not tested**: No valid conformance result is available.

A storage class is never advertised as Supported without a passing conformance
run. Other evidence, benchmarks or manual checks do not qualify.

## Seen by hand

These notes are from runs by hand. They are not conformance results and change no
row of the matrix.

- **NFS mounted with `vers=4.1` failed to list directories.** With the userspace
  NFS-Ganesha server of `registry.k8s.io/sig-storage/nfs-provisioner:v4.0.8` and
  nodes that run Linux 7.0, listings of a directory of a volume failed time and again
  with `Remote I/O error`, on both nodes. Volumes of the same server that were mounted
  with `vers=4.0` or `vers=3` listed every time. If a directory of an NFS volume fails
  to list now and then, try `vers=4.0` in the `mountOptions` of the StorageClass or of
  the PersistentVolume
  ([#303](https://github.com/treebind/treebind/issues/303)).

## Storage that is refused

The `VolumeReady` condition of a Treebind says whether its volume can hold a checkout safely, and why not
([ADR 0057](adr/0057-the-treebind-refuses-a-volume-that-cannot-hold-a-checkout-safely.md)):

```sh
kubectl get treebind <name> -o jsonpath='{range .status.conditions[?(@.type=="VolumeReady")]}{.status}{"\t"}{.reason}{"\t"}{.message}{"\n"}{end}'
```

Two kinds of storage are refused.

**A claim that the sync pod cannot use.** The operator reads the claim of every Treebind and makes no sync pod for one that
is not there (`ClaimNotFound`), that is of `volumeMode: Block` (`BlockVolume`), that asks only for `ReadOnlyMany`
(`ReadOnlyClaim`), or that asks for `ReadWriteOncePod` (`ReadWriteOncePodClaim`); `Ready` is `False` with `VolumeNotReady`. A
sync pod that was made before the claim was refused, as by an earlier release, is kept and kept up to date, so that an upgrade
does not stop a sync that runs: `VolumeReady` says that it is kept, and an event warns.

A claim of `volumeMode: Block` is a raw device with no file system, which a pod takes through `volumeDevices`. The sync
agent works on the files of a directory, and the sync pod mounts the claim through `volumeMounts`. The kubelet does not start
the containers of a pod that names a volume of volumeMode `Block` in `volumeMounts`: once the claim is bound, it records the
`Warning` event `FailedMount` with `volume data has volumeMode Block, but is specified in volumeMounts`, which is what a sync
pod made for such a claim by an earlier release shows. Use a claim of `volumeMode: Filesystem`, the default
([ADR 0064](adr/0064-status-volume-says-what-storage-a-sync-runs-on-and-a-claim-of-volumemode-block-is-refused.md)).

**A volume that cannot hold a checkout.** Git and the writer lock of the volume count on two things that every local file
system and NFS do: a file that is created exclusively is created once, and a rename over a file replaces it in one step, so
that no one ever sees it halfway. A volume that lacks either can lose commits or let two agents write at once. The sync agent
checks for them before it writes anything of a checkout, and refuses a volume that fails; `VolumeReady` and `Synced` are
`False` with the reason of the check, and `Ready` is `False` with `VolumeNotReady`. This holds for a sync pod of an earlier
release too, once the upgrade has replaced it, because such a volume is not safe to go on with.

| Reason | Found by | What it means |
| :-- | :-- | :-- |
| `ObjectStoreVolume` | The mount check, from `/proc/self/mountinfo` | The volume is an object store mounted through FUSE, which renames a file by a copy and a delete. Nothing is written to it |
| `NoExclusiveCreate` | The probe of the `POSIX` check | A second exclusive create of the same name did not fail, or the volume does not create a file exclusively at all |
| `NoAtomicRename` | The probe of the `POSIX` check | A rename over a file did not replace it, or the volume does not rename a file over another at all |

**The object stores that the mount check knows**, by what their programs give the mount:

| Program | The mount table shows |
| :-- | :-- |
| s3fs | the type `fuse.s3fs` |
| gcsfuse, when it mounts the bucket itself | the type `fuse.gcsfuse` |
| goofys | the type `fuse.goofys` |
| geesefs | the type `fuse.geesefs` |
| blobfuse2, as the Azure Blob CSI driver uses it too | the type `fuse` and the source `blobfuse2` |
| Mountpoint for Amazon S3, and its CSI driver | the type `fuse` and the source `mountpoint-s3` |

**The probe** works in a directory of its own in the state directory `.treebind`, named after the sync pod, which the
application never sees and which is never synced: it creates a file exclusively and then again, and renames a file over
another. It removes the directory when it ends, whatever the outcome, and the next start of the pod removes what a run that
was killed left. It never touches a file of the application.

**What is not detected.** A probe cannot prove that a rename is atomic: an object store that renames by a copy still
replaces the file in the end, and passes the probe. So the mount check is what refuses the object stores above, and an object
store that it does not know by its mount is not refused:

- **The Cloud Storage FUSE CSI driver of GKE** mounts gcsfuse with the type `fuse` and the name of the bucket as the source, so
  nothing in the mount says gcsfuse.
- A FUSE program that is given another subtype or another `fsname` than its own, as with `-o subtype=` or `-o fsname=`.
- Other FUSE programs of an object store, such as rclone, and blobfuse before version 2.
- A network file system that is mounted with options that weaken what it promises, or that loses a rename when its server
  restarts.

The checks run once at each start of the sync pod, before the lock and the checkout, and again while one fails. A volume that
changes under a running agent is not checked again until the pod restarts.

### When the storage is refused

`spec.target.claimName` cannot be changed, so a Treebind is moved to other storage by a new Treebind:

1. Make a claim of storage that can hold a checkout: a `ReadWriteOnce` claim of block storage, of `volumeMode: Filesystem`,
   or a `ReadWriteMany` claim of a network file system. The matrix above lists what has passed [the conformance suite](conformance.md); run it against the class
   that you choose before you trust it with data.
2. Point the application at it, and copy over the files of the application that are not in the repository, if there are any.
   The agent never wrote to a volume that it refused, so there is nothing of Treebind's own to copy.
3. Delete the old Treebind and make one for the new claim. Its first checkout fills an empty directory, and one that holds
   files has to agree with the branch ([the checkout](checkout.md)).

For `ClaimNotFound`, make the claim, or correct the name in a new Treebind: the operator makes the sync pod within about
30 seconds of the claim being there.

## What the agent measures

Besides the checks above, the sync agent measures what its volume does, once at each start, after the checks have passed
([ADR 0078](adr/0078-the-agent-measures-what-its-volume-does-and-reports-it.md)). It never refuses a volume for what it finds.
What it finds changes how it syncs, as [below](#what-the-answers-change).

| Measured | What it says | Answers |
| :-- | :-- | :-- |
| `symlinks` | The volume makes a link and gives it back as a link | `yes`, `no`, `unknown` |
| `executableBit` | A mode with an execute bit sticks on a file, and one without it clears it | `yes`, `no`, `unknown` |
| `case` | Two names that differ only in case are one file on the volume | `folds`, `keeps`, `unknown` |
| `ownEvents` | The volume delivers an inotify event for a write of this agent | `yes`, `no`, `unknown` |
| `otherClientsEvents` | The events cover the writes of other clients of the volume. One pod cannot measure this, so it is told from the type of the mount: `complete` for a local file system, `thisNodeOnly` for a network one, `unknown` for a type that the agent does not know | `complete`, `thisNodeOnly`, `unknown` |

`unknown` means that the measurement could not tell, because of an error that is not the volume saying that it does not do the
thing, or because the volume took too long. To see the answers, read the log of the sync pod:

```sh
kubectl logs <sync pod> | grep "volume probe"
```

```text
level=INFO msg="volume probe" symlinks=yes executableBit=yes case=keeps ownEvents=yes otherClientsEvents=thisNodeOnly
```

A run of the [conformance suite](conformance.md) records the same answers as the measure `volume.probe`, so that a report says
what the volume of a class does.

The same five answers are the `probe` field of the [report of the agent](agent-status.md#what-the-report-holds).

### What the answers change

The answers never trade safety for speed: an answer that is `unknown` is treated like the weaker one
([ADR 0079](adr/0079-the-agent-chooses-from-the-measurements-of-its-volume.md)). When something is changed, the log of the sync
pod has a line `volume settings` that says what.

| The volume | What the agent does |
| :-- | :-- |
| `case` is `folds` or `unknown` | It refuses a commit of the repository that has two names that differ only in case ([names that differ only in case](checkout.md#names-that-differ-only-in-case)) |
| `case` is `folds` | Git takes two such names for one (`core.ignorecase=true`), so that a file that the volume gives back in another case is no new file, and the patterns of `spec.paths` match without regard to case. A new file goes to the directory that the repository has, `Dir/new.txt` for `dir/new.txt`. A file that the volume holds beside one of the repository, though their names differ only in the case of a letter, is not committed, and the `Changes` check counts it: `left out: CaseCollision 1`. That happens with a few letters only, as `µ` and `μ`: give the file another name |
| `executableBit` is `no` or `unknown` | It takes no executable bit from the volume (`core.filemode=false`). A file that your application makes executable is committed without the bit, and a file that is executable in the repository stays so |
| `ownEvents` is `no` | It makes no watcher: the watches come from a limit that every pod of the node shares. The scans find the changes, at the interval that the next row says |
| `otherClientsEvents` is `thisNodeOnly` or `unknown` | The events stay, and a scan is still the only thing that finds the write of another client. The scans keep their 30 seconds, until one is slow: the next waits 20 times the longest of the last five, walk for the watches included, in steps of 30 seconds, 1 minute, 2 and 5 minutes. They are as often as ever once the slow scan is five scans back. A commit that a conflict resolution made is pushed at the scan that it asks for at once, and a push that was refused is tried again when its wait is over, and neither waits for a long wait of the scans |

What the agent chose is in [`status.volume`](agent-status.md#the-claim-in-statusvolume): `scanInterval`, and `fileEvents`, which is
`All` where the events cover every writer, `ThisNodeOnly` where they cover this node, and `None` where there is no watcher, because the volume delivers no events or the node could not give one. The interval is written as the API writes a duration: `30s`, `1m0s`, `2m0s`, `5m0s`.

The settle time is the one of the Treebind on every volume, and so is the use of `symlinks`. A network file system makes no event
for the write of another client, so the agent finds such a change by its scan, which is what [the scan](local-changes.md) is for.

## Report a result

Run [the conformance suite](conformance.md) (`make conformance STORAGE_CLASS=<name>`)
[on your own cluster](conformance.md#on-your-own-cluster) against your storage class and open a
[storage conformance report](https://github.com/treebind/treebind/issues/new?template=conformance_report.yml).
Please remove credentials and private hostnames from the output first. On EKS, AKS or GKE, start from
[the guides for the clouds](cloud-smoke-test.md): they say what to try, what a cloud adds to a report, and how to clean up, and they
claim nothing beyond what the matrix lists.

Community results arrive through that form.

## How a report becomes a row

A maintainer enters a report, in a pull request that changes the matrix and links the report issue. Nothing else changes a
row: no program writes the table, and a run of CI is no report.

A report is accepted when:

- **It ran to the end.** One whose overall result is `The suite did not run to the end` measured no storage. It is still worth
  opening, as the report of a problem.
- **It measured a release.** Its Treebind version is that of a release, and the suite was run from the tag of that release
  ([on your own cluster](conformance.md#on-your-own-cluster)).
- **Its output is whole.** It is what the suite wrote. A word that you replaced to hide a name is fine; a check, a result or a
  reason that was left out or changed is not.
- **It says what the suite cannot know**: the distribution and the cloud, the mount options, and `TIMEOUT_SCALE` if the run set
  it. For a cloud that is also what [the cloud guides](cloud-smoke-test.md#sending-a-report) list.

A maintainer may ask for another run before entering a result, as when a check ran out of time on a cluster that was busy.

| Column | What goes in it |
| :-- | :-- |
| Storage | The storage and the provisioner of the report, and the mount options or settings that the result depends on |
| Access mode | The access mode of the run |
| Result | The status of the report. `Partial` names the required checks that did not pass, and `Failed` the reason of the refusal or the checks that failed |
| Treebind version | The version of the report |
| Date | The day the report issue was opened: the form has no date field of its own |
| Tested on | The Kubernetes version, the distribution or cloud, and the number of nodes |
| Report | A link to the report issue, so that anyone can check the result |

There is a row for each storage and access mode. A row that names several, such as `CephFS / RBD`, is split when one of them has
a result. A newer accepted report of the same storage and access mode replaces the row, whether it is better or worse, and the
earlier report stays in its issue. A row says what one run measured, of one version on one setup: it promises nothing of another
version or setup.

## Access modes and where the sync pod runs

A `ReadWriteOnce` claim is mounted on one node at a time, so the sync pod and the application have to run on the same
node. Tell the operator which pods are the application's, and it gives the sync pod a **required pod affinity** to them,
on `kubernetes.io/hostname`. The scheduler chooses the node: the operator never sets `nodeName`.

```yaml
spec:
  target:
    claimName: grafana-data
  placement:
    appSelector:
      matchLabels:
        app.kubernetes.io/name: grafana
```

`appSelector` is a label selector for pods in the namespace of the Treebind, and needs an entry in `matchLabels` or
`matchExpressions`. One that Kubernetes does not take, such as one with an unknown operator, is accepted when it is
written and then makes `Ready` `False` with `ReconcileFailed`, whatever the claim: no sync pod is made or changed until
it is put right. `appSelector` is newer than 0.0.1-alpha.5. The operator reads the access modes that the claim asks for
(`spec.accessModes`), and not those of the volume that it is bound to:

| The claim lists | The sync pod |
| :-- | :-- |
| `ReadWriteMany`, with or without others | Runs anywhere |
| `ReadWriteOnce`, with or without `ReadOnlyMany` | Runs on the node of a selected pod |
| `ReadWriteOncePod` | None is made: only one pod can use such a claim, and `VolumeReady` is `False` with `ReadWriteOncePodClaim` ([see below](#readwriteoncepod)) |
| `ReadOnlyMany` alone | None is made: the agent has to write to the volume, which such a claim does not promise, and `VolumeReady` is `False` with `ReadOnlyClaim` |
| The claim is not there yet | None is made, and `VolumeReady` is `False` with `ClaimNotFound`, until the operator has read the claim, which it asks again about every 30 seconds |

The last three hold with or without `appSelector`, and a claim of `volumeMode: Block` gets no sync pod whatever its access
modes ([storage that is refused](#storage-that-is-refused)). A read of the claim that fails for another reason does not move a
sync pod that there is: it keeps its affinity, the operator tries again, and the rest of the sync objects is kept up to date
meanwhile. `Ready` says `ReconcileFailed` only when no sync pod was made yet, or when the operator may not read the claim.

Without `appSelector` the operator reads the claim only to refuse one that the sync pod cannot use and to describe it in
`status.volume` ([the claim in `status.volume`](agent-status.md#the-claim-in-statusvolume)), and the scheduler puts the sync
pod anywhere, as before. That is right for a `ReadWriteMany` claim. For a `ReadWriteOnce` claim on a cluster of several nodes the sync pod can
land away from the application, and one of the two cannot mount the claim.

### Choosing the selector

- **Name pods that mount the claim, and only those.** One selected pod is enough for a node, so a label that the whole
  application shares, such as one on a web tier and on a database with a claim of its own, can send the sync pod to the
  wrong node. For one claim of a StatefulSet, select its one pod by `statefulset.kubernetes.io/pod-name`.
- **Several selected pods** on several nodes: the sync pod may go to any of those nodes. Pods that mount one
  `ReadWriteOnce` claim can all run only on one node, so selected pods that run on different nodes do not all mount this
  claim, and the selector is too wide.
- **Sync pods never count.** The operator adds `app.kubernetes.io/managed-by NotIn (treebind-operator)` to the
  selector, so a selector that also matches the labels of a sync pod, its own through `spec.agent.labels` included,
  cannot be satisfied by that pod itself.
- **Set it on every Treebind of the claim.** Each sync pod follows the application and not another sync pod.

### When there is no application pod

The sync pod is `Pending`, `Ready` is `False` with `SyncPodUnschedulable`, and nothing is synced until a selected pod
has a node, as for an application that is scaled to zero when the sync pod is scheduled. A selected pod does not have to
be ready, so an application that waits in an init container for the files of the repository gets them. On a volume that is bound at first use, the application's node also decides where the volume
is made.

The node also has to take the sync pod: it needs room for it, and `spec.agent.tolerations` for a taint that the
application tolerates. A `spec.agent.nodeSelector` that the application's node does not match leaves it `Pending`.

### When the application moves

The scheduler looks at the affinity when it places the sync pod, and not afterwards. A sync pod that stays keeps the
volume on its node, and an application pod on another node cannot mount it: for a volume that is attached to one node at
a time, `kubectl describe pod` shows `Multi-Attach error`. A rollout can do that, and so can an application that is
scaled to zero and comes back elsewhere while the sync pod runs on.

**The operator then deletes the sync pod**, and the StatefulSet makes a new one, which the affinity places beside the
application ([ADR 0047](adr/0047-the-operator-deletes-the-sync-pod-when-the-application-has-moved-to-another-node.md)). It
does so when all of these hold, and looks about every 30 seconds:

- **No selected pod is left on the node of the sync pod**, terminating or not, but for pods that have ended
  (`Succeeded`, or `Failed` as an evicted pod is). Such a pod holds the volume there.
- **A selected pod has been on another node for 30 seconds**, and is not terminating. A pod that has no node yet is not
  followed.
- **The sync pod has run for 2 minutes.** So it is replaced at most once in 2 minutes for this reason.
- **The sync pod is not terminating**, and its node is not known to be not ready (`SyncPodNodeNotReady`): the operator
  never forces a delete ([a node that is lost](node-loss-and-drain.md#a-node-that-is-lost) says what a person does).

The delete is the gentle one, with the grace period of the pod and the pod's UID, so a newer pod is never deleted
instead. The agent is told to stop and finishes the update that it applies, and what was not committed or pushed yet is
on the volume, where the new sync pod takes it up. The event `SyncPodFollowsApplication` on the Treebind names the pod and
the nodes ([events](metrics-and-events.md#the-event-of-a-sync-pod-that-follows-the-application)):

```sh
kubectl events -n <namespace> --for treebind/<name>
```

**Use `strategy: type: Recreate` for a Deployment with a `ReadWriteOnce` claim.** With the default `RollingUpdate` and one
replica, the new pod is made first, and the old one is removed only when the new one is ready. On another node the new
one cannot mount the volume that the old one holds, so it is never ready and the rollout stops, with or without Treebind;
the sync pod stays beside the old pod meanwhile. With `Recreate` the old pod is gone before the new one is made, and the
sync pod follows the new one. A StatefulSet ends its pod before it makes the new one, and needs nothing.

What it does not do:

- A selected pod that is stuck terminating on the node of the sync pod, as on a node that is lost, keeps the sync pod
  there ([a node that is lost](node-loss-and-drain.md#a-node-that-is-lost)).
- A selector that also selects pods that do not mount the claim, on other nodes, can move the sync pod away from the
  application, at most once in 2 minutes. Name only pods that mount the claim.
- While `Ready` is `False` with `ReconcileFailed`, `UnsupportedRepositoryScheme`, `UnsupportedAgentUser`, `GitHubAppHostNotAllowed` or `GitHubAppNetworkNotAllowed`, the operator
  does not look, and the sync pod stays where it is until that is put right. Delete it by hand to move it sooner.
- The waits are measured with the clock of the operator against the times on the pods, so they are as exact as the
  clocks of the cluster agree.

### When a node is drained or lost

A drain stops the sync pod gently, and the StatefulSet makes it again where the claim lets it run: on any node for a
`ReadWriteMany` claim, beside the application for a `ReadWriteOnce` claim with `appSelector`, once a disk that one node
attaches has moved there, and for a local volume only on its own node, once it is uncordoned, so that the sync waits for the
maintenance. A node that is lost keeps its sync pod until the node is back, until its Node is deleted, as a cloud does for a
machine that is gone, or until a person confirms that it is down and gives it the out-of-service taint.
[When the node of a sync pod is drained or lost](node-loss-and-drain.md) says what to check and do in each case, and how
long the sync stops on each kind of storage.

### ReadWriteOncePod

Only one pod of the cluster can use a `ReadWriteOncePod` claim, so the sync pod and the application cannot both use it,
wherever they run, and Treebind cannot sync such a claim while the application uses it. The operator makes no sync pod for
it, and `VolumeReady` is `False` with `ReadWriteOncePodClaim`. Use a `ReadWriteOnce` claim, or run the sync container in
the pod of the application, which is the one pod that uses the claim: `spec.placement.mode: sidecar`, which does not
refuse a claim of `ReadWriteOncePod` ([the agent in your pods](sidecar.md)).

A sync pod that was made before, as by a release that did not refuse such a claim, is kept. For it: with `appSelector`, and
a selector that names the pod that uses the claim, the sync pod is not scheduled before that pod, so it does not take the
claim first and leave the application `Pending`: it stays `Pending` itself. Without `appSelector`, whichever pod is scheduled
first has the claim, and the other is `Pending`. While a sync pod has the claim, the scheduler gives the application's pod no
node, and the operator does not delete the sync pod for a pod without one: the new sync pod could take the claim again, and
could never run beside the application.
