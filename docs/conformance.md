# The storage conformance suite

Treebind syncs files through a PersistentVolumeClaim, and how well it works depends on the storage behind the claim
([storage support](storage-support.md)). The conformance suite runs the sync guarantees of Treebind against one storage class
and one access mode in your cluster, and writes a report that says what held. `make conformance` runs it.

## What it is and what it is not

- **It is a measurement.** It makes a claim of your class, a Treebind that syncs it with a Git remote that it starts, and the pod of
  an application, and it checks what a person who uses Treebind would see: the volume is accepted, a file that the application
  writes becomes a commit, a commit becomes a file, the two sides settle a file that both changed, and deleting the Treebind
  leaves the data.
- **It does not say that a class is supported.** The status in its report is what the rules of
  [the status values](storage-support.md#status-values) give for the checks that ran. A row of the matrix changes only when a
  report is accepted into it, by a pull request that links the report issue. Running the suite changes nothing in the repository.
- **It has its four groups.** The checks of the volume, of the definition of done, of failure and the writer lock (the sync pod
  deleted in the middle of a burst of writes, a rollout, a second agent on the claim), and of several clients on `ReadWriteMany`
  (exclusive create and rename from two nodes) are here
  ([#108](https://github.com/treebind/treebind/issues/108)). The report says so on its `Suite covers` line, and `report.json` in
  `scope`, so that a report that is accepted says what it was measured against.
- **It builds nothing and makes no cluster.** The operator has to be installed in the cluster of the current kubeconfig, and the
  suite uses the agent image that the operator gives its sync pods.
- **It needs no privilege.** No privileged pod, no access to a node, no kind. It runs on a managed cluster as it does on a
  laptop.

## What it needs

| What | Why |
| :-- | :-- |
| A cluster, and a kubeconfig that reaches it | The suite uses the current context, and fails as "did not run to the end" when it does not reach a cluster |
| The operator installed: the Deployment `treebind-controller-manager` available in `treebind-system`, and the CRD established | [On your own cluster](#on-your-own-cluster) installs a release. The suite takes the Treebind version from its image, and the agent image from its `AGENT_IMAGE` |
| The storage class to test | `STORAGE_CLASS`. It has to exist, and a claim of it has to be able to bind |
| `kubectl`, `ssh-keygen`, Go and `make`, in a checkout of this repository | The suite is Go code that shells out to `kubectl`, and the ssh remote makes its deploy key with `ssh-keygen` |
| Network access from the cluster | The pod of the ssh remote installs OpenSSH and Git from the Alpine repositories when it starts, from the image `alpine:3.22`, and the pod of the application is `busybox:1.37.0` |
| A user who may make and delete namespaces, and read nodes, storage classes, volumes and the CRD | The suite makes two namespaces and reads the cluster. A user who may not read the nodes, the classes or the CRD, or make a namespace, stops the run, and the report says which. One who may not read volumes gets a run that did not look at the volume when it was removed, and says so. On a cluster of your own that is cluster-admin |
| Room in the cluster for a `1Gi` claim, five small pods and a namespace of their own, and two more small pods on `ReadWriteMany` | The pod of the application, the sync pod, the remote, and for the checks of failure a pod that lists the writer lock and the sync pod of a second Treebind; on `ReadWriteMany` the two pods of the clients |
| For `ReadWriteMany`, two nodes that a pod can be scheduled on | The checks of several clients put a pod on each of two nodes. On a cluster with fewer, they are skipped as `needs two nodes`, and the status cannot be `Supported` ([several clients](#several-clients-on-readwritemany)) |

The remote is the one of [local development](development.md): a pod that runs `sshd` as root, which `sshd` needs to log a
user in. It lives in a namespace of its own, so a cluster with a policy that does not take such a pod in a namespace has to let
this one namespace have it.

Two of the checks of failure and the writer lock list the slots of the lock from a pod that mounts the claim read-only and runs as
root, which is not privileged. The namespace of the run has to take such a pod as well, and the server of the class has to let root
read what the agent wrote: an NFS export with `root_squash` does not, and the run stops at the first of those checks and says so.

## On your own cluster

A report that can go into [the matrix](storage-support.md#storage-support-matrix) is of a release of Treebind, measured by the
suite of that release, so both come from one tag.

1. **Choose a release** on the [releases page](https://github.com/treebind/treebind/releases), one newer than 0.0.1-alpha.6:
   that release and the ones before it have no `VolumeReady` condition, and a run against one of them stops at
   `volume/volume-ready` and says so. If your cluster runs a newer one already, that is the release. The chart of a release up to
   `0.1.0-beta.1` is at `oci://ghcr.io/mohanedmoh/charts/treebind`, so give that address in step 2 for one of those. Put the
   release in `VERSION`, without its `v`:

<!-- tested: choose-the-release -->
```sh
VERSION=x.y.z
```

2. **Install it** with Helm, as [the quickstart](quickstart.md#1-install-the-operator) does, unless your cluster runs it already.
   The operator has to serve the whole cluster, as a plain install does. One that is limited to namespaces
   ([permissions](rbac.md)) does not see those of a run, which have new names each time.

<!-- tested: install-the-release -->
```sh
helm install treebind oci://ghcr.io/treebind/charts/treebind --version "$VERSION" \
  --namespace treebind-system --create-namespace --wait
```

3. **Check out the same release.**

<!-- tested: check-out-the-release -->
```sh
git clone --depth 1 --branch "v$VERSION" https://github.com/treebind/treebind.git
cd treebind
```

4. **Look at what the run will use.** It uses the current context of your kubeconfig, and `STORAGE_CLASS` is one of the classes
   of the cluster. `ReadWriteMany` needs two nodes.

<!-- tested: look-at-the-cluster -->
```sh
kubectl config current-context
kubectl get storageclass
kubectl get nodes
```

5. **Run the suite** ([running it](#running-it)), once for each access mode that you want a result for. Give a second run a
   `REPORT_DIR` of its own, or it writes over the report of the first.
6. **Read the report and send it** ([sending a report](#sending-a-report)).
7. **Remove Treebind** if you installed it for this alone. The chart keeps the CRD when it is uninstalled, and deleting the CRD
   deletes every Treebind of the cluster, so do not do this on a cluster that uses Treebind.

<!-- tested: remove-the-release -->
```sh
helm uninstall treebind --namespace treebind-system
kubectl delete crd treebinds.treebind.example.org
kubectl delete namespace treebind-system
```

## Running it

<!-- tested: run-read-write-once -->
```sh
make conformance STORAGE_CLASS=standard
```

`ReadWriteOnce` is the default. A class that gives `ReadWriteMany` is run again with that mode, as a class can behave differently
for each:

<!-- tested: run-read-write-many -->
```sh
make conformance STORAGE_CLASS=my-nfs ACCESS_MODE=ReadWriteMany
```

The other two modes of the issue template, `ReadWriteOncePod` and `ReadOnlyMany`, are refused with a message that says why: the
operator makes no sync pod for a claim of either.

What a run reads from the environment:

| Variable | Default | What it does |
| :-- | :-- | :-- |
| `STORAGE_CLASS` | None, required | The storage class to test |
| `ACCESS_MODE` | `ReadWriteOnce` | `ReadWriteOnce` or `ReadWriteMany` |
| `REPORT_DIR` | `conformance-report` | Where `report.json` and `report.md` go, relative to the directory of the repository |
| `KEEP` | Not set | `1` leaves everything that the run made, for you to look at |
| `TIMEOUT_SCALE` | `1` | Multiplies every wait: `2` for a class that is slow, `0.2` to see a class fail quickly |

A run that is still going after 140 minutes is ended, cleaned up and reported as interrupted. `CONFORMANCE_MINUTES=280` on the
command line of `make` changes the time: raise it when you raise `TIMEOUT_SCALE`, as the checks have 123 minutes between them when
each takes all its time.
On a cluster of kind with the class `standard` (local-path) a run takes about five and a half minutes, three of them for the checks
of failure. On `ReadWriteMany` the checks of several clients add about a minute, half of it the wait for a file event that a network
file system does not pass on. Each check has a timeout, which the report names when it is the cause of a failure: a wait that is
over says what it waited for and what it saw last.

**What CI runs.** For every change of the code, CI runs the suite twice on kind with the chart and the images of the change: in
`ReadWriteOnce` against `standard` (local-path) on one node, and in `ReadWriteMany` against NFS on three nodes. Both have to end with
every check passed. The NFS server is the one of the Linux kernel, in the image `registry.k8s.io/e2e-test-images/volume/nfs:1.6.0`
of the Kubernetes tests, its volumes are made by `csi-driver-nfs` 4.13.6, and they are mounted with `nfsvers=4.1`
([the manifests](https://github.com/treebind/treebind/blob/main/hack/nfs/nfs.yaml)). What passes there says nothing of another server or other mount options. A run of CI is no
[report](storage-support.md#how-a-report-becomes-a-row), and changes no row of the matrix.

**The exit status is for the run, not for the class.** `make conformance` exits 0 when the suite ran to the end, whatever the
status of the report: a class that fails is a result and not an error of the tool. It exits with an error only when the suite did
not run to the end: the kubeconfig does not reach a cluster, the operator is not installed or not available, or does not give a
Treebind of the run the condition `VolumeReady`, the storage class is not in the cluster, a step of the setup failed, or the run was
interrupted. The report is written in each of those cases too.

## What it makes, and what it removes

Each run makes two namespaces with a random suffix, `treebind-conformance-<id>` and `treebind-conformance-<id>-remote`, both
with the label `treebind.example.org/conformance-run`. In them: a claim of the class and the mode (`1Gi`), the pod of an
application that mounts it with a `subPath` and with `fsGroup: 65532`, as [what the volume needs](pod-security.md#what-the-volume-needs)
asks of an application, a Treebind that syncs the claim in both directions, its sync pod, and the ssh remote with a repository of
one commit. The checks of failure add a pod that lists the writer lock, and a second Treebind on the claim with
its sync pod, and remove them when each check ends; on `ReadWriteMany` the two pods of the clients mount the claim too. The remote
has a namespace of its own, so a run does not take the remote away from a
development cluster that is using it ([local development](development.md)), or from another run.

At the end, also after a check that failed or an interrupt (`Ctrl-C` once), it deletes both namespaces and waits for the
provisioner to remove the volume. What it could not remove is in the report under "Left behind", with what to do.

- A class with the reclaim policy `Retain` keeps the volume when the claim goes. The suite leaves that volume, and says its name: removing
  it, and the storage behind it, is for you, because only you know where that storage is.
- A run that is killed, or interrupted a second time, leaves its namespaces. They carry the label, so one command lists what is
  left and one removes it:

<!-- tested: find-what-a-run-left -->
```sh
kubectl get namespace -l treebind.example.org/conformance-run
kubectl delete namespace -l treebind.example.org/conformance-run
```

`KEEP=1` leaves the namespaces on purpose, and the report says so.

## The checks

Each check has a stable name, a kind, and a result. A **required** check decides the status; an **informational** one is
recorded and decides nothing. The checks run in this order, and a check that needs another does not run when that one did not
pass.

<!-- checks -->
| Check | Kind | Needs | What it proves |
| :-- | :-- | :-- | :-- |
| `volume/claim-binds` | required | | A claim of the class and the access mode is bound to a volume, once a pod uses it when the class binds at the first use. |
| `volume/pod-mounts-the-claim` | required | `volume/claim-binds` | The pod of an application that uses the claim starts, so that the volume is attached to its node and mounted. |
| `volume/class-facts` | informational | `volume/pod-mounts-the-claim` | What the class is: its provisioner, its binding mode and reclaim policy, and the type of the file system as the pod mounts it. |
| `volume/volume-ready` | required | `volume/pod-mounts-the-claim` | VolumeReady of a Treebind on the claim is True: the sync agent found a volume that creates a file exclusively, renames over a file in one step and lets it write. A refusal fails the check with the reason of the agent, and the rest of the run is skipped. |
| `volume/agent-probe` | informational | `volume/volume-ready` | What the sync agent measured of the volume: symlinks, the executable bit, case, its own file events and whether the events cover other clients: the measure volume.probe. |
| `done/first-pull` | required | `volume/volume-ready` | A file of the repository becomes a file in the pod of the application. |
| `done/application-write-is-a-commit` | required | `done/first-pull` | A file that the pod of the application writes becomes a commit on the remote, with the content that was written. |
| `done/git-push-reaches-the-application` | required | `done/first-pull` | A commit that is pushed from Git becomes a file in the pod of the application. |
| `done/same-file-changed-on-both-sides` | required | `done/first-pull` | A file that the application and the repository both changed between two syncs is settled by the default policy: the pod has the repository's version, and Conflict says ConflictResolved. |
| `done/deleting-the-treebind-keeps-the-data` | required | `done/first-pull` | Deleting the Treebind removes its sync pod and leaves the claim, bound, with the files on it. |
| `failure/sync-pod-deleted-in-a-burst` | required | `done/application-write-is-a-commit` | The sync pod deleted at once, forced with a grace period of 0, while the application writes a burst of files and the agent commits it, is replaced by one whose agent takes the writer lock again at a higher epoch, and every file of the burst is on the remote with what was written, added by one commit. |
| `failure/rollout-in-a-burst-has-one-writer` | required | `done/application-write-is-a-commit` | A rollout of the StatefulSet of the Treebind while the application writes a burst of files has one writer at every look, a second apart: never two sync pods ready, never a slot of the writer lock that an agent made after another took the lock over, and never a tip of the branch that does not descend from the one before. Every file of the burst is on the remote once. |
| `failure/second-agent-waits-for-the-lock` | required | `done/application-write-is-a-commit` | A second Treebind on the claim and the subPath of the first does not get the writer lock while the first holds it: for longer than the TTL of the lock it takes no slot and does no step, is not ready and says SyncPending, while the first commits what the application writes, once. When it is deleted, the first goes on with the lock that it had. |
| `clients/two-nodes-mount-the-claim` | required | `volume/volume-ready` | Two pods on two different nodes, which a required anti-affinity keeps apart, mount the claim at once. A cluster with fewer than two nodes that a pod can be scheduled on skips it, and the group, as needing two nodes. |
| `clients/exclusive-create-across-nodes` | required | `clients/two-nodes-mount-the-claim` | The two pods, started at one moment, create the same 500 names exclusively (open with O_CREAT and O_EXCL): each name is created by one of them, never by both or neither, and holds what that one wrote, as both read it. The writer lock counts on it. How many each created is the measure clients.race-split. A race in which one created fewer than 25 was not contested: the suite races up to 3 times, with fresh names, and then skips the check. |
| `clients/rename-is-whole-across-nodes` | required | `clients/two-nodes-mount-the-claim` | While one pod renames 100 versions of 128 KiB, one after the other, over a file, the other reads it whole each time: one version and all of it, never a mix, an empty or a missing file, and the last version in the end. Git counts on it. |
| `clients/listing-delay` | informational | `clients/two-nodes-mount-the-claim` | How long a new file that one pod makes takes to be in a listing of the directory on the other node, for three files: the measure clients.listing-delay. |
| `clients/file-events` | informational | `clients/two-nodes-mount-the-claim` | Whether a watch of the directory (inotify) on one node has an event of a file that the other node makes: the measure clients.file-events. |
<!-- /checks -->

The class `WaitForFirstConsumer` binds a claim when the first pod uses it, so the pod of the application is made with the claim, and
`volume/claim-binds` does not wait for `Bound` before it has one.

`done/same-file-changed-on-both-sides` takes the Service of the ssh remote away from its pod, which every cluster allows, so that
the pod and the repository each have a commit that the other lacks, and puts it back. It never touches a node.

The measures that a run records, which decide nothing: what the class is (`class.provisioner`, `class.binding-mode`,
`class.reclaim-policy`), the type of the file system that the pod mounts (`volume.filesystem-type`), what the sync agent measured
of the volume (`volume.probe`, [what the agent measures](storage-support.md#what-the-agent-measures)), how long a file that the
application wrote took to be a commit on the remote (`sync.write-to-commit`, which is the time of the settle and the scan that the
suite sets short, and a look every second), and the mode and the owner of a file that the agent wrote, as the pod of the application
sees it (`sync.file-mode-and-owner`). On `ReadWriteMany`, the checks of several clients add `clients.race-split`,
`clients.listing-delay` and `clients.file-events` (below).

### Several clients, on `ReadWriteMany`

The checks of the group `clients` are for a `ReadWriteMany` run: a `ReadWriteOnce` run does not ask for them, and its report has
them as `not applicable`. On a `ReadWriteMany` run the exclusive create and the rename are required, because the writer lock of the
volume ([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)) and Git count on them from every node that
mounts the claim, and the listing delay and the file events are measures, which decide nothing. Run them with
`ACCESS_MODE=ReadWriteMany`, as above, on a cluster with two nodes or more that a pod can be scheduled on.

- **Two clients on two nodes.** The suite makes two pods of `busybox:1.37.0`, not privileged, on nodes of Linux, that mount the
  claim of the run, and keeps them on two nodes with a required pod anti-affinity between them on `kubernetes.io/hostname`,
  which names no node. They mount a directory of the claim of their own, `clients`, beside the directory that the Treebind syncs
  and its state directory
  `.treebind`. The agent watches and scans only the directory that it syncs, so nothing of the sync and nothing of theirs meet,
  also when the Treebind that the checks of failure made again is syncing while they run, as they run last. They use the claim of
  the run and not one of their own: a second claim would be a second volume of the class, made and removed for four checks, which
  some classes make slowly or charge for, and the volume that is tested would not be the one that the Treebind was given.
- **`needs two nodes`.** Before it makes the pods, the suite counts the nodes that a pod can be scheduled on: of Linux, Ready, not
  cordoned, and without a taint `NoSchedule` or `NoExecute`. With fewer than two, `clients/two-nodes-mount-the-claim` is skipped as
  `needs two nodes: the cluster has 1 node that a pod can be scheduled on`, and the checks of the group that need it say the same.
  It is skipped the same way when the scheduler leaves the second pod `Pending` for five minutes because no node away from the first
  can take it, unless the scheduler says that the volume keeps it off the other nodes, by its node affinity or its zone, which is
  the class's and fails the check, as a second pod that is placed and cannot mount the claim does. A node that has attached as many
  volumes as it may is the cluster's, and skips it. The exclusive create and the rename are required, so a `ReadWriteMany` run on
  one node is `Partial`, and names them: a class cannot be `Supported` for `ReadWriteMany` without being run on two nodes.
- **The exclusive create.** The two pods create the same 500 names, in the same order, each with `set -C` in the shell, which opens
  the file of a `>` with `O_CREAT|O_EXCL` as Git opens a lock file and the agent a slot of the writer lock, and each writes its own
  name in the files that it made. They start at one moment: each says that it is ready, and the suite then writes a line to both,
  which reaches the two pods some milliseconds apart through the API server and the kubelets, without asking the clocks of two nodes
  to agree. The pod that is behind finds the files of the other until it has caught up, and from then on the two race for the same
  names. The check passes when every name was made by exactly one pod, none by both and none by neither, and holds the name of that
  pod as both pods read it. A volume that lets both pods think they made a file, as a cache of the attributes or a lock that is not
  shared does, fails it, and the reason names the names.

  How many names each pod made is the measure `clients.race-split`, as `260 and 240 of 500 names`, which decides nothing: two pods
  that race make about half each. A race in which a pod made fewer than 25 of the names, 5%, was not contested: that pod began when
  the other had made almost all of them, as when the line that starts it reaches it late, and the race showed nothing of two creates
  of one name at once. The suite then races again, in a directory of its own with fresh names, up to 3 races in all while the time of
  the check allows, and the measure has the split of each race. When none was contested, the check is skipped as `not contested: ...`. A name made by both pods or by neither,
  or that holds the wrong name, fails the check whatever the split: a race that was not contested still fails a class that let both
  pods make one name.
- **The rename.** One pod writes 100 versions of a file of 128 KiB, each in many writes to a file of its own in the same directory,
  and renames each over the same file, as Git replaces a ref or its index. The other pod reads the file in a loop from the moment the
  first version is whole on its node, through the renames, which take seconds, until it reads the last version: as often as it can
  for the two minutes that the renames may take, and twice a second for two minutes more, so that it looks at least two minutes
  after the last rename, more than the minute for which a client of NFS keeps the attributes of a file by default. Every read has to be one
  version and all of it, never a mix of two, never empty and never missing, and the last read the last version. It does not show that
  a reader sees every version, what a reader that keeps the file open across a rename sees, a rename of a directory, or anything of
  more than two clients.
- **The listing delay and the file events, which decide nothing.** `clients.listing-delay` is how long a new file that one pod
  makes takes to be in a listing of the directory on the other node, for three files, on the clock of the suite, which is good to
  about a tenth of a second; a file that is not in a listing after 90 seconds is told as such. `clients.file-events` says whether a
  watch of the directory with inotify (busybox `inotifyd`) on one node has an event of a file that the other node makes: `arrives`,
  `does not arrive`, or `could not be tested` and why. The watcher first has to see an event of a file of its own node, so that a
  watch that does not work is not told as an event that does not arrive. A network file system passes no events from one node to
  another, and the agent then finds a change of the application by its scan. Neither fails a class, whatever it says.

### Failure and the writer lock

The checks of `failure/` run after the definition of done, on its claim and its remote. Its last check deleted the Treebind, and
has to be its last, so each of them begins by making the Treebind again with the same spec, and waits for its agent to hold the
writer lock and for the Treebind to say `Synced` `True` at the tip of the remote: a Treebind that is made again on a claim that holds
its checkout takes it up, and nothing waits to be synced when the check begins. They use only what every cluster allows, as the rest
of the suite does.

The first two have the application write a burst of files, one every 0.2 seconds in a directory of the check's own, and wait for one
of them to be on the remote before they disrupt the sync: the agent is committing the burst then, and the application goes on
writing. The burst is stopped only once the agent of the new sync pod holds the writer lock and the burst has written three files
more, so that some files are written before the disruption, some while no agent writes, and some after; the output of the run says
how many of each. A file that the application cannot write fails the check. Then every file of the burst has to be on the remote
with what was written, and the Treebind has to say `Synced`
`True` at the tip of the remote. In the history from the commit before the burst, each file is added by one commit and changed by no
other, which a file that came twice, or in part and then whole, would be; no commit removes a file or joins two lines of history,
and the history begins at that commit.

- `failure/sync-pod-deleted-in-a-burst` deletes the sync pod with `--grace-period=0 --force`. kubectl turns a grace period of 0 into
  one of a second unless the deletion is forced; forced, the pod leaves the API at once and the StatefulSet makes the next one,
  while the kubelet may still be stopping the agent of the one before. That is the case the writer lock is for. The agent of the new
  pod has to say in its log that it holds the lock, at an epoch above the one of the agent before it. On kind the kubelet still
  stops the agent before with a signal, and it gives the lock back within a second or two: the run shows the lock handed over in a
  burst, not taken over after its TTL from an agent that could not give it back, which is the end-to-end suite's (below).
- `failure/rollout-in-a-burst-has-one-writer` runs `kubectl rollout restart` on the StatefulSet of the Treebind, and looks every
  second, from before the rollout until the sync has settled, at the sync pods, the slots of the writer lock and the tip of the
  remote. A second writer would show as two sync pods ready at once; as a slot of the lock that an agent made above the epoch of
  an agent after it, which went on as if it held the lock after the other took it; or as a tip of the remote that does not descend
  from the one seen before it. The lock is listed once before the rollout, and has to show a slot of the agent that holds it.
- `failure/second-agent-waits-for-the-lock` makes a second Treebind on the claim and the `subPath` of the first, as a person can by
  mistake. Once its agent has passed its checks of the volume it is watched for 50 seconds, the TTL of the lock and two of its
  looks, while the application writes a file: it takes no slot of the lock, its log says no step that only the holder takes, and its
  Treebind is not ready; the watch ends with a read of its log, and its agent has not been started again. Its status has to say
  `Ready` `False` and `Synced` `Unknown` with `SyncPending`, from a report that the operator read (`AgentUnreachable` `False`), and
  the first agent commits the file once. When the second Treebind is deleted, the first commits a file that the application writes
  after it, with the same pod, the same holder and epoch of the lock, and no slot of another holder.

The slots of the lock are in `.treebind/lock` at the root of the claim ([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)),
which the application does not mount. The pod that lists them mounts the whole claim read-only. On a claim that one node mounts at a
time it goes to the node of the pod of the application by a pod affinity to the label of that pod, and not by the name of a node.

A check of failure that ends, whatever way, removes the second Treebind and the pod that lists the lock, and the next one makes the
Treebind again. When the Treebind does not come back in sync after a check of failure that failed, the checks after it are skipped
and say so; the first check of failure that cannot begin fails on its own.

**What is not here.** The specs of failure that need the node stay in the end-to-end suite (`make test-e2e-failures`,
[local development](development.md)): the agent killed from the node between two steps, while Git stages the files of a commit and in
the middle of the files of an update, a holder of the lock frozen so that a second agent takes it over, and a volume filled up. They kill or
freeze a process through a privileged pod with the process namespace of the node, which this suite does not have.

## Reading the report

A run writes `report.json` and `report.md` in `REPORT_DIR`, and prints the same to the terminal. It writes them when it ended early
as well, and then they say why.

The **overall result** is one of the three that the issue template words:

| Overall result | When |
| :-- | :-- |
| `All checks passed` | The run ended, and every check that applies to it passed |
| `Some checks failed` | The run ended, and a check that applies to it did not pass: it failed, or it was skipped. The status says which |
| `The suite did not run to the end` | The cluster was not as the suite needs it, a step of the setup failed, or the run was interrupted. The report says the cause in a line, and the status is `Not tested` |

The **status** is for the matrix of [the storage support page](storage-support.md#status-values), and it follows the required
checks only:

| Status | When |
| :-- | :-- |
| `Supported` | Every required check passed |
| `Partial` | Some required checks passed, and others failed or were skipped. It names them |
| `Failed` | The sync agent refused the volume (`ObjectStoreVolume`, `NoExclusiveCreate`, `NoAtomicRename`, or another reason that the agent gives for a volume that cannot hold a checkout, as [storage that is refused](storage-support.md#storage-that-is-refused) says), or no required check passed and one failed |
| `Not tested` | The suite did not run to the end, or no required check ran |

A result of a check is `Pass`, `Fail` or `Skipped`, with the reason in words when it is not `Pass`.

**A skipped check is not a pass.** A check is skipped when it did not run, and the reason says why:

- `<check> failed`: a check that it needs failed, and the cause is told once, at the check that failed.
- `the volume was refused`: the sync agent refused the volume, and the checks that need a volume that it accepts did not run.
- `the check is for ReadWriteMany only`: the access mode of the run does not ask for it. Such a check is not required of the run, and
  it does not change the status.
- `<check> failed, and the Treebind did not come back in sync after it`: a check of failure that comes after one that failed
  could not begin with the Treebind of the run in sync.
- `needs two nodes: ...`: the cluster has fewer than two nodes that a pod can be scheduled on, which it says, so the checks of
  several clients could not be done. The exclusive create and the rename are required on `ReadWriteMany`, so it keeps the status from
  `Supported`.
- `not contested: ...`: in every race of `clients/exclusive-create-across-nodes`, one pod made fewer than 25 of the 500 names,
  which it says for the last race, so the two pods did not race for them and the check showed nothing. It is not a failure of the
  class, and the check is required, so it keeps the status from `Supported`. It comes from a pod that began late, as an API server or
  a node that is busy can make it: run the suite again with the same settings, for example
  `make conformance STORAGE_CLASS=my-nfs ACCESS_MODE=ReadWriteMany`, when the cluster is quieter.
- `could not be tested: ...`: `clients/file-events` could not make a watch work on its own node, and says why. It is informational.
- `the log of the sync pod has no line of what the agent measured of the volume: ...`: `volume/agent-probe` had nothing to read,
  because the agent measured nothing, or is of 0.0.1-alpha.8 or before, which does not measure. It is informational.
- `the run ended before this check ran`: the run was interrupted or stopped by a problem of the setup.

A required check that was skipped for another reason, and any required check when the run ended early, keeps the status from being
`Supported`: it is `Partial`, or `Not tested`, and it says which check was left out.

## Sending a report

Open a [storage conformance report](https://github.com/treebind/treebind/issues/new?template=conformance_report.yml) and fill
its fields from `report.md`: its headings are the fields of the form, in the order of the form, and the last block is the output.
Read it before you post it. The report hides the names of the nodes and of the remote and every address, but a message that the
cluster gave can hold something that the suite does not know to hide. Add what the report cannot know: the distribution and the
cloud beside the Kubernetes version, and under "Anything else" the mount options, node types, the network, and `TIMEOUT_SCALE` if
you set it. On EKS, AKS or GKE, [the guides for the clouds](cloud-smoke-test.md#sending-a-report) list what else a report of a cloud
has: the service and its mode, the zones, the node image and the storage driver.

Do not change the statuses of the matrix yourself: a report that is accepted is entered by a maintainer, in a pull request that
links the report ([how a report becomes a row](storage-support.md#how-a-report-becomes-a-row)).
