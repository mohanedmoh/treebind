# Local development

A contributor needs a laptop, a container runtime and no cloud account.
[CONTRIBUTING.md](https://github.com/treebind/treebind/blob/main/CONTRIBUTING.md) links here.

## Prerequisites

| Tool | Version | Why |
| :-- | :-- | :-- |
| Go | 1.26 or later (the module declares `go 1.26.12`) | Build and test |
| Git | A current release | The agent shells out to it only through `internal/agent/git` |
| Docker or Podman | Any current release | Builds images and runs kind. On rootless Docker or Podman, kind's nodes have no local storage capacity isolation, and a sync pod stays `Pending` until its Treebind requests 0 ephemeral storage ([the resources of the sync pod](pod-security.md#the-resources-of-the-sync-pod)); the end-to-end tests do not set that |
| kind | A current release | Local clusters for `make dev` and the end-to-end tests |
| kubectl | Within one minor version of the cluster | Talks to the cluster |
| ssh-keygen | Any OpenSSH client | `make dev-ssh` and the end-to-end suite make the deploy key of the ssh remote with it |
| make | GNU make | Every task has a target |
| kubebuilder | v4.16, only when you scaffold a new API | Code generation for new types |
| Helm (optional) | Pinned in `release.yml` | Lint and render the chart in `charts/treebind` (`helm lint charts/treebind`). `make test-chart` downloads the pinned version into `bin/` itself (linux/amd64 or linux/arm64, checked against the SHA-256 that `release.yml` pins for each) |
| ko | Pinned in the Makefile and `release.yml` | `make dev` downloads it into `bin/`; the release workflow pins the same version |
| govulncheck | Pinned in the Makefile | `make vulncheck` downloads it into `bin/` and fails when the code calls a known vulnerability, in a module or in the Go standard library of the version in `go.mod`. CI runs it on every pull request; run it with the Go version of `go.mod` as your `go`, because it reads the standard library of the Go that is installed |
| cosign | Pinned in `release.yml` | Used only by the release workflow; see [releasing.md](releasing.md) |

The Kubernetes versions under test are 1.35 to 1.37. The CI matrix moves up as
versions leave support (1.35 reaches end of life on 28 February 2027). Tools such
as `controller-gen` and `setup-envtest` are downloaded by `make` into `bin/` on
first use.

## First run

```sh
git clone https://github.com/<you>/treebind.git
cd treebind
git remote add upstream https://github.com/treebind/treebind.git

make install        # install the CRD into the current cluster
make run            # run the operator from your machine
kubectl apply -f config/samples/treebind_v1alpha1_treebind.yaml
kubectl get treebind -w
```

`make run` needs a cluster to talk to. If you do not have one, the next
section gives you everything, operator included, in a single command.

## The dev cluster

`make dev` needs only Docker and kind. It creates a kind cluster named
`treebind-dev` if it does not exist, builds the operator and agent images with
ko straight into the cluster, installs the CRD, deploys the operator and
starts a throwaway Git remote in the `treebind-dev` namespace, so the loop needs
no Git host account. Run it
again after a code change: the cluster is reused and the images are rebuilt.

```sh
make dev
kubectl apply -f config/samples/treebind_v1alpha1_treebind.yaml
kubectl get treebind,statefulset,service,pod
kubectl -n treebind-system logs -l control-plane=controller-manager --prefix -f
```

The operator runs as two replicas here, as it does everywhere, and the one that
holds the lease reconciles. The other waits for the lease and reconciles nothing,
which is why the command above reads the logs of both. To work with a single
replica, see [operator-replicas.md](operator-replicas.md#running-one-replica).

The operator creates a one-replica StatefulSet and a headless Service, both named
`treebind-sample-sync`, and reports `Ready` in the Treebind's status. The sample
names a claim, a key Secret and a known hosts ConfigMap that the dev cluster does
not have, so the sync pod stays `Pending` until you create them. Once it runs, the
agent makes the checkout and pulls, and `Ready` turns `True` after the first pull that
passes ([the probes](agent-status.md#the-probes)). The sample still names a GitHub
repository.

The Git remote serves one empty bare repository, `sample.git`, over the git
protocol. A Treebind that syncs from it is not ready while it has no commit: the
pull says `BranchGone`, and `Ready` stays `False` until a commit is pushed to it, by you or, for a Treebind that
syncs in both directions, by the agent with the first commit of what the application writes. Reach it
from the terminal through a port-forward:

```sh
kubectl -n treebind-dev port-forward svc/git-remote 9418:9418 &
git clone git://127.0.0.1/sample.git
cd sample
git commit --allow-empty -m "First commit"
git push origin HEAD:main
cd ..
kill %1
```

The remote accepts anonymous pushes, so keep it behind the port-forward and do
not expose it. The repository lives in an emptyDir, so it is empty again after
the pod is recreated. The `git://` URL is for your terminal only: the sync agent
speaks ssh and https and refuses the rest, so a Treebind needs the ssh remote below.

### An ssh remote for a Treebind

```sh
make dev-ssh
```

starts a second remote, `git-remote-ssh`, that speaks ssh, and makes what a Treebind
needs to reach it: a deploy key in the Secret `dev-deploy-key`, the host key of the remote
in the ConfigMap `dev-known-hosts`, both in the namespace `default` (`hack/dev-ssh.sh
<namespace>` takes another), and it prints a claim and a Treebind to apply. The pod runs
sshd as root and installs it with `apk` when it starts, so it needs the network and is for
the dev cluster only. It runs in the namespace `treebind-dev`, and a run that must not take the remote
away from the ones that use it, as [the conformance suite](conformance.md) does, gives it a namespace of its own with
`REMOTE_NAMESPACE`. The repository is `/srv/sample.git`, empty until you put something in it:

```sh
kubectl -n treebind-dev exec deploy/git-remote-ssh -- su git -c '
  git init -q --initial-branch=main /tmp/seed && cd /tmp/seed &&
  git config user.name dev && git config user.email dev@example.com &&
  echo hello > hello.txt && git add -A && git commit -q -m first &&
  git push -q /srv/sample.git main'
```

The sync agent then clones it into the claim, and its log and report say so:

```sh
kubectl logs dev-ssh-sync-0 | grep Checkout
```

```sh
make dev-down
```

deletes the cluster.

## The end-to-end tests

`make test-e2e` runs the suite in `test/e2e` on a kind cluster. Besides the specs of the operator itself, it runs the definition
of the MVP with the real agent: a Treebind that syncs in both directions, a pod that mounts the claim with the same `subPath` as an
application does, and the ssh remote that `make dev-ssh` starts. A file written in the pod has to be a commit on the remote, a
commit pushed from Git has to be a file in the pod, and both have to go on after the pod of the sync is deleted with and without its
grace period and after the leader of the operator is deleted. The last spec reads the outcomes as a user does, with `kubectl
describe`: after each of the two changes `Synced` is `True` with the reason `InSync`, `Conflict` is `False`, `Ready` stays `True`,
and `Last Synced Commit` is the full id of the tip of the remote ([the conditions](agent-status.md#what-synced-and-conflict-say)).
The operator reads the report of the agent every 30 seconds, so that spec waits for the status for up to two minutes after the
change has arrived.

The suite builds the agent image with ko into the cluster, as `make dev` does, so `make ko` downloads it the first time. It needs
the network for what the cluster pulls (the image of the remote, `busybox` for the pod of the application) and for the `apk` that the
pod of the remote runs when it starts. To run only the definition of done against a cluster that is there, give the focus
`Definition of done` to the `go test` command that the target runs.

The suite runs the same on an arm64 Linux host as on an amd64 one. It builds the operator image with `make docker-build`, from the
`Dockerfile`, for the platform of Docker, and the agent image with ko for the architecture of Go (`go env GOARCH`); on a host
whose Docker and Go are of its own architecture, both are images of that architecture, so do not set `DOCKER_DEFAULT_PLATFORM` (or
`GOARCH`) to another one. The kind node images, the images that the cluster pulls and cert-manager are published for both, so
install the kind of your architecture and nothing else changes. The scripts that install the chart (`make test-chart`,
`make test-quickstart`, `make test-upgrade`, `make test-conformance`) build both images with ko, and download the Helm that
`release.yml` pins for linux/amd64 or linux/arm64, each checked against its own SHA-256. CI runs the suite as the job `e2e` on GitHub's amd64
runner and as the job `e2e-arm64` on its arm64 runner (`ubuntu-24.04-arm`), both on every pull request that changes code, and the
nightly workflow runs both on each Kubernetes version of [the support window](kubernetes-support.md). The other kind jobs of CI
and of the nightly run on amd64. Each job installs the kubectl of the version of its cluster when the one of the runner is more than
one minor version away.

The specs that wait for minutes carry the Ginkgo label `long`: the one that counts what the agents of a Git host ask it for, the ones
that pause a Treebind, and the one that syncs a directory of 50,000 files within a small memory limit. `make test-e2e` leaves them
out, and `make test-e2e-long` runs only them, on a kind cluster that it creates and removes as `make test-e2e` does. CI runs them as
the job `e2e-long`, beside the `e2e` job. The nightly workflow runs them on each Kubernetes version, and the release workflow before it
publishes.
Give the label to a new Context that takes more than about five minutes because it waits: the time that `make test-e2e` has is 30
minutes, and every pull request waits for it.

The specs that cause a failure on purpose carry the Ginkgo label `failure`, and those that need several nodes the label `nodes`
([below](#the-end-to-end-specs-on-three-nodes)). `make test-e2e` leaves both out, and `make test-e2e-failures` runs only the
first, on a kind cluster that it creates and removes as `make test-e2e` does, with a timeout of an hour. They need more of the
cluster than the other specs do. The agent is the first process of its container, which no process
of the container can kill or stop, so they kill and freeze it from its node, through a privileged pod with `hostPID` that runs
`busybox`: the cluster has to admit such a pod, as kind does, and the node has to use cgroup v2, whose freezer they use, as
GitHub's runners and current Linux distributions do. The specs remove that pod when they end. The first of them kills the agent
between two steps, as an out-of-memory kill does, and checks that its container comes back in the same pod, waits a TTL of the
writer lock that the killed agent did not give up, takes it with a higher epoch, and brings in what was written on both sides while
it was down ([#55](https://github.com/treebind/treebind/issues/55)). The next ones kill the agent while Git stages the files of a
commit and in the middle of the files of an update, and kill the Git that stages the files of a commit, each on a burst of 3000
small files, which with their objects take about 25 MB of the node's disk until the spec removes its claim and its repository.

Another takes the ssh remote away while the application writes a file and a commit is pushed from Git in the pod of the remote, and
brings it back. The remote keeps its repositories in an `emptyDir` and makes its host keys when it starts, so it is not stopped:
its Service is given a selector that matches no pod, so that kube-proxy refuses the connections of the agent, and then the selector
it had. The spec checks that `Synced` says `FetchFailed` while `Ready` stays `True`, and that once the remote is back each change is
on the other side, added by one commit, within the five minutes that the back-off of the agent's pulls calls for. It needs nothing
beyond what the other failure specs need.

Another puts a second Treebind on the claim and the `subPath` of the first, which the operator accepts and whose agent
waits for the writer lock for as long as the first agent holds it, and freezes the first agent with the freezer of cgroup v2 for
longer than the lock's TTL while the application writes a file. The second agent takes the lock over and commits the file; the
spec thaws the first as soon as it sees that, checks that it stops without writing and comes back as the standby, and deletes the
second Treebind, after which the first takes the lock again and syncs in both directions. It adds a pod that mounts the whole claim
read-only, to read the lock's slots and look for files that a step leaves, which the pod of the application cannot see.

Another fills the volume of a Treebind until it has no room left, sees the agent say `InsufficientSpace` and run on, and frees it again. Its claim is on a tmpfs of 16 MiB
that the privileged pod mounts on the node, so it needs a node where that pod can mount a tmpfs, as the node of a kind cluster is, and
it never fills the node's disk: a claim of local-path is a directory on that disk, and the script writes only into a tmpfs, and never
more than the tmpfs holds.

CI runs them in a job of their own, `e2e-failures`, on a kind cluster of its own and in parallel with the `e2e` job, on every pull
request that changes code, so that a pull request waits for the longer of the two and not for their sum. The nightly workflow runs
them as well on each Kubernetes version of the support window.

`hack/inject.sh` is what kills, freezes and fills, and you can run it against `make dev` to see a failure yourself:
`hack/inject.sh kill <namespace> <pod of the sync>` kills the agent, `freeze` and `thaw` stop and start it, and
`hack/inject.sh cleanup` unmounts the tmpfs and removes the privileged pod. It refuses a kubectl context that is not a kind cluster.
`hack/inject.sh kill-at <namespace> <pod> agent <seconds> +/work/.treebind/updating` kills the agent in a moment that files on
its volume mark (`+` for a file that has to be there, `-` for one that must not): it freezes the container when they all hold, and
kills it only when they still hold once it is frozen. `kill-git-at` does the same to a Git that the agent started, from inside its
container, and the agent runs on. `tmpfs-mount <node> <name> <mebibytes>` mounts a tmpfs on a node for a static PersistentVolume of type
`local` to point at, `tmpfs-fill <node> <name> <bytes-left>` fills it with zeros until that many bytes are free, and `tmpfs-free`,
`tmpfs-df` and `tmpfs-unmount` take the filler away, say how much is free and unmount it.

## The end-to-end specs on three nodes

`make test-e2e-nodes` runs the specs of `test/e2e` that carry the Ginkgo label `nodes`, and no other, on a kind cluster of a control
plane and two workers that it creates and removes (`hack/nodes/kind.yaml`). They check, with a real scheduler, [where the sync pod
runs](storage-support.md#access-modes-and-where-the-sync-pod-runs) and that it follows the application:

- on a `ReadWriteMany` claim without `appSelector`, the sync pod has no affinity, runs on the other worker than the application,
  which `spec.agent.nodeSelector` names, and syncs in both directions;
- on a `ReadWriteOnce` claim with `appSelector`, the sync pod is `Pending`, and `Ready` is `False` with `SyncPodUnschedulable`,
  until the application has a pod with a node; the scheduler then puts it on that node, through the required pod affinity that the
  operator gives it, and the operator never sets its `nodeName`;
- `kubectl drain` of the node of the application and the sync pod brings both back on the other worker, a file written and a commit
  pushed just before the drain each reach the other side, nothing written before is lost, and the Treebind is `Synced` again;
- when a rollout moves the application to the other worker, which still takes pods, the operator deletes the sync pod with the
  event `SyncPodFollowsApplication`, the scheduler puts the new one beside the application
  ([when the application moves](storage-support.md#when-the-application-moves)), and again nothing is lost on either side.

They then take away the node of a sync pod that holds the writer lock
([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)), on a `ReadWriteMany` claim without
`appSelector`, with the sync pod on the first worker and the application and the ssh remote on the second, where a file is written
in the application and a commit is pushed from Git every 4 seconds while the node is away:

- `kubectl drain` of the node of the sync pod is done within 2 minutes, because no PodDisruptionBudget holds the sync pod: the
  operator makes none. The agent stops on `SIGTERM` and gives the lock up, the new sync pod on the other worker takes it at once
  with a higher epoch, every file is on both sides, added once, and the Treebind is `Synced` again;
- the node of the sync pod is lost: the spec pauses its container with `docker pause`, which freezes its kubelet and the agent where
  they are, waits for the node to be `NotReady` and for `Ready` to say `SyncPodNodeNotReady`, and then gives the node the taint
  `node.kubernetes.io/out-of-service`, as [the table of the probes](agent-status.md#the-probes) says to. Kubernetes deletes the
  pod, the StatefulSet makes a new one on the other worker, and its agent takes the lock a TTL after the last heartbeat of the
  frozen one, with a higher epoch, and syncs what was written on both sides while the node is down. The spec then unpauses the
  node, and the frozen agent wakes up in a pod that is gone, with changes to sync on both sides: it has to find the lock lost and
  write nothing. Its log says no commit, push or update after it woke up, it makes no slot of the lock, and the remote takes no push
  from its address. Then every file is on both sides, added once, and the Treebind is `Synced` again.

Each check of the lock reads what the agents left: a pod on the second worker mounts the whole claim read-only and prints each slot
of the lock that it finds, so that the specs see which agent made which slot and that the lock went from one agent to the next
once, and a hook of the repository on the remote writes down the address that each push comes from. The node is paused and not
stopped because a node that is stopped and started again comes back without the processes of its pods, so that no agent wakes up,
and the new sync pod sees the same in both cases, a heartbeat that stops. The agent is frozen between two steps, once it has synced
what was written before: a holder that is frozen in the middle of a step finishes it when it wakes up, which ADR 0012 gives as the
limit of the lock and which the compare-and-swap of the push, the commit and the fast-forward is for. The specs pause the node and
look at its containers with `docker`, so they need kind on Docker, as the image build of the suite does. The times that they
measure are quoted as the measured ones of
[the runbook for a drained or lost node](node-loss-and-drain.md#recovery-time-per-storage-type), so a change that changes them
changes that page too.

A volume of kind's class `standard` is a directory on the disk of one node, with that node in its affinity, so that a pod that uses
it can never run on another node. Every node of `hack/nodes/kind.yaml` mounts the directory `/tmp/treebind-e2e-nodes` of the
machine, and the specs add the class `shared`, whose volumes kind's provisioner makes there (`sharedFileSystemPath`): they have no
node affinity and hold the same files on every node. Nothing is attached to a node for such a volume, and Kubernetes lets pods on
two nodes mount it whatever the access modes of the claim, so the specs check where the scheduler and the operator put the pods,
and not that a second node is refused the volume, nor the detach and attach of a disk that one node mounts at a time, which kind
does not have.

A cluster named `KIND_CLUSTER` that is already there is used as it is, so remove one of a single node first: the specs stop when
they do not find two workers. Three nodes on one machine need more inotify instances and watches than many systems give, and CI
raises them as `make test-conformance-nfs` asks; on a machine where a node does not become ready, run
`sudo sysctl -w fs.inotify.max_user_instances=512 fs.inotify.max_user_watches=524288`. The run takes about 22 minutes on a
machine with a warm Go cache, of which the specs are nine: nearly two of them the wait of the operator, which lets a sync pod run
for 2 minutes before it moves it, and five the specs of the writer lock, most of it what they wait for, about 40 seconds for a
paused node to be `NotReady`, the TTL of the lock of 30 seconds, and the operator, which reads the report of the agent every 30
seconds. Most of the rest is the cluster of three nodes and the two image builds. CI runs the specs as the job `e2e-nodes` for a
pull request that changes code.

A run that fails keeps the cluster. Delete the namespace `treebind-nodes-e2e` before `make cleanup-test-e2e`, so that the
provisioner removes the directories of its volumes: what the pods wrote there belongs to root and to the user of the agent, and a
cluster that is deleted first leaves it in `/tmp/treebind-e2e-nodes`. A spec that fails unpauses the node that it paused, but a
run that is killed in the middle can leave it paused, with its pods: `docker ps` shows it `Paused`, and `docker unpause <name>`
comes first, or the namespace is not deleted.

## The Helm chart

`make test-chart` installs the chart in `charts/treebind` on a kind cluster that it creates and deletes, as `make test-e2e` does, and
proves that a Treebind syncs through it: what the definition of done above proves for the kustomize deployment. The script is
`hack/test-chart.sh`, and CI runs it as the job `chart-install`, with the same node image as `e2e`, so a contributor runs the same
thing as CI. It needs Docker, kind, `kubectl`, `ssh-keygen`, the network, and `make ko` (it downloads ko into `bin/`).

It downloads the Helm that `release.yml` pins, by version and SHA-256, into `bin/`, so it needs no Helm of its own; on a machine that is
neither linux/amd64 nor linux/arm64, set `HELM` to a Helm of that version. It builds the operator and the agent image from the checkout with ko into the
nodes of the cluster, as `make dev` does, and installs the chart with `--set` for both images, since a release has not published them.
It then checks that the operator rolls out as two replicas, that the CRD is `Established` and that the operator has the agent image
(`AGENT_IMAGE`, from `agent.image`), starts the ssh remote of `make dev-ssh`, and waits until a Treebind that syncs in both directions
is `Ready` and `Synced` with the commit that the remote has. A file that the remote was seeded with has to be in a pod that mounts the
claim, and a file that this pod writes has to be a commit on the remote, which is the pull and the push. A `helm upgrade` with the
same values must not replace the operator's pods. After `helm uninstall` the operator is gone, and the CRD, the Treebind and its sync
pod are still there, because the chart keeps the CRD (`crd.keep`): the script checks that and installs the chart again over what was
kept. It takes about four minutes on a machine with a warm Go cache, and most of that is the kind cluster, the two image builds and the wait
for the status of the Treebind, which the operator reads from the agent every 30 seconds. Cleanup is always done, and a failure prints
the state of the cluster before it.

The cluster has to be fresh: the script stops if the Treebind CRD or the namespace `treebind-system` is there, as they are after
`make deploy` or `make dev`.

To install the chart in a cluster of your own from a checkout, build the two images into it and pass them to the chart. The chart of a
checkout has the version `0.0.0-dev`, whose images no release publishes, so without them the operator, and the sync pods that it makes,
cannot pull theirs. To install a release instead, follow [the quickstart](quickstart.md#1-install-the-operator). ko prints
`kind.local/<name>:<tag>`, which the chart takes as a repository and a tag:

```sh
make ko
export KO_DOCKER_REPO=kind.local KIND_CLUSTER_NAME=kind   # the name of your kind cluster
operator="$(bin/ko build --base-import-paths --platform="linux/$(go env GOARCH)" ./cmd/operator)"
agent="$(bin/ko build --base-import-paths --platform="linux/$(go env GOARCH)" ./cmd/agent)"
helm install treebind charts/treebind --namespace treebind-system --create-namespace \
  --set manager.image.repository="${operator%:*}" --set manager.image.tag="${operator##*:}" \
  --set agent.image.repository="${agent%:*}" --set agent.image.tag="${agent##*:}"
kubectl -n treebind-system rollout status deployment/treebind-controller-manager
```

A release publishes both images with the tag `v<chart version>`, which the chart uses when `manager.image.tag` and `agent.image.tag` are
not set, so an install from the released chart needs no `--set`.

## The quickstart

`make test-quickstart` runs the commands of [the quickstart](quickstart.md) and of the three worked examples in `docs/examples/` on a
kind cluster that it creates and deletes, as a reader runs them, so that the pages cannot say what the code does not do. The script
is `hack/test-quickstart.sh`, and CI runs it as the job `quickstart` with the same node image as `e2e`, for a pull request that
changes code and for one that changes only those pages. It needs what `make test-chart` needs, and Perl, and takes about eight
minutes on a machine with a warm Go cache, a third of it the two image builds and most of the rest the waits that the pages ask for.

Each command of the pages is in a fenced `sh` block that follows a line `<!-- tested: <name> -->`. The script takes the blocks out
of the pages and runs each as it is written, in a bash of its own and in one working directory, in the order of the pages, as a
reader pastes them into one terminal; so a block may use the files that an earlier block wrote, and not its shell variables. Between
the blocks the script checks what the page says the reader sees. What a command prints is shown in a block that follows a line
`<!-- output: <name> -->`, and the script holds it to what the command printed, with commit ids, times and ages left out and runs of
spaces taken as one; a line `...` stands for lines that the page leaves out. A block that a reader runs again until a change is
there, such as a look at the branch after a write, is run until it prints what the page shows. A block that the test cannot run,
such as `kind create cluster` or the commands for a repository of your own, follows a line `<!-- not tested: <why> -->`. The
script fails when an `sh` block of the pages has neither line, when a page marks a block or an output that the script does not
run or hold, and when `docs/examples/` has a page that it does not run, so a command that is added to a page has to be added to
the script as well.

The pages install the published chart, and a pull request is not a release. So the script builds the operator and the agent image
from the checkout with ko into the cluster, as `make test-chart` does, and puts a `helm` first on the PATH of the blocks that runs the
pinned Helm with the same arguments, except that in `helm install` the chart has to be `oci://ghcr.io/treebind/charts/treebind`
with the version that the page names, which it replaces with `charts/treebind` and `--set` for the two images. Nothing else of any
command changes. `make test-quickstart RELEASED=1` runs the pages exactly as they are written, against the published chart and
images, which is how a release is checked ([releasing](releasing.md#release-checklist)). The version that the page installs is
printed by `hack/quickstart-version.sh`, and the release workflow refuses a tag that is not that version.

When a change to the code changes what a page shows, such as the message of a condition, change the page in the same pull request.

The Treebinds that the pages show are checked without a cluster too. `internal/controller/docs_yaml_test.go`, which `make test`
runs, creates each one of the README files and of `docs/`, except the decision records, with a server-side dry run against the CRD,
so a field that the CRD does not have, or a value that it refuses, fails the test. A block that shows only a part of a Treebind
begins at `spec:`, and is checked inside the smallest Treebind that the CRD takes.

## The recipes

A recipe in `docs/recipes/` sets up Treebind with an application that people run. `make test-recipes` runs their commands in the same way as the
quickstart's, and `make test-recipes RECIPES="prometheus-rules"` those of the ones that you name. The script is `hack/test-recipes.sh`, and what
the two scripts share is in `hack/pages.sh`. The images of the applications are large, so a recipe is not part of `make test-quickstart`: CI
runs the recipes for a pull request that changes a recipe, the quickstart, whose first steps they need, the bridge or one of its drivers, or these
scripts, and every night.

The script changes the storage class of the cluster first, so that a new volume belongs to root and only the `fsGroup` of a pod lets another
user write to it. That is how most cloud disks behave. kind lets every user write to a new volume, so a recipe with a missing `fsGroup`
would pass there and fail for the people who follow it. `VOLUMES=kind` leaves the storage class as it is, which is what a reader with a kind
cluster has: try a new recipe both ways when its application and the agent run as different users.

The recipe `two-clusters` makes a second kind cluster, with the name of the first and `-west`, and deletes it at the end.

The recipe `n8n` has the image of the bridge from the checkout, under the name that the page gives the one of the release. The driver of n8n in it is
`integrations/n8n/driver.mjs`. `make test-drivers` runs the tests of the driver, which need Node.js 22 or later and no cluster.

A new recipe is a page, an entry in the navigation, and a function `recipe_<name>` in the script that runs its blocks in the order of the page.
Name its images by digest.

## The upgrade

`make test-upgrade` upgrades the newest release to the checkout on a kind cluster that it creates and deletes, which is how a user
upgrades, and checks that nothing that a cluster has stored is lost. It is the test of the risk that a change to the CRD or to the
behaviour of the operator or the agent breaks the Treebinds that a cluster already has. The script is `hack/test-upgrade.sh`, and CI runs
it as the job `upgrade` for a pull request that changes code, with the same node image as `e2e`, and every night on each supported
Kubernetes version. It needs what `make test-chart` needs, and `curl` and `jq`, and takes about six minutes on a machine with a warm Go cache,
of which the kind cluster, the two image builds and the wait for the new sync pods to be `Synced` are most. The 7 Treebinds that only pull add
about a minute; `PULLERS=0 MAX_UNAVAILABLE=1` runs it with the one Treebind alone.

It installs the published chart of the release, with one value of its own, and a Treebind that syncs in both
directions against the ssh remote of `make dev-ssh`, with files on the volume and on the remote, and 7 more that only pull from it
(`PULLERS`). It records the uid of the Treebinds and of the claim, the spec, the sync pods and the tip of the remote, builds the operator
and the agent image from the checkout with ko into the cluster, and runs `helm upgrade --reuse-values` with the chart of the checkout,
those images and `agent.maxUnavailable` set to 2 (`MAX_UNAVAILABLE`). The new agent image is a change of the operator's own, which
replaces the 8 sync pods 2 at a time ([upgrading the operator](agent-status.md#upgrading-the-operator)): 4 rounds, which keeps the
test to a few minutes and still holds a limit above 1. From the upgrade on, a sampler counts every second the Treebinds whose sync pod
is not ready or is ending. After that:

- the Treebind and the claim are the same objects, the spec has every field that it had with the same value (a field that the new CRD
  gives a default may be added), and the value of the release is kept;
- the CRD of the cluster is the CRD of the checkout, and serves every version that objects are stored in;
- the operator runs the images of the checkout, and the sync pod is replaced by one with the new agent image, without a commit that the
  upgrade made on the remote;
- every file is intact on the volume and on the remote, and a file from the pod and a commit from the remote reach the other side, with
  no other commit;
- the status names the new tip of the remote, and the Treebind is `Synced` and `Ready`, within `RESYNC_BOUND` seconds (600 unless set)
  of the upgrade;
- `.treebind` is mode 0700, the sync pod was replaced once, neither it nor the operator has restarted, and the log of the operator has no
  error but the conflict of a status update;
- the Treebinds that only pull are the same objects, each has a new sync pod with the new agent image and is `Synced` at the tip of the
  remote, the sampler never counted more than 2 sync pods being replaced at once, and the operator recorded `SyncPodReplacementStarted`
  for each of the 8 Treebinds and `SyncPodReplacementLate` for none. The log prints when the count changed.

The release is read from the tags of `ghcr.io/treebind/charts/treebind`, which needs no token. The releases up to `0.1.0-beta.1` are
under the owner that the repository had before, so the script takes the address from the version, and while nothing is published under
`treebind` yet, the newest release is `0.1.0-beta.1` (`hack/published-chart.sh`, which `hack/test-published-chart.sh` tests). Set
`FROM_VERSION` to upgrade from another one, for example `make test-upgrade FROM_VERSION=0.0.1-alpha.5`. A failure prints the state
of the cluster, takes away what the test put there and keeps the cluster, as `make test-chart` does; `make cleanup-test-e2e`
deletes it.

A change that this test turns red is a change that a cluster feels when it upgrades. Fix the change, or, when the break is meant (the API
is `v1alpha1`), write what to do in the upgrade notes of the release and adapt the test in the same pull request.

## The conformance suite on kind

`make test-conformance` installs the chart with the images of the checkout on a kind cluster that it creates and deletes, runs
[the storage conformance suite](conformance.md) against the class that kind has, local-path, and asks for every check to pass and for
nothing to be left in the cluster (`hack/test-conformance.sh`). `make test-conformance-nfs` does the same in `ReadWriteMany` on a
cluster of three nodes, against an NFS server that it puts in the cluster (`hack/test-conformance-nfs.sh`, `hack/nfs/`). CI runs the
two as the jobs `conformance` and `conformance-nfs` for a pull request that changes code.

The NFS server is the one of the kernel of the machine, so `make test-conformance-nfs` needs a Linux host with two modules loaded and
enough inotify instances for three nodes. The script stops with the command to run when one is missing:

```sh
sudo modprobe -a nfsd nfsv4
sudo sysctl -w fs.inotify.max_user_instances=512
```

A run that fails keeps the cluster, with the NFS server running. Before `make cleanup-test-e2e`, remove the namespaces of the run if
they are still there (`kubectl get namespace -l treebind.example.org/conformance-run`), and then stop the server with
`kubectl -n nfs delete deployment nfs-server --cascade=foreground`. Both in that order: a mount whose server is gone does not end,
and a node that is removed while the server of the kernel runs in it may not stop. Either way the container of a node can then stay
until the machine restarts.

## The footprint

`make footprint` measures the CPU time and the memory of the sync agent and of the operator, idle and while they sync, and prints
the tables that [the footprint page](footprint.md) quotes. It is the Go test in `test/footprint`, which has the build tag
`footprint`, so `make test` does not build it. It needs no cluster. It needs Linux with cgroup v2, Docker, Git, `ssh-keygen` and
the binary of an OpenSSH server (`sshd`, from the package `openssh-server`; the service does not have to run), and the network
once, for the two base images that `.ko.yaml` pins.

The agent runs in a container of the agent's base image with the binary of the checkout, as the user of the machine, with a
read-only root filesystem, no capabilities, no privilege escalation and a memory limit without swap, as in the sync pod. Its
environment is the one that the operator gives a sync pod (`internal/controller/statefulset.go`) for a Treebind that syncs in both
directions with the defaults of the CRD, and the test calls its probes every 10 seconds and its report every 30 seconds, with a
token that it accepts, as the kubelet and the operator do. Its repository is a bare repository on the machine that an `sshd` of
the user of the test serves on a free port of the loopback, with keys of its own; the container shares the network of the
machine to reach it. Each run starts from a copy of the repository as it was generated, and fails when the first checkout does
not have its files. The operator runs the same way in a container of its own base image, with the arguments of its Deployment,
against an API server and an etcd of envtest that each run starts anew, and the test calls its probes on the periods of its
Deployment. What the processes of a container use is read from its cgroup and from `/proc`, so the rest of the machine does not
count.

| Variable | Default | What it sets |
| :-- | :-- | :-- |
| `FOOTPRINT_RUNS` | `3` | How many times each measurement is made, at least 1. The tables give the median of each figure on its own, the mean of the two in the middle for an even number, and the least and the most |
| `FOOTPRINT_IDLE` | `5m` | How long a phase without changes lasts |
| `FOOTPRINT_FILES` | `100` | How many files the pull changes and the application writes, from 1 to the 100 files of the small repository |
| `FOOTPRINT_AGENT_MEMORY` | `128m` | The memory limit of the agent's container, which also sets how many threads Git takes ([memory](checkout.md#memory)) |
| `FOOTPRINT_OPERATOR_MEMORY` | `128m` | The memory limit of the operator's container |
| `FOOTPRINT_TIMEOUT` | `240m` | The `-timeout` of `go test`, for `make footprint` only |

With the defaults it took 82 minutes on the machine of [the footprint](footprint.md#how-it-was-measured), 75 of them the 15 phases
without changes, which `FOOTPRINT_RUNS` and `FOOTPRINT_IDLE` shorten. The test checks the settings before it measures anything,
and fails at once when they need more time than the timeout of `go test` allows, as a run that the timeout ends leaves things
behind. To run one part, give `go test` a `-run`, such as `-run TestAgent/large` or `-run TestOperator`; `TestOperator` needs
`KUBEBUILDER_ASSETS`, which the target sets. While it measures the large repository, its copies and the volumes of the runs,
which stay until the last run of the repository ends, took up to 992 MiB of the temporary directory, which `TMPDIR` moves. The
`sshd` runs Git through the login shell of the user, so a shell startup file that prints something breaks the Git protocol.

The test removes its containers, its `sshd`, its API servers and its temporary directories when it ends. When it is killed or
reaches its timeout, its `sshd` and the commands that it runs itself end with it, but not what they started: an `sshd` that
serves a connection of the agent and the `git-upload-pack` or `git-receive-pack` that it runs stay until the fetch or the push
ends. Docker keeps its container running, envtest's `kube-apiserver` and `etcd` go on, and its temporary directories stay.
Remove them by hand:

```sh
docker rm -f $(docker ps -aq --filter name=treebind-footprint-)
pgrep -a -f k8s_test_framework_   # envtest's kube-apiserver and etcd: end them with kill and their process IDs
pgrep -a -f 'git-(upload|receive)-pack .*/TestAgent'   # a fetch or a push of the agent that has not ended
ls -d "${TMPDIR:-/tmp}"/Test{Agent,Operator}* "${TMPDIR:-/tmp}"/k8s_test_framework_*   # then remove these directories
```

The 14-day soak, which runs one Treebind for two weeks on a kind cluster and records what happens, has [a page of its own](soak-test.md).

## The documentation site

The pages of `docs/` are also a site, built by [Zensical](https://zensical.org) from `mkdocs.yml`. The pages are read where they are, so
there is no second copy to keep in step. The tools need Python 3.10 or later:

```sh
python3 -m venv .venv-docs && . .venv-docs/bin/activate
pip install --require-hashes -r hack/docs/requirements.txt
make docs-serve
```

Three things to know when you write a page:

- A page is in the menu only if `mkdocs.yml` lists it, under `nav`. `make docs-site` fails and names the page that is missing.
- A link to a file outside `docs/` (the README, the chart, a workflow) is the address of the file on GitHub, because the site does not
  have it. Links between pages are relative, as they are now.
- The list of decision records is made by `hack/docs-adr-index.sh` on each build and is not committed, so a new record needs no
  line anywhere.

The look is in `docs/assets/treebind.css` and the front page is `docs/index.md`. The fonts are in `docs/assets/fonts`, with their licences.

## Make targets

| Target | What it does | Status |
| :-- | :-- | :-- |
| `make test` | Generates code, formats, vets, then runs unit tests and envtest | Available |
| `make test-sha256` | Runs the tests of the agent that use a repository, with repositories that use SHA-256 | Available |
| `make test-drivers` | Runs the tests of the drivers of the bridge (`integrations/`), which need Node.js 22 or later and no cluster | Available |
| `make lint` | golangci-lint (`make lint-config` checks its configuration) | Available |
| `make dev-ssh` | Starts an ssh Git remote in the dev cluster with a deploy key and known hosts, and prints a Treebind for it | Available |
| `make generate manifests` | Regenerates deepcopy code, CRDs, the chart's copy of the CRD, RBAC and [the API reference](api-reference.md) from the Go types | Available |
| `make api-docs` | Writes [the API reference](api-reference.md) from the CRD as it is in `config/crd/bases` ([below](#the-api-reference)) | Available |
| `make docs-site` | Builds the documentation site into `site/` and fails on a broken link or a page that the menu lacks ([below](#the-documentation-site)) | Available |
| `make docs-serve` | Shows the site on http://localhost:8000 and rebuilds it when a page changes | Available |
| `make test-e2e` | End-to-end suite on a kind cluster, created if missing, without the specs that cause a failure, need several nodes or wait for minutes | Available |
| `make test-e2e-failures` | Only the end-to-end specs that cause a failure (label `failure`), on a kind cluster, created if missing | Available |
| `make test-e2e-nodes` | Only the end-to-end specs that need several nodes (label `nodes`), on a kind cluster of three nodes, created if missing ([above](#the-end-to-end-specs-on-three-nodes)) | Available |
| `make test-e2e-long` | Only the end-to-end specs that wait for minutes (label `long`), on a kind cluster, created if missing | Available |
| `make test-chart` | Installs the Helm chart on a kind cluster, created if missing and deleted after, and syncs a Treebind through it (`hack/test-chart.sh`) | Available |
| `make test-quickstart` | Runs the commands of the quickstart and of the worked examples on a kind cluster, created if missing and deleted after, with the chart and images of the checkout, or of the release with `RELEASED=1` (`hack/test-quickstart.sh`) | Available |
| `make test-recipes` | Runs the commands of the recipes, or of the ones in `RECIPES`, on a kind cluster, created if missing and deleted after (`hack/test-recipes.sh`, [above](#the-recipes)) | Available |
| `make test-upgrade` | Installs the newest release (or `FROM_VERSION`) on a kind cluster, created if missing and deleted after, syncs a Treebind, upgrades to the checkout and checks that nothing is lost (`hack/test-upgrade.sh`) | Available |
| `make test-conformance` / `make test-conformance-nfs` | Runs the storage conformance suite on a kind cluster, created if missing and deleted after, against local-path or against an NFS server in the cluster ([above](#the-conformance-suite-on-kind)) | Available |
| `make footprint` | Measures the CPU time and the memory of the sync agent and of the operator, idle and while they sync, without a cluster ([above](#the-footprint)) | Available |
| `make cleanup-test-e2e` | Deletes the kind cluster used by the e2e suite | Available |
| `make install` / `make uninstall` | Installs or removes the CRD in the current cluster | Available |
| `make build` | Builds the operator (`cmd/operator`) and agent (`cmd/agent`) binaries into `bin/` | Available |
| `make run` | Runs the operator from your machine | Available |
| `make docker-build` | Builds the operator image | Available |
| `make dev` | kind cluster, images built and loaded, operator deployed, dev Git remote started | Available |
| `make dev-down` | Deletes the kind cluster used by `make dev` | Available |
| `make check-agent-image` | Builds the agent image with ko and checks that it runs Git and ssh on a read-only root filesystem, as its user and as a random user ID with the passwd file of `AGENT_ARBITRARY_USER_ID`, for which the agent clones over ssh from a throwaway server, and that it names a changed and an unknown host key. It needs network access, to pull `alpine` and install OpenSSH and Git in it | Available |
| `make conformance STORAGE_CLASS=<name>` | Storage conformance suite (`test/conformance`) against a storage class in the cluster of the current kubeconfig, which has the operator installed. It writes `report.json` and `report.md` and exits 0 when the suite ran to the end, whatever the status ([the suite](conformance.md)) | Available |
| `make docs-check` | Link and example check for the docs | Planned |

Run `make lint test` before you push. Run `make generate manifests` after you
change anything under `api/` or the RBAC markers in the controller, then commit
the result, because CI fails on a dirty diff.

The chart's copies of the CRD and of the operator's role are generated from
`config/`; do not edit them by hand. Helm reads every `{{` of a template as the start of an action, so
`hack/sync-chart-crd.sh` writes each `{{` and `}}` of the CRD as a Helm string, and the chart job of CI renders the CRD with Helm and
compares it with the generated CRD. The chart's manager Deployment is written
by hand. `make test` compares it with `config/manager/manager.yaml` and names
the field that differs, so change both when you change one: the arguments, the
probes and ports, the security contexts, the resources, the replica count, the
rolling update strategy and the topology spread. It does the same for the
PodDisruptionBudget and the leader election role. It checks that the chart sets
`AGENT_IMAGE` from `agent.image` and that the default repository is the one in
`config/manager`, and it does not look at the metrics flags. `make test-chart`
installs the chart for real.

### The API reference

[The API reference](api-reference.md) is generated too. `make manifests` writes it with `hack/crd-ref` from the CRD that it has
just generated, so the description of each field is its doc comment in `api/`, and its type, default and validation are what the
API server enforces; `make api-docs` writes only the page, from the CRD as it is. The generator reads the CRD with
`sigs.k8s.io/yaml` and the standard library, and it refuses a keyword of the schema that it does not show, so a new kind of
validation, from a new marker or a newer controller-gen, stops `make manifests` until the generator shows it. A unit test next to
the generator fails when the page is not what the CRD gives, and so does the check of generated files in the lint job. Write the
doc comments of `api/` for the user who reads that page: they are its text, whole.

## Working with Git

- Fork the repository, work on a branch in your fork, and open the pull request
  against `main`.
- Keep your fork current with `git fetch upstream` and `git rebase upstream/main`.
- Sign off every commit with `git commit -s`. To add it to commits you already
  made: `git rebase --signoff upstream/main`.
- Set `user.name` and `user.email` to the identity you want in the project
  history. The sign-off line uses them.

## Troubleshooting

| Symptom | Likely cause |
| :-- | :-- |
| An image cannot be pulled or loaded into kind | Docker is not running, or kind cannot reach the registry. Rerun after `docker info` works. |
| CRD changes do not appear in the cluster | Run `make manifests` and `make install` again, then check `kubectl get crd`. |
| envtest fails to start | The test binaries are missing. `make test` downloads them on first run, so a proxy or offline machine needs them fetched once. |
| e2e leaves clusters behind | Run `make cleanup-test-e2e`, or `kind get clusters` and `kind delete cluster --name <name>`. |
