# Trying Treebind on Azure AKS

**The maintainers have not run Treebind on Azure AKS.** They have not tried it with Azure Disk or Azure Files, with AKS Standard or
AKS Automatic, or with the way that AKS repairs and upgrades nodes, and this page does not say that any of it works. It is a way to
find out, and the matrix says what is known: nothing, for this cloud. The steps that the three clouds share are on
[the common page](cloud-smoke-test.md), which you need to read first. Everything below that says what Azure documents was read in the
page that is linked beside it and was not tried, and Microsoft changes its pages.

| What | Access mode | Status ([the matrix](storage-support.md#storage-support-matrix) has a row for the storage only) |
| :-- | :-- | :-- |
| Azure Disk, the built-in classes `managed-csi` and `managed-csi-premium` | `ReadWriteOnce` | Not tested |
| Azure Files over NFS 4.1, a class that you make | `ReadWriteMany` | Not tested |
| Azure Files over SMB, the built-in classes `azurefile-csi` and `azurefile-csi-premium` | `ReadWriteMany` | Not tested |
| AKS Standard, AKS Automatic | | Not tested |
| Node auto-repair, node auto-drain, the upgrade of a node pool | | Not tested |
| The pod security level and the Deployment Safeguards of AKS Automatic | | Not tested |
| Other Azure storage: `managed-csi-premium-v2`, Azure NetApp Files, Azure Container Storage | | Not tested, and not on the list below |
| Azure Blob through blobfuse (`azureblob-fuse-premium`) | | Refused by the agent when its mount has the source `blobfuse2`, and not when it is blobfuse before version 2 ([storage that is refused](storage-support.md#storage-that-is-refused)); not tried on AKS: do not use it |
| Azure Blob over NFS 3 (`azureblob-nfs-premium`) | | Not tested, and not on the list below: it is an object store behind NFS |

## Before you start

- **An Azure subscription** in which you may make an AKS cluster, and, for NFS, a virtual network, a storage account and roles on them.
  They bill until they are deleted.
- **A cluster.** Make it as [the AKS quickstart](https://learn.microsoft.com/en-us/azure/aks/learn/quick-kubernetes-deploy-cli) says, or
  in another way that AKS offers. Treebind needs Kubernetes 1.35 or later, and
  [supported Kubernetes versions](https://learn.microsoft.com/en-us/azure/aks/supported-kubernetes-versions) lists what AKS offers.
- **AKS Standard for a first run**, if you have the choice. AKS Automatic turns on more rules by default, which are named
  [below](#what-azure-documents-that-matters-to-treebind), and a rule that refuses a pod can stop a run for a reason that has
  nothing to do with the storage. Say which you used in the report.
- **Two nodes or more** for Azure Files, and, to see zones, nodes in two availability zones or more.

## Which storage to try

| Class | Provisioner | Access mode | Try it |
| :-- | :-- | :-- | :-- |
| `managed-csi`, which is the default class | `disk.csi.azure.com` | `ReadWriteOnce` | First |
| `managed-csi-premium` | `disk.csi.azure.com` | `ReadWriteOnce` | If you have time |
| A class that you make, with `protocol: nfs` and a Premium `skuName` | `file.csi.azure.com` | `ReadWriteMany` | Second |
| `azurefile-csi`, or `azurefile-csi-premium` | `file.csi.azure.com` | `ReadWriteMany` | Third |

[Storage in AKS](https://learn.microsoft.com/en-us/azure/aks/concepts-storage) lists the classes that the CSI drivers add, with the
provisioner of each, says that the default class is the same as `managed-csi`, and says that "AKS reconciles the default storage
classes and will overwrite any changes you make to those storage classes". Do not edit a built-in class: make one with a name of
your own and the parameters that you want, and name it in `STORAGE_CLASS`. The matrix has a row for each storage and access mode, so
put the class and its parameters in the report.

## What Azure documents that matters to Treebind

**Azure Disk is `ReadWriteOnce`, and a disk can belong to one zone.** "Because an Azure Disk is mounted as ReadWriteOnce, it's only
available to a single node" ([storage in AKS](https://learn.microsoft.com/en-us/azure/aks/concepts-storage)). The built-in disk
classes are made of locally redundant storage (LRS), and from Kubernetes 1.29, in a cluster deployed across availability zones, they
use zone-redundant storage (ZRS) instead; `managed-csi-premium-v2` is LRS (same page). For a class of LRS, "attaching a disk to a node in a
different zone isn't supported" ([availability zones](https://learn.microsoft.com/en-us/azure/aks/reliability-availability-zones-configure)).
So the same class name can give a disk that belongs to a zone, or one that does not, by how the cluster was made: put the `skuName`
and the number of zones in the report. The default classes use `volumeBindingMode: WaitForFirstConsumer`
([create a persistent volume with Azure Disk](https://learn.microsoft.com/en-us/azure/aks/create-volume-azure-disk)), and for a
Treebind the first consumer is the application ([when there is no application pod](storage-support.md#when-there-is-no-application-pod)).

**Azure Files has two protocols, and the default is SMB.** An Azure file share mounts as SMB 3.1.1 or as NFS 4.1
([storage in AKS](https://learn.microsoft.com/en-us/azure/aks/concepts-storage)), and the `protocol` parameter of the class is `smb`
unless it says `nfs` ([Azure Files in AKS](https://learn.microsoft.com/en-us/azure/aks/create-volume-azure-files)). NFS shares are "a
fully POSIX-compliant file system" with "most features from the NFSv4.1 protocol specification", without delegations, Kerberos and ACLs
([NFS Azure file shares](https://learn.microsoft.com/en-us/azure/storage/files/files-nfs-protocol)). The only NFS setup in the
matrix is the kernel server of kind, with `nfsvers=4.1`, which says nothing of this one, and an SMB share is not NFS at all.

**NFS on Azure Files needs more than a class.** It needs SSD file shares, which are the Premium SKUs, and a storage account on a
virtual network; the identity of the cluster needs the Contributor role on the network and on the storage account; and the
setting "Secure transfer required" has to be off on the storage account, or the mount fails
([Azure Files in AKS](https://learn.microsoft.com/en-us/azure/aks/create-volume-azure-files)).

**The minimum size of a share.** The same page says that "the minimum file share size is 100 GiB" for a Premium account, and that a
claim of a small size may fail with an error such as "failed to create file share". The suite asks for `1Gi` and has no setting for
it ([the size of the claim](cloud-smoke-test.md#the-same-on-every-cloud)), so a run on Premium shares may stop at `volume/claim-binds`,
with that message in the report. Send it as it is.

**Who the pods are on Azure Files.** For SMB, the owner and the modes of every file come from mount options of the class, `uid`, `gid`,
`file_mode` and `dir_mode`, which default to `0777` for the modes; the page also names `nobrl` for applications that have trouble with
byte-range locks ([Azure Files in AKS](https://learn.microsoft.com/en-us/azure/aks/create-volume-azure-files)). The writer lock of
Treebind does not use byte-range locks, but whether `nobrl` or any other option matters for it has not been tried: put the mount
options that you used in the report. The class also has a parameter `fsGroupChangePolicy`, whose default is `OnRootMismatch`, and the
page says "Pod securityContext.fsGroupChangePolicy is ignored"; for NFS it has `mountPermissions` (default `0777`) and
`rootSquashType` (default `NoRootSquash`) (same page). A share with root squash stops the run at the first check of failure, which
lists the writer lock as root ([what the suite needs](conformance.md#what-it-needs)). What
[Pod Security](pod-security.md#what-the-volume-needs) asks of `fsGroup` and `fsGroupChangePolicy` for the application's pod is therefore
not what decides here.

**Where the share is made.** When no storage account is named, the driver looks for a fitting one and makes one if it finds none, in
"the same resource group name as current AKS cluster" unless the class names another (`resourceGroup` and `storageAccount` in
[Azure Files in AKS](https://learn.microsoft.com/en-us/azure/aks/create-volume-azure-files)). The page does not say whether that is
the group that you made or the node resource group that AKS made, so look in both ([clean up](#clean-up)).

**What AKS Automatic turns on.** AKS Automatic enforces the Baseline level of Pod Security Standards, and Deployment Safeguards in
Enforce mode; AKS Standard defaults to Privileged and makes safeguards optional
([Deployment Safeguards](https://learn.microsoft.com/en-us/azure/aks/deployment-safeguards)). In Enforce mode, safeguards set CPU and
memory requests and limits for containers that have none or have values under their minimums, and add pod anti-affinity and topology
spread constraints to a workload that has neither (same page). Look at the sync pod with `kubectl get pod <name>-sync-0 -n
<namespace> -o yaml` after it starts, to see what it was given. A namespace can be excluded from both, and on Automatic you cannot
move the cluster to Warn (same page). On AKS Standard, Pod Security Admission is on and works through namespace labels
([Pod Security Admission in AKS](https://learn.microsoft.com/en-us/azure/aks/use-psa)).

**Repair and upgrades of nodes.** Node auto-repair is on in both modes. A node that stays unhealthy is rebooted, then reimaged, then
redeployed on Linux, and the sequence can be tried up to three times and take up to an hour. The step that cordons and drains the
node, `cordonAndDrain`, is off unless you turn it on, and a reimage can destroy data that is local to the node
([node auto-repair](https://learn.microsoft.com/en-us/azure/aks/node-auto-repair)). By default, then, the sync pod of an unhealthy node
is not drained, and the next agent waits for the lock to run out
([a node that is lost](node-loss-and-drain.md#a-node-that-is-lost)). The upgrade of a node pool adds surge nodes, cordons and drains
the old nodes, and reimages them; the drain has a timeout, and the page gives its default and how to change it
([rolling upgrades of node pools](https://learn.microsoft.com/en-us/azure/aks/upgrade-aks-node-pools-rolling)). Node auto-drain
cordons and drains a node on some scheduled events of its machine, such as the preemption of a spot node
([node auto-drain](https://learn.microsoft.com/en-us/azure/aks/node-auto-drain)).

## Install and run

1. Make the cluster, and the storage: nothing for Azure Disk, as the classes are built in. For Azure Files over NFS, the network and the
   storage account as [Azure Files in AKS](https://learn.microsoft.com/en-us/azure/aks/create-volume-azure-files) says, and a class
   with `protocol: nfs`.
2. Check the class with `kubectl get csidriver` and `kubectl get storageclass`.
3. Follow steps 3 to 6 of [the common page](cloud-smoke-test.md#the-steps): install a release, check out its tag, run
   `make conformance STORAGE_CLASS=managed-csi`, or your own class, and for a share
   `make conformance STORAGE_CLASS=<your class> ACCESS_MODE=ReadWriteMany`.

## Clean up

1. Do steps 1 to 3 of [clean up](cloud-smoke-test.md#clean-up): what the suite left, the claims, and Treebind. For the
   built-in classes, AKS says that the underlying disk or file share is deleted when the persistent volume is
   ([storage in AKS](https://learn.microsoft.com/en-us/azure/aks/concepts-storage)); a class of yours with `Retain` keeps it, so check
   `kubectl get pv`.
2. **Delete the cluster.** The AKS FAQ says that deleting a cluster deletes its node resource group and all its resources, and that
   you cannot restore the cluster ([AKS FAQ](https://learn.microsoft.com/en-us/azure/aks/faq)). Anything that you made in another
   resource group stays: a class with its own `resourceGroup`, or a storage account or a network of the NFS setup, and so may a
   storage account that the driver made outside the node resource group. If you made a resource group for this test alone, the
   quickstart removes everything in it with:

<!-- not tested: needs an Azure subscription -->
```sh
az group delete --name <resource group> --no-wait --yes
```

   ([the AKS quickstart](https://learn.microsoft.com/en-us/azure/aks/learn/quick-kubernetes-deploy-cli) has it, in "Delete the cluster".)
   Do not run it on a group that holds anything that you want to keep.
3. **Look in the subscription** for what is left: resource groups of the test, storage accounts and disks outside the node resource
   group, and networks.

## What to add to the report

On top of [the report fields of the common page](cloud-smoke-test.md#sending-a-report):

- **AKS Standard or Automatic**, the pod security level and whether Deployment Safeguards were on, and the number of zones.
- **For Azure Disk:** the class and its `skuName`, which says whether the disk was ZRS or LRS.
- **For Azure Files:** `protocol`, `skuName`, the mount options of the class, and the size that the claim got, if the share was made
  larger than `1Gi`.
- **If nodes were repaired, upgraded or drained** while the suite ran, the events of the nodes.
