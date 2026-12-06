# Trying Treebind on EKS, AKS or GKE

**The maintainers have not run Treebind on a managed cloud cluster.** They have not run it on Amazon EKS, Azure AKS or Google GKE, and
not on any storage that these clouds offer. These pages do not say that Treebind works there, that it is supported there, or what a
run there gives. They are a way to find out, and to send what you find to the project. Until a report is accepted, the rows of these
clouds in [the storage support matrix](storage-support.md#storage-support-matrix) say `Not tested`, and that is all the project claims.

The pages for the three clouds are [EKS](cloud-smoke-test-eks.md), [AKS](cloud-smoke-test-aks.md) and
[GKE](cloud-smoke-test-gke.md). This page has what they share. Each of them starts with a list of what has not been tried.

## What these pages are

- **A smoke test here is one run of [the conformance suite](conformance.md)** against one storage class and one access mode of a
  cluster of a cloud, and a report of it. The suite makes a claim of your class, a Treebind and a Git remote of its own, checks what a
  person who uses Treebind would see, and deletes what it made. It is a measurement and it decides nothing: a row of the matrix
  changes only when a maintainer enters an accepted report ([how a report becomes a row](storage-support.md#how-a-report-becomes-a-row)).
- **Treebind has no code for a cloud.** The operator and the sync agent use pods, StatefulSets, claims and volumes, which every cluster
  has, and the repository has no cloud SDK and no setting for a cloud: the only cloud products that its code names are object stores
  mounted through FUSE, which the agent refuses. What differs between clouds is their storage and the way
  their nodes are managed. The pages say what each cloud documents about both, and put the link to the page that says it beside the
  claim.
- **What a page says about a cloud was read, and not tried.** It comes from the documentation of the provider and of Kubernetes, was
  read when the page was written, and can be out of date: providers change their pages, defaults and limits. Read the linked page
  again before you rely on it, and where a page names a number that matters, such as a minimum size, a version or a time, it is not
  copied here: the page that has it is linked.

## Before you start

- **An account that you pay for.** The cluster, its nodes, the volumes and the file services of a cloud cost money for as long as
  they exist, and these pages give no prices. Read the price list of the cloud before you make anything, and clean up when you are
  done ([below](#clean-up)).
- **The tools of [the conformance suite](conformance.md#what-it-needs)**: `kubectl`, [Helm](https://helm.sh), `ssh-keygen`, Git, Go and
  `make`. The command line tool of the cloud is not needed by Treebind, and each page says which command it uses to make or remove
  something, and where it found it.
- **A cluster of Kubernetes 1.35 or later**, as the chart asks ([the quickstart](quickstart.md#before-you-start)), of Linux nodes, in
  which your user may make and delete namespaces and read nodes, storage classes, volumes and the CRD: cluster-admin on a cluster of
  your own. Each cloud page links the page of its provider that lists the versions that it offers.
- **At least two nodes for `ReadWriteMany`.** The checks of several clients put a pod on each of two nodes, and a run with fewer is
  `Partial` and cannot be `Supported` ([several clients](conformance.md#several-clients-on-readwritemany)). To see how a block volume
  and its zone behave, put the nodes in two zones or more: the report asks how many.
- **Nodes that can pull images from `ghcr.io` and Docker Hub, and reach Alpine's package servers.** The operator and the agent
  images come from `ghcr.io/mohanedmoh`. The suite's pods use `alpine:3.22` and `busybox:1.37.0` from Docker Hub, and the pod of the
  ssh remote installs OpenSSH and Git from the Alpine repositories when it starts ([what the suite
  needs](conformance.md#what-it-needs)). A cluster of private nodes without a way out cannot run it.
- **Namespaces that take the pods of the suite.** The sync pods and the operator are written for the `restricted` Pod Security level
  ([Pod Security](pod-security.md)). The ssh remote runs `sshd` as root, and a pod that lists the writer lock runs as root with the
  claim read-only; neither is privileged. A cluster with a policy that refuses such pods has to let the namespaces of the run have
  them. Each run makes two, `treebind-conformance-<id>` and `treebind-conformance-<id>-remote`, with a new `<id>` each time and the
  label `treebind.example.org/conformance-run` ([what it makes](conformance.md#what-it-makes-and-what-it-removes)), so an exception
  has to match them by that prefix or that label, and be in place before the run. Each cloud page says what its cloud documents
  about policy.

## The steps

1. **Make the cluster**, as the page of your cloud says.
2. **Make the storage class** and whatever it needs, such as a file system of the cloud, as the page of your cloud says. Run
   `kubectl get csidriver` and `kubectl get storageclass`: a claim of a class whose driver is not in the cluster never binds, and the
   suite stops at `volume/claim-binds`.
3. **Install a release and check out its tag**: steps 1 to 4 of [on your own cluster](conformance.md#on-your-own-cluster). A report
   that can go into the matrix is of a release, measured by the suite of that release.
4. **Run the suite once for each class and access mode that you want a result for**, as [running it](conformance.md#running-it) says:
   `make conformance STORAGE_CLASS=<class>` for `ReadWriteOnce`, and the same with `ACCESS_MODE=ReadWriteMany` for a shared file
   system. Give each run a `REPORT_DIR` of its own. A volume or a file service of a cloud can take longer to make than a local one: if a
   wait runs out, `TIMEOUT_SCALE` multiplies every wait, and `CONFORMANCE_MINUTES` has to go up with it
   ([running it](conformance.md#running-it)). Say in the report that you set it.
5. **Send a report for each run** ([below](#sending-a-report)), also for a run that did not run to the end.
6. **Clean up** ([below](#clean-up)).

The conformance suite is the test to send. [The quickstart](quickstart.md) can be run on a cloud cluster too, but it was written for
a kind cluster of one node and is tested there only. On a cloud cluster its claim names no class, so it takes the default class of the
cluster (`kubectl get storageclass` marks it), and its pod `app` has no label. With more than one node the sync pod and `app` have to
share a node for a `ReadWriteOnce` claim: label `app` and name the label in `spec.placement.appSelector`
([where the sync pod runs](storage-support.md#access-modes-and-where-the-sync-pod-runs)), which the quickstart does not do.

## What a class has to do

[Storage support](storage-support.md) and [the conformance suite](conformance.md#the-checks) say what Treebind asks of a volume. A class
that you try has to give:

- **A claim that binds**, once a pod uses it where the class waits for the first consumer, and that a pod can mount.
- **An exclusive create that happens once, and a rename over a file that replaces it in one step.** Git and the writer lock count on
  them ([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)). The writer lock is a chain of files
  created exclusively, and not a lock that the file system holds, so what a file service documents about its locks is not what
  decides: the checks of the suite are. The sync agent probes for both at each start and refuses a volume that fails
  ([storage that is refused](storage-support.md#storage-that-is-refused)). It also refuses object stores mounted through FUSE, which
  it knows by their mount, and does not know the Cloud Storage FUSE CSI driver of GKE: do not try those.
- **On `ReadWriteMany`, the same from two nodes at once**, which the checks of several clients race, and the rename seen whole from
  another node. How long a new file takes to show in a listing on another node, and whether file events cross nodes, are measured and
  decide nothing.
- **Root that can read what the agent wrote.** The checks of failure list the writer lock as root, and a server that squashes root
  stops the run at the first of them ([what the suite needs](conformance.md#what-it-needs)).
- **A mount point that the agent can write, and files that the application and the agent can change.** The agent runs as user and
  group 65532, and the application needs `fsGroup` or the owner set on the storage side
  ([what the volume needs](pod-security.md#what-the-volume-needs)).

A block volume is `ReadWriteOnce`: one node mounts it at a time. A shared file system is `ReadWriteMany`. Every cloud has both, and
each page lists what that cloud commonly offers and which of them to try first. A class that offers `ReadWriteMany` over a raw block
device is no file system, and has nothing for Treebind to sync into.

## The same on every cloud

- **A block volume belongs to one zone, and to one node at a time.** The sync pod and the application have to run on the same node for
  a `ReadWriteOnce` claim, so set `spec.placement.appSelector`. Where a class binds at the first use, which each cloud's block class
  does as far as its page says, the application's node decides where the volume is made
  ([when there is no application pod](storage-support.md#when-there-is-no-application-pod)). A node pool that lives in one zone, or no
  node with room in the zone of the volume, leaves a pod `Pending`
  ([where the new sync pod goes](node-loss-and-drain.md#where-the-new-sync-pod-goes)).
- **`fsGroup` and the walk.** [Pod Security](pod-security.md#what-the-volume-needs) asks for `fsGroup: 65532`, or the
  `spec.agent.fsGroup` that you give the sync pod, and `fsGroupChangePolicy: OnRootMismatch` on the application's pod, and says that a network file system such as NFS often ignores
  `fsGroup`, so that the owner, the group and the mode are set on the storage side. Each cloud's file service has its own way of
  doing that, which its page names. The suite records the mode and the owner of a file that the agent wrote as the application
  sees it (`sync.file-mode-and-owner`); the report has it.
- **Nodes are replaced by the cloud, and not every way drains them.** A drain stops the agent gently and the next one takes the lock
  at once. A node that is deleted or restarted without a drain gives the agent no time, and the next agent waits for the lock to run
  out ([a node that is lost](node-loss-and-drain.md#a-node-that-is-lost)). Each cloud page says what its upgrade and its repair do.
  These pages do not ask you to test a drain or a lost node; if you do, the times are welcome in
  [Discussions](https://github.com/mohanedmoh/treebind/discussions), as [that page](node-loss-and-drain.md#by-storage) says.
- **The size of the claim.** The suite asks for a claim of `1Gi` and has no setting for the size. A class whose smallest volume is
  larger may not bind it. Then `volume/claim-binds` fails with the last event of the claim, no required check passes, and by the rules
  of [the status](conformance.md#reading-the-report) the report says `Failed`, though the cause is the size and not the sync. Say so
  under "Anything else". The file services of the clouds name a minimum, and the page of each cloud links the page that has it.

## Clean up

Nothing of a test should stay in the account. In this order:

1. **Look for what the suite left.** It removes its namespaces and waits for the volume to go; a run that was killed leaves them
   ([what it makes, and what it removes](conformance.md#what-it-makes-and-what-it-removes)). `kubectl get namespace -l
   treebind.example.org/conformance-run` lists them.
2. **Delete the claims and wait until `kubectl get pv` shows no volume of the test.** A volume that a class made goes with its claim
   when the class's reclaim policy is `Delete`, which is what a class without one has
   ([Kubernetes: reclaim policy](https://kubernetes.io/docs/concepts/storage/storage-classes/#reclaim-policy)). A class with `Retain`
   keeps the volume and the storage behind it, and the suite names it under "Left behind". Do this before the cluster goes: a cloud
   can leave the volumes of a cluster that is deleted.
3. **Remove Treebind** if you installed it for this alone, as step 7 of [on your own cluster](conformance.md#on-your-own-cluster)
   says.
4. **Delete what you made by hand**, such as a file system of the cloud, as the page of your cloud says.
5. **Delete the cluster**, as the page of your cloud says, and then **look in the account** for what the test made and the cluster did
   not take with it: volumes or disks, file systems, storage accounts, networks and roles. The bill that comes later is the check that
   you did it.

## Sending a report

Open a [storage conformance report](https://github.com/mohanedmoh/treebind/issues/new?template=conformance_report.yml) for each run, and
fill the fields from `report.md` as [sending a report](conformance.md#sending-a-report) says. The form is the same for a cloud, with
two fields that carry more:

| Field of the form | What a cloud report puts in it |
| :-- | :-- |
| Treebind version, Access mode, Overall result, Conformance output | As the suite wrote them, whole |
| Storage class and provisioner | The class and the provisioner, as the suite wrote them, such as `my-class (my.provisioner.example)` |
| Kubernetes version, distribution and cloud | What the suite wrote, the Kubernetes version and the number of nodes, and then the service and its mode, and the cloud: `EKS` with its managed node groups or its Auto Mode, `AKS` Standard or Automatic, `GKE` Standard or Autopilot |
| Anything else | The lines below, one for each that applies |

Under "Anything else", for a cloud report:

- **Cloud and service**, with its mode, as above, and **how many zones** the nodes were in (`kubectl get nodes -L topology.kubernetes.io/zone`
  shows each node's zone). Leave out the region, the account, the subscription or project, the cluster name, and every address and
  host name: the number of zones is useful, and their names are not.
- **Node image and system**: the `OS-IMAGE`, `KERNEL-VERSION` and `CONTAINER-RUNTIME` of `kubectl get nodes -o wide`, and the type of
  machine if you chose one.
- **The storage driver**: which one, whether it is built in, an add-on or installed by you, and its version.
- **The class**: its parameters, its mount options, its binding mode and reclaim policy (`kubectl get storageclass <class> -o yaml`),
  and for a file service the protocol and its version as the volume is mounted (`kubectl get pv <volume> -o yaml`, and the
  `volume.filesystem-type` of the report). What the class sets for the owner, the group and the mode of the root of the volume.
- **What the cloud added around the run**: a policy or an admission rule that changed or refused a pod, SELinux where the cloud turns
  it on, and any repair, upgrade or drain of a node that happened during the run.
- **Anything odd**: an event or an error message, a minimum size or a quota that stopped a claim, a step that you did by hand, and
  what you left out.
- **What you left behind**, if anything, and how you removed it.

A run that did not run to the end is worth sending, as the report of a problem: when a claim does not bind, a driver is missing or the
cluster refuses a pod, say which and what the cloud said. Do not change the matrix yourself: a maintainer enters an accepted report in
a pull request that links it.
