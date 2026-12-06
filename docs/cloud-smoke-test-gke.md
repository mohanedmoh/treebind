# Trying Treebind on Google GKE

**The maintainers have not run Treebind on Google GKE.** They have not tried it with Persistent Disk or Filestore, on GKE Standard or
GKE Autopilot, or with the way that GKE repairs and upgrades nodes, and this page does not say that any of it works. It is a way to
find out, and the matrix says what is known: nothing, for this cloud. The steps that the three clouds share are on
[the common page](cloud-smoke-test.md), which you need to read first. Everything below that says what Google documents was read in the
page that is linked beside it and was not tried, and Google changes its pages.

| What | Access mode | Status ([the matrix](storage-support.md#storage-support-matrix) has a row for the storage only) |
| :-- | :-- | :-- |
| Persistent Disk, through the Compute Engine persistent disk CSI driver: `standard-rwo`, `premium-rwo` | `ReadWriteOnce` | Not tested |
| Filestore, through the Filestore CSI driver, over NFS 3 | `ReadWriteMany` | Not tested |
| Filestore, through the Filestore CSI driver, over NFS 4.1 | `ReadWriteMany` | Not tested |
| GKE Standard, GKE Autopilot | | Not tested |
| Node auto-repair, node auto-upgrade, surge upgrades | | Not tested |
| The pod security constraints of Autopilot, and the requests that Autopilot sets | | Not tested |
| Other Google storage: Hyperdisk, regional disks, multishare Filestore, Cloud Storage | | Not tested, and not on the list below |
| Cloud Storage FUSE CSI driver | | Not tested, and the agent cannot tell it from other storage by its mount ([storage that is refused](storage-support.md#storage-that-is-refused)): do not use it |

## Before you start

- **A Google Cloud project with billing,** in which you may make a GKE cluster and, for Filestore, a file share. The Filestore page
  asks you to enable the Cloud Filestore API and the Google Kubernetes Engine API
  ([Filestore CSI driver](https://cloud.google.com/kubernetes-engine/docs/how-to/persistent-volumes/filestore-csi-driver)). A cluster
  and a Filestore instance bill until they are deleted.
- **A cluster.** Make it as GKE says for [a zonal cluster](https://cloud.google.com/kubernetes-engine/docs/how-to/creating-a-zonal-cluster),
  [a regional cluster](https://cloud.google.com/kubernetes-engine/docs/how-to/creating-a-regional-cluster) or
  [an Autopilot cluster](https://cloud.google.com/kubernetes-engine/docs/how-to/creating-an-autopilot-cluster), and say which in the
  report. Treebind needs Kubernetes 1.35 or later, and
  [the release schedule](https://cloud.google.com/kubernetes-engine/docs/release-schedule) says what GKE offers.
- **GKE Standard for a first run**, if you have the choice. Autopilot enforces its own rules on pods and sets their requests, which
  are named [below](#what-google-documents-that-matters-to-treebind), and a rule that refuses a pod can stop a run for a reason that
  has nothing to do with the storage. Say which you used in the report.
- **Two nodes or more** for Filestore, and, to see zones, nodes in two zones or more.

## Which storage to try

| Class | Provisioner | Access mode | Try it |
| :-- | :-- | :-- | :-- |
| `standard-rwo`, which GKE says uses balanced persistent disk | `pd.csi.storage.gke.io` | `ReadWriteOnce` | First |
| `premium-rwo`, which GKE says uses SSD persistent disk | `pd.csi.storage.gke.io` | `ReadWriteOnce` | If you have time |
| A Filestore class of the tier that you choose, at its default protocol | `filestore.csi.storage.gke.io` | `ReadWriteMany` | Second |
| The same tier with `protocol: NFS_V4_1` in the class, on a tier that supports it | `filestore.csi.storage.gke.io` | `ReadWriteMany` | Third |

GKE installs the classes `standard-rwo` and `premium-rwo` once the persistent disk driver is on, and `zonal-rwx`, `enterprise-rwx`,
`enterprise-multishare-rwx`, `standard-rwx` (the basic HDD tier) and `premium-rwx` (the basic SSD tier) for Filestore; the page for
Filestore also names `regional-rwx`, which it makes the default for a `ReadWriteMany` claim without a class in a GKE version that it
names ([persistent disk driver](https://cloud.google.com/kubernetes-engine/docs/how-to/persistent-volumes/gce-pd-csi-driver),
[Filestore driver](https://cloud.google.com/kubernetes-engine/docs/how-to/persistent-volumes/filestore-csi-driver),
[persistent volumes in GKE](https://cloud.google.com/kubernetes-engine/docs/concepts/persistent-volumes)). `kubectl get storageclass`
shows what your cluster has. Name the class in `STORAGE_CLASS`, and put it and its parameters in the report: the matrix has a row for
each storage, protocol and access mode.

## What Google documents that matters to Treebind

**The disk driver is on in Autopilot, and you turn it on in Standard.** The page says it is always enabled in Autopilot and that in
Standard you must enable it, and that the default class of an Autopilot cluster is `standard-rwo` while it describes the
default class of a Standard cluster as one of the older in-tree plugin, which may be out of date for the version of your cluster
([persistent disk driver](https://cloud.google.com/kubernetes-engine/docs/how-to/persistent-volumes/gce-pd-csi-driver)). So name the
class that you test, and look at `kubectl get csidriver` before the run. `standard-rwo` has `volumeBindingMode: WaitForFirstConsumer`
(same page), and for a Treebind the first consumer is the application
([when there is no application pod](storage-support.md#when-there-is-no-application-pod)).

**A persistent disk is zonal, and `ReadWriteOnce`.** "unless a zone is specified, GKE assigns the disk to a single zone", and a pod
that uses it is scheduled to that zone; a regional disk is replicated between two zones
([persistent volumes in GKE](https://cloud.google.com/kubernetes-engine/docs/concepts/persistent-volumes)). For `ReadWriteMany` the
same page lists block storage only as a raw block device, `volumeMode: Block`, on Hyperdisk Balanced High Availability, says that
standard persistent disks do not support the mode, and recommends Filestore for a shared file system. A raw block device is no file
system.

**Filestore is NFS 3 unless the class says 4.1, and has a minimum size.** "Filestore uses the NFSv3 file system protocol on the
Filestore instance by default"; NFS 4.1 is set with `protocol: NFS_V4_1` in the class, needs GKE 1.33 or later on the tiers that
support it, is not supported on the basic tiers, and cannot be combined with multishare or with `mountOptions` of `nfsvers=3`
([Filestore driver](https://cloud.google.com/kubernetes-engine/docs/how-to/persistent-volumes/filestore-csi-driver), which has a table of
the tiers, protocols and versions). The same page says "The minimum instance size is 1 TiB", and its table gives sizes for each tier. The
suite asks for `1Gi` and has no setting for it ([the size of the claim](cloud-smoke-test.md#the-same-on-every-cloud)). What the driver
does with a claim that small is not in what was read: a run may stop at `volume/claim-binds`, with the message in the report, and a
Filestore instance is billed while it exists. The only NFS setup in the matrix is the kernel server of kind, with `nfsvers=4.1`, which says
nothing of Filestore.

**Who the pods are on Filestore.** The page says that you can apply an `fsGroup` to volumes of the Filestore driver, and that a new
instance "is owned entirely by the root user". An export rule can squash root (`ROOT_SQUASH`, with an `anonUid`) or not
(`NO_ROOT_SQUASH`), set with `nfs-export-options-on-create` in the class, and it warns that an `fsGroup` that overlaps with
`ROOT_SQUASH` returns "Access denied" (same page). The checks of failure list the writer lock as root, so a squashed root stops the run
([what the suite needs](conformance.md#what-it-needs)): do not squash root for a test. How `fsGroup` works on the volume with
Treebind has not been tried: see [what the volume needs](pod-security.md#what-the-volume-needs), and put what you set in the report.

**What Autopilot does to pods.** Autopilot "enforces Pod security constraints": its policy includes the Baseline level of the Pod
Security Standards and many constraints of Restricted, it allows running as root "to enable most workloads", and you cannot add policies
that override it ([Autopilot security](https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-security),
[Pod Security Admission in GKE](https://cloud.google.com/kubernetes-engine/docs/how-to/podsecurityadmission)). It also keeps the
requests of a pod between a minimum and a maximum: "If your requests are outside the limits, Autopilot modifies your workload
requests" ([resource requests in Autopilot](https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests)). Look
at the sync pod with `kubectl get pod <name>-sync-0 -n <namespace> -o yaml` after it starts, to see what it was given. Whether the pods
of Treebind and of the suite are admitted has not been tried. On Standard, the PodSecurity admission controller is on, with the levels
that you put on namespaces by label (Pod Security Admission in GKE, above).

**Repair and upgrades of nodes.** Node auto-repair acts on a node that has been unhealthy for a time that the page gives, and "the node
is drained and re-created"; GKE waits for the drain for a time on the page and then shuts the node down
([node auto-repair](https://cloud.google.com/kubernetes-engine/docs/how-to/node-auto-repair)). Node auto-upgrade is on by default for
node pools, and cannot be turned off on Autopilot
([node auto-upgrades](https://cloud.google.com/kubernetes-engine/docs/how-to/node-auto-upgrades)). A surge upgrade cordons and drains a
node, "respecting PodDisruptionBudget and GracefulTerminationPeriod settings" for a time on the page, and then evicts what is left
([node pool upgrade strategies](https://cloud.google.com/kubernetes-engine/docs/concepts/node-pool-upgrade-strategies)). A drain of that
kind gives a pod its grace period, in which the agent is told to stop and gives the writer lock up
([a planned drain](node-loss-and-drain.md#a-planned-drain)); whether that holds on GKE has not been tried. The disk of a
`ReadWriteOnce` claim has to be detached from the old node and attached to a new one in its zone before the sync pod runs again
([when a node is drained or lost](storage-support.md#when-a-node-is-drained-or-lost)).

## Install and run

1. Make the cluster, and the storage:
   - for Persistent Disk, turn the driver on in Standard if it is not, and use `standard-rwo` or a class of your own;
   - for Filestore, the driver if it is not on, and a class of the tier and the protocol that you choose
     ([Filestore driver](https://cloud.google.com/kubernetes-engine/docs/how-to/persistent-volumes/filestore-csi-driver)).
2. Check the class with `kubectl get csidriver` and `kubectl get storageclass`.
3. Follow steps 3 to 6 of [the common page](cloud-smoke-test.md#the-steps): install a release, check out its tag, run
   `make conformance STORAGE_CLASS=standard-rwo`, and for Filestore `make conformance STORAGE_CLASS=<your class> ACCESS_MODE=ReadWriteMany`.

## Clean up

1. Do steps 1 to 3 of [clean up](cloud-smoke-test.md#clean-up): what the suite left, the claims, and Treebind. **Do this before you
   delete the cluster, and wait until `kubectl get pv` is empty.** GKE says that it retains PersistentVolume resources, with the
   `Delete` or the `Retain` policy, when a cluster is deleted, and that if you delete a namespace and then the cluster at once, the
   volumes of the `Delete` policy may not be deleted, as GKE does not wait for the deletions
   ([manage persistent storage during cluster deletion](https://cloud.google.com/kubernetes-engine/docs/concepts/persistent-volumes#persistent-storage-cluster-deletion)).
   The page on deleting a cluster says the same of persistent disks
   ([deleting a cluster](https://cloud.google.com/kubernetes-engine/docs/how-to/deleting-a-cluster)).
2. **Delete the cluster:**

<!-- not tested: needs a Google Cloud project -->
```sh
gcloud container clusters delete <cluster>
```

   ([deleting a cluster](https://cloud.google.com/kubernetes-engine/docs/how-to/deleting-a-cluster) has it, with the console.) GKE
   deletes the control plane, the nodes and the firewalls and routes that it made, and tries to delete load balancers, which Treebind,
   the quickstart and the suite do not make.
3. **Look in the project** for disks and Filestore instances that the test made. GKE says that after a cluster is deleted you can see
   the volumes that remain in the console, and that its recommendations for idle resources list unused ones (same page as step 1). A
   Filestore instance that stays keeps costing money.

## What to add to the report

On top of [the report fields of the common page](cloud-smoke-test.md#sending-a-report):

- **GKE Standard or Autopilot,** zonal or regional, and the number of zones.
- **For Persistent Disk:** the class, and whether the disk was zonal or regional.
- **For Filestore:** the tier and the `protocol` of the class, the export options if you set any, the mount options that the volume has
  and the NFS version that the mount shows, and the size that the instance got.
- **On Autopilot,** the requests that the sync pod ended up with.
- **If nodes were repaired or upgraded** while the suite ran, the events of the nodes.
