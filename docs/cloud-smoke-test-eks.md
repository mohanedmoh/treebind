# Trying Treebind on Amazon EKS

**The maintainers have run Treebind on Amazon EKS once,** on 2026-12-14: the conformance suite of v0.0.1-alpha.8 with Amazon EBS and
with Amazon EFS, on a managed node group of two nodes. They have not tried EKS Auto Mode, self-managed nodes, or any of the ways that
EKS repairs and upgrades nodes. [The matrix](storage-support.md#storage-support-matrix) says what is known, and this page is a way to
find out more. The steps that the three clouds share are on
[the common page](cloud-smoke-test.md), which you need to read first. Everything below that says what AWS documents was read in the
page that is linked beside it and was not tried, and AWS changes its pages.

| What | Access mode | Status ([the matrix](storage-support.md#storage-support-matrix) has a row for the storage only) |
| :-- | :-- | :-- |
| Amazon EBS, through the EBS CSI driver of an EKS cluster with managed node groups | `ReadWriteOnce` | `Supported` on v0.0.1-alpha.8, with `fsGroup: 65532` on the application's pod ([report](https://github.com/mohanedmoh/treebind/issues/409)) |
| Amazon EBS, through the block storage of EKS Auto Mode | `ReadWriteOnce` | Not tested |
| Amazon EFS, through the EFS CSI driver | `ReadWriteMany` | `Supported` on v0.0.1-alpha.8 ([report](https://github.com/mohanedmoh/treebind/issues/408)) |
| EKS Auto Mode, self-managed nodes | | Not tested: the two runs above were on a managed node group |
| Automatic node repair, the update of a managed node group, the replacement of Auto Mode nodes | | Not tested |
| Pod security rules of EKS, and the SELinux of the nodes of Auto Mode | | Not tested |
| Other AWS storage: FSx file systems, S3 file systems, Amazon File Cache, the instance store | | Not tested, and not on the list below |
| Mountpoint for Amazon S3 | | Refused by the agent when its mount has the source `mountpoint-s3` ([storage that is refused](storage-support.md#storage-that-is-refused)); not tried on EKS: do not use it |

## Before you start

- **An AWS account** in which you may make an EKS cluster, the IAM roles that the storage drivers need, EBS volumes and, for EFS, a
  file system, a security group and mount targets. They bill until they are deleted.
- **A cluster of nodes of EC2.** Make it as [Create an Amazon EKS cluster](https://docs.aws.amazon.com/eks/latest/userguide/create-cluster.html)
  says, with managed node groups or with Auto Mode, and say which in the report. Treebind needs Kubernetes 1.35 or later, and
  [Amazon EKS Kubernetes versions](https://docs.aws.amazon.com/eks/latest/userguide/kubernetes-versions.html) lists what EKS offers.
  The EBS page says that EBS volumes cannot be mounted to Fargate pods
  ([EBS CSI driver](https://docs.aws.amazon.com/eks/latest/userguide/ebs-csi.html)), and the EFS page that dynamic provisioning does not
  work with Fargate nodes ([EFS CSI driver](https://docs.aws.amazon.com/eks/latest/userguide/efs-csi.html)), so use nodes of EC2.
- **Two nodes or more** for EFS, and, to see zones, nodes in two Availability Zones or more.

## Which storage to try

| Class | Provisioner | Access mode | Try it |
| :-- | :-- | :-- | :-- |
| A class of EBS volumes that you make, with `volumeBindingMode: WaitForFirstConsumer` | `ebs.csi.aws.com` (the add-on), or `ebs.csi.eks.amazonaws.com` (Auto Mode) | `ReadWriteOnce` | First |
| A class of EFS access points that you make, on a file system that you make | `efs.csi.aws.com` | `ReadWriteMany` | Second |

On Auto Mode, "EKS Auto Mode does not create a `StorageClass` for you"
([create a storage class](https://docs.aws.amazon.com/eks/latest/userguide/create-storage-class.html)); for the add-ons, do not count
on a class that is there. `kubectl get storageclass` shows what your cluster has, with the provisioner of each, and a class that you
make for the test, with a name of its own, is the one to name in `STORAGE_CLASS`. The pages of AWS for making one are linked below.
The matrix has a row for each storage and access mode, so name the class and its parameters in the report.

## What AWS documents that matters to Treebind

**The EBS driver is an add-on, and Auto Mode has its own.** AWS recommends the EKS add-on, which needs an IAM role for the driver, and
says that on a cluster of Auto Mode you do not install the EBS CSI controller and that a class of Auto Mode has to use the provisioner
`ebs.csi.eks.amazonaws.com`, which is not `ebs.csi.aws.com`, the one of the add-on
([EBS CSI driver](https://docs.aws.amazon.com/eks/latest/userguide/ebs-csi.html)). A claim of a class whose driver is missing never
binds. Look at `kubectl get csidriver` before the run.

**A new EBS volume belongs to root.** The sync agent cannot write to it, and refuses it with `NotWritable`, until Kubernetes
gives it the agent's group: set `fsGroup: 65532` and `fsGroupChangePolicy: OnRootMismatch` on the application's pod, and the
same `fsGroup` as `spec.agent.fsGroup` of the Treebind ([what the volume needs](pod-security.md#what-the-volume-needs)). The
suite of v0.0.1-alpha.8 does not set it on its own pod, so a run of that release fails on EBS unless something adds it, as an
admission rule did in [the run of the maintainers](https://github.com/mohanedmoh/treebind/issues/409). The suite sets it from
the release after that one.

**An EBS volume is in one Availability Zone.** A volume and the instance that it is attached to have to be in the same zone
([Amazon EBS volumes](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-volumes.html)), and the volume is `ReadWriteOnce`: AWS's
example of a claim of Auto Mode says "Volume can be mounted by one node at a time"
([sample stateful workload](https://docs.aws.amazon.com/eks/latest/userguide/sample-storage-workload.html)). So the sync pod and the
application share a node, and with it a zone. The sample class of Auto Mode delays the volume until a pod needs it
([create a storage class](https://docs.aws.amazon.com/eks/latest/userguide/create-storage-class.html)), and for a Treebind that
pod is the application's ([when there is no application pod](storage-support.md#when-there-is-no-application-pod)). The update of
a managed node group launches the new nodes in the Availability Zone of the ones that they replace
([node update behavior](https://docs.aws.amazon.com/eks/latest/userguide/managed-node-update-behavior.html)); the page for the repair
of Auto Mode says that the replacement of a node can land in any zone of its node pool
([automatic node repair](https://docs.aws.amazon.com/eks/latest/userguide/node-repair.html)).

**EFS is a file system that you make, and the class makes access points on it.** The class of dynamic provisioning names a
`fileSystemId`, the file system under which the driver makes an access point for each claim
([the parameters](https://github.com/kubernetes-sigs/aws-efs-csi-driver/blob/master/docs/parameters.md)), so the file system has to
exist. The page of AWS sends you to the driver's project for making it. The file system needs a security group that lets NFS in and a
mount target in the subnets of the nodes ([make a file system for EKS](https://github.com/kubernetes-sigs/aws-efs-csi-driver/blob/master/docs/efs-create-filesystem.md)).

**The NFS of EFS, and its locks.** EFS supports NFS 4.1 and 4.0, and not 2 or 3. Its locks are advisory, and it does not support the
mount option `nconnect` ([EFS quotas and limits](https://docs.aws.amazon.com/efs/latest/ug/limits.html)). It gives close-to-open
consistency, and its page warns that an application that wants atomic operations has to know the semantics of NFS
([features of EFS](https://docs.aws.amazon.com/efs/latest/ug/features.html)). What decides for Treebind is the exclusive create and the
rename that the suite races from two nodes ([what a class has to do](cloud-smoke-test.md#what-a-class-has-to-do)). The run of the
maintainers passed those checks on EFS, mounted as NFS 4.1: it says what one run measured, on one setup.

**Who the pods are on EFS.** With dynamic provisioning, user identity enforcement "is always applied", and then "Amazon EFS replaces
the NFS client's user and group IDs with the identity configured on the access point for all file system operations": the identity is
the `uid` and `gid` of the class, or a group from a range that the driver uses, and `directoryPerms` is a required parameter of the
class ([the parameters](https://github.com/kubernetes-sigs/aws-efs-csi-driver/blob/master/docs/parameters.md)). So the owner of the root of
the volume and what the agent and the application can write are set in the class, which
[what the volume needs](pod-security.md#what-the-volume-needs) asks for, and not by `fsGroup`. The run of the maintainers used `uid` and `gid`
`65532` and `directoryPerms: "0770"`, and no other values have been tried: put the ones that you used in the report. Deleting an access point does not delete its root directory or what is in it, unless
the driver is told to (`delete-access-point-root-dir`, on the same page), so the data of a test stays on the file system until you
delete the file system.

**Auto Mode turns on SELinux.** The page for Auto Mode says that its AMIs "enable SELinux mandatory access controls" and provide
read-only root file systems ([EKS Auto Mode](https://docs.aws.amazon.com/eks/latest/userguide/automode.html)). Whether the pods of
Treebind and of the suite can write to a volume under it has not been tried. A pod that cannot write shows as `NotWritable` or
`WriteFailed` in `Synced` ([what the agent checks of the volume](pod-security.md#what-the-agent-checks-of-the-volume)). Whether your
cluster enforces a pod security level is for you to look at: `kubectl get namespace --show-labels` shows the labels of Pod Security
Admission ([Kubernetes: Pod Security Admission](https://kubernetes.io/docs/concepts/security/pod-security-admission/)), and a policy
engine that you installed has its own rules.

**Repair and updates of nodes.** Automatic node repair is on in Auto Mode and can be turned on for a managed node group. For Auto Mode,
AWS says that repair "deletes the Pods on the unhealthy node with a minimal grace period rather than performing a standard drain, and
it bypasses Pod disruption budgets" ([automatic node repair](https://docs.aws.amazon.com/eks/latest/userguide/node-repair.html)). A
sync pod ended that way may not have time to give the writer lock up, and the next agent then waits for it to run out
([a node that is lost](node-loss-and-drain.md#a-node-that-is-lost)). The update of a managed node group cordons a node and drains it
through the eviction API, and fails when the pods do not leave within the time on the page unless you force it
([node update behavior](https://docs.aws.amazon.com/eks/latest/userguide/managed-node-update-behavior.html)). Auto Mode also replaces
its nodes after a maximum lifetime, which its page gives ([EKS Auto Mode](https://docs.aws.amazon.com/eks/latest/userguide/automode.html)).

## Install and run

1. Make the cluster, and the storage:
   - for EBS, the driver ([EBS CSI driver](https://docs.aws.amazon.com/eks/latest/userguide/ebs-csi.html)), or Auto Mode, and a class
     ([create a storage class](https://docs.aws.amazon.com/eks/latest/userguide/create-storage-class.html) for Auto Mode);
   - for EFS, the driver ([EFS CSI driver](https://docs.aws.amazon.com/eks/latest/userguide/efs-csi.html)), a file system, and a class
     with `provisioningMode: efs-ap`, your `fileSystemId`, and `directoryPerms`, `uid` and `gid` as you choose
     ([parameters](https://github.com/kubernetes-sigs/aws-efs-csi-driver/blob/master/docs/parameters.md)).
2. Check the class with `kubectl get csidriver` and `kubectl get storageclass`.
3. Follow steps 3 to 6 of [the common page](cloud-smoke-test.md#the-steps): install a release, check out its tag, run
   `make conformance STORAGE_CLASS=<your EBS class>`, and for EFS `make conformance STORAGE_CLASS=<your EFS class> ACCESS_MODE=ReadWriteMany`.

## Clean up

1. Do steps 1 to 3 of [clean up](cloud-smoke-test.md#clean-up): what the suite left, the claims, and Treebind. Check that
   `kubectl get pv` shows nothing of the test. The EKS page on deleting a cluster says nothing of volumes, so do not leave it to the
   cluster.
2. **Delete the EFS file system that you made**, with its mount targets, and the security group, once nothing mounts it
   ([deleting EFS file systems](https://docs.aws.amazon.com/efs/latest/ug/delete-efs-fs.html): "You should always unmount a file system
   before you delete it"). A file system that stays bills for what is in it, and the access points of the driver leave their data on it.
3. **Delete the cluster.** AWS asks you to delete the Services that have an external address, and the Ingress resources, first, which
   Treebind, the quickstart and the suite do not make. If you made the cluster with `eksctl`:

<!-- not tested: needs an AWS account -->
```sh
eksctl delete cluster --name <cluster>
```

   Otherwise [delete a cluster](https://docs.aws.amazon.com/eks/latest/userguide/delete-cluster.html) has the steps for the console and
   for the AWS CLI, with the node groups and the optional stack of the VPC, which also bill if they stay.
4. **Look in the account**, in the region that you used, for EBS volumes, EFS file systems, load balancers and IAM roles that the test
   made.

## What to add to the report

On top of [the report fields of the common page](cloud-smoke-test.md#sending-a-report):

- **Managed node groups, Auto Mode or self-managed nodes**, and the Availability Zones, as a count.
- **For EBS:** the driver, as the add-on with its version or Auto Mode, and the class's `type` and `fsType`, and `encrypted` if it set one.
- **For EFS:** `provisioningMode`, `directoryPerms`, `uid` and `gid` of the class, the mount options that the volume has, and the NFS
  version that the mount shows.
- **If nodes were repaired or updated** while the suite ran, the events of the nodes.
