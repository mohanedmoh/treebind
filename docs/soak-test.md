# The 14-day soak test

Every test of Treebind so far lasts a few minutes. The soak test is a kit to run one bidirectional Treebind for 14 days, on a
kind cluster, with an application that writes to the synced directory all the time and a person who pushes to the repository
every few minutes, and to record what happens. It is plain shell scripts and Kubernetes manifests in `hack/soak`, and this page.
It is a measurement, like [the footprint](footprint.md): it decides nothing, and what a run found goes in the issue
([#294](https://github.com/treebind/treebind/issues/294)).

## What it records

- **Data loss or duplication.** At the end the two writers stop, the Treebind settles, and the script compares the files of the
  claim with the files of the repository: which are only on one side, which differ, and which no longer check themselves
  ([the files](#what-the-writers-write)).
- **Manual fixes.** Whatever a person had to do to keep the sync going. The scripts cannot see it: write it down when you do it.
- **Restarts and their causes.** The restart count of every container and the reason that Kubernetes gives for the last one
  (`OOMKilled`, `Error`, `Completed`), and every pod that was replaced.
- **Memory and CPU** of the operator, the sync pod, the application, the remote writer and the Git remote, and of the node.
- **The size of the Git directory** `.treebind` on the claim over time, the size of the synced directory and of the repository,
  and the number of files.
- **The conditions of the Treebind**, and how long each was in a state that is not the good one.

## What the host needs

A machine with Linux, Docker, [kind](https://kind.sigs.k8s.io), `kubectl`, [Helm](https://helm.sh) (the one of
[the quickstart](quickstart.md#before-you-start)), Git, `bash`, `jq`, `curl` and `ssh-keygen`. The scripts use GNU `timeout`,
`sha256sum` and `stat`. Nothing in them is specific to a cloud: kind makes one node in a container of Docker, and the soak runs
in it. What size the machine has to be is [further down](#how-big-the-host-has-to-be).

The cluster has to reach the internet while it runs, for three things that are pulled when they start. This is the whole list:

- **metrics-server**, which gives the CPU and the memory of the pods. `up.sh` downloads its release manifest from
  `github.com/kubernetes-sigs/metrics-server/releases` and checks it against a SHA-256 that is pinned in the script, which is the
  one that GitHub publishes for that asset. The version is pinned too (`v0.9.1`), and the manifest runs the image
  `registry.k8s.io/metrics-server/metrics-server:v0.9.1`. The script adds `--kubelet-insecure-tls` to its arguments, because the
  kubelet of a kind node has a certificate that metrics-server does not know.
- **OpenSSH and Git for the remote writer** and for the Git remote of the cluster: both pods run `apk add` from the packages
  of Alpine when they start, as [the quickstart](quickstart.md#2-start-a-git-server-in-the-cluster) does for its Git server.
- **The images**, all of them pinned by tag: `alpine:3.22` (the remote writer and the Git remote, the image that
  `config/dev-ssh` uses), `busybox:1.38` (the application and the measurer, the image of the quickstart) and the kind node image
  of the kind that you run.

## Start it

From the root of a checkout, which has the operator and the agent as the code is now:

```sh
hack/soak/up.sh
nohup hack/soak/sample.sh >/dev/null 2>&1 &
```

`up.sh` makes the kind cluster `treebind-soak`, installs metrics-server and the operator, starts the Git remote and the remote
writer, applies the Treebind, waits until it has synced for the first time and then starts the application. It ends by printing
the commands to look at what it made. It refuses to start when the cluster is there already, and says what is wrong with the
settings before it makes anything.

The application starts last on purpose. The sync pod makes the synced directory, with an owner and a mode that the agent can
write. An application that starts first makes the kubelet make the directory as root, and the agent then cannot write to it.

`sample.sh` is the record: it runs until it is killed, appends one line of JSON to `soak-data/samples.jsonl` every minute, and
writes a line to `soak-data/events.log` when something changed between two samples. It keeps no state, so it is safe to kill and
start again, and the gap shows in the log. Everything the scripts write is in `soak-data` of the directory they are run from, or
in `SOAK_DIR`. The scripts keep what they need to know of the run in `soak-data/soak.env`, so the later commands need no settings.
Besides `samples.jsonl`, `events.log` and `soak.env`, `up.sh` writes `setup.txt` and the `kubeconfig` of the cluster,
`compare.sh` writes `compare-<time>.txt` and `remote-writer-<time>.log`, and `logs.sh` writes the directory `pod-logs-<time>`
([the logs of the pods](#the-logs-of-the-pods)).

### Two modes for the operator

`SOAK_MODE=dev` is the default. It builds the operator and the agent image from the checkout with `ko` into the nodes of the
cluster, as `make dev` does ([the dev cluster](development.md#the-dev-cluster)), and installs the chart of the checkout. It needs
Go and `ko`. Use it to try the kit on a machine that has the checkout.

`SOAK_MODE=release TREEBIND_VERSION=x.y.z` installs the published chart, `oci://ghcr.io/treebind/charts/treebind`, at that
version, as [the quickstart](quickstart.md#1-install-the-operator) does, with the images of that release. A release up to
`0.1.0-beta.1` it installs from `oci://ghcr.io/mohanedmoh/charts/treebind`, where that one is. Use it for the run that the issue is
about.

## What the writers write

Two writers make the changes, and each writes under a directory of its own, so that they never change the same file and the sync
meets no conflict. The application writes only under `app/` of the synced directory. The remote writer clones the branch and
writes only under `remote/`, one commit at a time. Conflicts are not part of this soak. They can be a later one.

A change is one of: a new file, a line added to a text file, a text file written again, a file renamed to a new name in another
directory, a file deleted. The kinds are drawn with a pseudo-random sequence that starts from `SOAK_SEED` and the number of the
change, so a run with the same seed and the same files makes the same changes. The number of files of a writer stays between
`SOAK_MIN_FILES` and `SOAK_MAX_FILES`, so the tree does not grow for ever, and the history in Git does.

Every file checks itself. The last 73 bytes are `#sha256:`, the 64 digits of the SHA-256 of every byte before them, and a
newline. A file that was cut, grown or changed anywhere in it is found without a second copy. The text files are lines of words
from a fixed list; the binary files, in `bin/`, are random bytes. The text has no word that a secret scan looks for and no
line that is a token. In the test runs the condition `FilesLeftOut` stayed `False` and the binary files were in the repository. The
scan was on: a file with a made-up access key id was left out, and `FilesLeftOut` said `SecretFound`.

The application keeps its counter in a file of an `emptyDir` that is not synced, and the remote writer finds its counter again
from its clone, so a restart of either goes on from where it was. Each says one line a minute in its log: the counter, the number
of files and the number of errors. An error is a change that failed, or a file that no longer checked itself when the writer
came to change it. The remote writer also counts a push that failed five times in a row: the commit waits for the next change.

The application is a Deployment of one pod with two containers of `busybox:1.38`. The application mounts only the synced
directory, as a real application does, and so never sees `.treebind`. The measurer mounts the whole claim read-only and sleeps:
`du`, `find` and `sha256sum` run in it. Both run as a user that is not root, with the settings that
[Pod Security](pod-security.md#what-the-volume-needs) asks of an application that shares a claim with the sync pod: the
application is user 10001 in group 65532, the group of the agent, with a umask of 0002 and the `fsGroup` 65532, so that it and
the agent can change each other's files, and the measurer is user 65532, because `.treebind` is closed to every other user.

## While it runs

Look at it whenever you like, with the kubeconfig that `up.sh` wrote:

```sh
export KUBECONFIG=$PWD/soak-data/kubeconfig
kubectl -n treebind-soak-app get treebind,pods
kubectl -n treebind-soak-app logs deploy/soak-app -c app --tail=5
kubectl -n treebind-soak-app logs deploy/soak-remote-writer --tail=5
kubectl top pod -A --containers
tail -f soak-data/events.log
```

`hack/soak/compare.sh --now` compares at any time without stopping anything. It warns that the writers are running: a file that
one of them changed a minute ago can be on one side only, and that is no failure of the sync.

Do not delete the claim, and do not stop Docker. If the machine stops, the record has a gap, and `events.log` names it.

That happened in a test of this kit: the record has no sample for 3 hours and 16 minutes, and the cause is not known. The two
operator pods and the sync pod restarted when the record went on, each on a failed liveness probe. Their last state says
`Completed`, and the lines that `events.log` has under the restart say `Liveness probe failed ... context deadline exceeded`.
The Treebind was `Synced` again 47 seconds after the first sample, and the comparison at the end of the test passed. A host that
is short of CPU does the same without stopping: in the ten minutes after, the load average of that eight core host was between
40 and 88, and the operator pods restarted four and five more times. Restarts like these say something about the host, and not
about Treebind, so read the lines under a restart before you count it against the operator.

Run `hack/soak/logs.sh` now and then on a run of weeks: the cluster does not keep the logs for you
([the logs of the pods](#the-logs-of-the-pods)).

## Stop it and compare

```sh
hack/soak/compare.sh
```

It keeps the logs of the pods, stops the writers, waits until the Treebind has settled, and compares the two sides. The
application writer is stopped by a file in its container, `/state/pause`, and not by scaling its Deployment to 0, because the
measurer that reads the claim is in the same pod. The remote writer is scaled to 0.

It runs `logs.sh` first, because the scale deletes the pod of the remote writer and its log with it. If `logs.sh` fails, for
example because there is no `docker`, the script prints a `WARNING:` and goes on with the comparison. It also follows the log of
the remote writer into `soak-data/remote-writer-<time>.log` until that pod ends, and takes the last line of the writer from the
file. `compare.sh --now` does neither: it stops nothing.

**Settled** means that the head of the branch in the repository, the head of the checkout on the claim (the loose file
`.treebind/git/refs/heads/<branch>`), `status.lastSyncedCommit`, the condition `Synced` and the number of files of the claim did
not change for three intervals of the Treebind, and that the three heads are one commit and `Synced` is `True`. The report of the
agent, which has the exact state of its scan and its pushes, can be read only with a token of the operator, so the script does
not use it. A Treebind that cannot settle, for example one that the limit of commits in an hour holds back, makes the script wait
for `SOAK_SETTLE_TIMEOUT` (15 minutes), say so, and compare what is there.

The comparison builds a list of `path` and SHA-256 for each side: the claim with `find` and `sha256sum` in the measurer, over
the synced directory, and the repository from the head of the branch, with `git archive` in the pod of the Git remote or with a
shallow clone on the host. Then it prints:

- the files only on the claim, the files only in the repository, and the files that differ;
- the files of `app/` and `remote/` that fail their own checksum, on each side;
- the number of files, the number of commits on the branch and how many are by the agent and by the remote writer, and the last
  line of each writer.

It exits 0 only when all five lists are empty, and saves what it printed in `soak-data/compare-<time>.txt`. The writers stay
stopped, and the script prints the two commands that start them again.

### The logs of the pods

`kubectl logs` shows the newest file of the log of a container. The kubelet rotates that log when it is 10 MiB and keeps only a
few of the rotated files, so after days `kubectl logs` shows hours: after 9 days it showed 4 hours of the log of the sync agent. And
the log of a pod is deleted with the pod, and every log with the cluster. `hack/soak/logs.sh` keeps them:

```sh
hack/soak/logs.sh
```

It lists the nodes of the cluster with `kind get nodes`, copies `/var/log/pods` out of each with `docker cp` into
`soak-data/pod-logs-<time>/<node>/`, and prints the path and the size of each node's copy. The `<time>` is UTC, as
`20261220T150405Z`. The directory of a pod there has the rotated files (`0.log.<time>`, and `0.log.<time>.gz` for the older ones,
which the kubelet compresses) beside the newest, `0.log`, for each container. Beside the nodes it writes three small files with what
`kubectl` says of the cluster: `treebind.yaml` (the Treebind objects), `pods.json` (the pods of every namespace) and `events.txt`
(the events). It reads no Secret. A node that cannot be copied is reported, the others are still copied, and the script exits 1 at
the end and names what it did not keep. It also exits 1, with a line that says why, when `docker` or the cluster is not there.

`logs.sh` keeps the logs as they are when it runs, so a second run makes a second directory. `compare.sh` runs it before it
stops the writers, and `down.sh` prints a line, when `soak-data` has no `pod-logs-<time>`, that the logs go with the cluster.

It needs Docker, as kind does here. With kind on another runtime, copy `/var/log/pods` out of the node by hand, with the `cp` of
that runtime, into a directory of `soak-data`. `treebind.yaml` has the address of the repository, `pods.json` has it in the
environment of the remote writer's pod, and the logs of the agent and of the remote writer name it as well, in the copies of
`/var/log/pods` and in `remote-writer-<time>.log`: read them before you attach any of them to an issue.

## Read the report

```sh
hack/soak/report.sh > report.md
```

`report.sh` reads the record and prints Markdown for the issue, with `jq`, `awk` and `sort` only, and no cluster:

- the period, the number of samples and the gaps of the record;
- the result of each comparison;
- the restarts of each container, with the reason and the exit code that the cluster gave, and the pods that were replaced;
- for the memory and the CPU of each container, of the node and of the node's container in Docker: the first sample, the median,
  the 95th percentile and the maximum, and the median of the first and of the last tenth of the samples. A median of the last
  tenth that is far above the median of the first is what a leak looks like;
- the size of `.treebind` at the start and at the end, and its growth in a day, with the size of the synced directory, the
  number of files and the size of the repository;
- every condition of the Treebind that was in a state that is not its good one, and for how long.

It ends with an empty section for the manual fixes. `events.log` is the record of what changed between two samples: a restart
count that went up, a pod that was made again, a condition that changed. Under a restart or a replaced pod it says what Kubernetes
said of that pod: the last events, such as a failed liveness probe. A pod that a person deleted looks like any other replaced pod,
so write down what you do to the cluster.

## A repository on a Git host

The run that the issue asks for uses a private repository on a Git host, and not the Git remote of the cluster. With
`SOAK_REMOTE=github`, `up.sh` makes no remote in the cluster and no claim for one, and the Treebind and the remote writer use
the repository as it is.

```sh
SOAK_REMOTE=github \
SOAK_REPO_URL=ssh://git@github.com/<owner>/<repo>.git \
SOAK_BRANCH=soak-20261215 \
SOAK_DEPLOY_KEY=$HOME/.ssh/soak-deploy-key \
SOAK_KNOWN_HOSTS=$HOME/.ssh/soak-known-hosts \
SOAK_MODE=release TREEBIND_VERSION=x.y.z \
hack/soak/up.sh
```

What each needs:

- **`SOAK_REPO_URL`** is the address with its scheme, `ssh://git@github.com/<owner>/<repo>.git`. The short form
  `git@github.com:<owner>/<repo>.git` is refused by the CRD, and by the script before it makes anything.
- **`SOAK_DEPLOY_KEY`** is the file of a private key on the host, not readable by others (`chmod 600`). Make a key for this run
  only, and add its public half to the repository as a deploy key with **Allow write access**: the Treebind and the remote
  writer push with it. The script makes a Secret from the file in the namespace of the Treebind. The key is then in the cluster,
  which is on the host, so it is as safe as the host is: keep the host to yourself, and remove the deploy key from the
  repository when the run is over ([below](#when-the-run-is-over)).
- **`SOAK_KNOWN_HOSTS`** is the file of known hosts that has the keys of the Git host. The script requires it and never asks the
  host for its keys, because a key that the connection itself offers proves nothing. Get the keys from where the host publishes
  them, as [host keys](host-keys.md#rotate-a-host-key) says, and compare the fingerprints. The script makes a ConfigMap from the
  file.
- **`SOAK_BRANCH`** is a branch that exists already and has at least one commit, and it is `soak` when unset. A Treebind on a
  branch that is not there says `BranchNotFound`, and the remote writer of this mode does not make branches. Make it as a person
  does, from a clone of the repository, as an orphan branch with one commit, so that it has none of the history of the other
  branches:

  ```sh
  git clone --no-checkout git@github.com:<owner>/<repo>.git soak-branch
  cd soak-branch
  git switch --orphan soak-20261215
  echo "Branch of the soak test of Treebind" > README.md
  git add README.md
  git commit -m "Start of the soak test"
  git push origin soak-20261215
  ```

  That file is on the claim and in the repository for the whole run, and the comparison counts it with the others. It is not a
  file of the writers, so it is not held to a checksum.

**Use a new branch name for each run.** The first checkout fetches the whole history of the branch, and a branch that an earlier
run used has two weeks of it. A new name starts the history again.

Before it makes the cluster, `up.sh` runs `git ls-remote` with the key and with the known hosts file, and nothing else: the key
alone (`IdentitiesOnly=yes`), the file alone (`UserKnownHostsFile` and no global one), and `StrictHostKeyChecking=yes`. It
refuses to start unless that shows the branch. A setting that is not given, a key that others can read and a branch that is not
there each get a line of their own. When `git ls-remote` fails, the script prints the error of ssh and what to look for: a deploy
key that is not added to the repository, a known hosts file that has no key for the host, a wrong address. That check proves
that the key can read the branch. It cannot prove that the key can write: if the deploy key has no write access, the first push
of the remote writer fails, and its log and `errors` say so.

`compare.sh` reads the repository side with a shallow clone of the branch on the host, by the same ssh and the same files, into a
temporary directory that it deletes, and counts the commits with a clone of the history without its files. `sample.sh` leaves out
what it reads from the Git remote of the cluster, so the host is asked nothing while the soak runs, except by the Treebind and
the remote writer.

### When the run is over

Remove the deploy key from the repository, delete the branch, delete the key file on the host, and run `hack/soak/down.sh`, which
deletes the cluster and with it the Secret and the logs of the pods. If you have not run `compare.sh` without `--now` or
`hack/soak/logs.sh`, run one of them first ([the logs of the pods](#the-logs-of-the-pods)).

## Settings

Every setting is an environment variable. A script that finds `soak-data/soak.env` takes the settings that say which cluster and
which repository the run has from it, for what the environment does not set.

| Variable | Default | What it sets |
| :-- | :-- | :-- |
| `SOAK_CLUSTER` | `treebind-soak` | The kind cluster. `down.sh` deletes only a cluster named `treebind-soak` or `treebind-soak-<something>` |
| `SOAK_DIR` | `./soak-data` | Where the record, the reports, the logs of the pods, the kubeconfig of the cluster and the settings are |
| `SOAK_NAMESPACE` | `treebind-soak-app` | The namespace of the Treebind, the claim, the application and the remote writer |
| `SOAK_SUBPATH` | `soak` | The directory of the claim that the Treebind syncs, and the application mounts |
| `SOAK_MODE` | `dev` | `dev` builds the images from the checkout, `release` installs the published chart |
| `TREEBIND_VERSION` | none | The version of the release, such as `0.0.1-alpha.7`, for `SOAK_MODE=release` |
| `SOAK_REMOTE` | `local` | `local` is a Git remote in the cluster, `github` a repository on a host outside it ([below](#a-repository-on-a-git-host)) |
| `SOAK_REMOTE_NAMESPACE` | `treebind-soak-remote` | The namespace of the Git remote of the cluster, for `SOAK_REMOTE=local` |
| `SOAK_BRANCH` | `main`, `soak` for `github` | The branch |
| `SOAK_REPO_URL`, `SOAK_DEPLOY_KEY`, `SOAK_KNOWN_HOSTS` | none | For `SOAK_REMOTE=github` ([below](#a-repository-on-a-git-host)) |
| `SOAK_CLAIM_SIZE` | `2Gi` | The size that the claim asks for. kind's `local-path` does not hold the claim to it |
| `SOAK_REMOTE_SIZE` | `4Gi` | The claim of the Git remote of the cluster |
| `SOAK_MAX_COMMITS_PER_HOUR` | unset | `spec.commit.maxPerHour` of the Treebind. Unset leaves the default of the CRD, which is 60 |
| `SOAK_METRICS_SERVER_VERSION`, `SOAK_METRICS_SERVER_SHA256` | `v0.9.1` and its SHA-256 | The release of metrics-server. A version other than the pinned one needs the SHA-256 of its `components.yaml` |
| `SOAK_READY_TIMEOUT` | `900` | Seconds that `up.sh` waits for the first sync |
| `SOAK_SEED` | `1` | The seed of the choices of the writers |
| `SOAK_MIN_FILES` | `200` | The least files that each writer has: below it, the writer only creates |
| `SOAK_MAX_FILES` | `2000` | The most files that each writer has: at it, a creation becomes a deletion |
| `SOAK_MAX_KIB` | `16` | The largest size of a file in KiB; a file is 1 KiB to this |
| `SOAK_BINARY_ONE_IN` | `20` | One new file in this many is binary |
| `SOAK_APP_INTERVAL` | `120` | Seconds between two changes of the application |
| `SOAK_APP_BURST_EVERY` | `900` | Seconds between two bursts of the application, of 1 to 20 changes one after the other. 0 for none |
| `SOAK_REMOTE_INTERVAL` | `180` | Seconds between two commits of the remote writer |
| `SOAK_REMOTE_BURST_EVERY` | `900` | Seconds between two bursts of the remote writer, of 1 to 20 changes in one commit. 0 for none |
| `SOAK_HEARTBEAT` | `60` | Seconds between two lines in the log of a writer |
| `SOAK_SAMPLE_INTERVAL` | `60` | Seconds between two samples |
| `SOAK_SETTLE_TIMEOUT` | `900` | Seconds that `compare.sh` waits for the Treebind to settle |
| `SOAK_SETTLE_POLL` | `5` | Seconds between two looks of `compare.sh` |
| `KUBECTL`, `KIND`, `HELM`, `KO` | `kubectl`, `kind`, `helm`, `bin/ko` | The programs. Without `HELM` and a `helm` on the `PATH`, the Helm that `hack/pinned-helm.sh` pins is downloaded |

A fast run to try the kit takes the intervals down: `SOAK_APP_INTERVAL=2 SOAK_REMOTE_INTERVAL=15 SOAK_SAMPLE_INTERVAL=10`. It makes
far more than 60 commits an hour, which is the limit of the CRD, so add `SOAK_MAX_COMMITS_PER_HOUR=10000` to it, or the Treebind
stops committing at the limit and says `TooManyCommits`.

## What the defaults make

The Treebind is the one of the CRD with only the repository, the volume and the direction set: `spec.sync.interval` is 30
seconds, `settleTime` is 5 seconds, and `commit.maxPerHour` is 60. The application makes one change every 120 seconds
(`SOAK_APP_INTERVAL`) and the remote writer one commit every 180 seconds (`SOAK_REMOTE_INTERVAL`). Every 900 seconds, a burst of
1 to 20 changes takes the place of one change, for each of them. So the application makes 30 changes an hour and the remote writer
20 commits an hour. The agent commits what the application changed once it is quiet, and pushes each commit.

This was measured with `SOAK_REMOTE=github`, pointed at a throwaway sshd in a Docker container on the same host, so that the log
of the Git host could be counted. The host stalled for 12 minutes in the run and was short of CPU for most of an hour, so the
numbers are from windows in which it ran. The first is 19.9 minutes, from 20:31:01 to 20:50:55, and the commits are those that the
branch of the Git host has from it:

| What | In 19.9 minutes | An hour | In 14 days |
| :-- | --: | --: | --: |
| Commits on the branch | 17 | 51 | about 17000 |
| of them by the agent | 11 | 33 | about 11100 |
| of them by the remote writer | 6 | 18 | about 6000 |
| Connections that the Git host accepted (its sshd log) | 73 | 220 | about 74000 |

A second count, over the 33.4 minutes in which the writers ran and the host did not stall (one window of 4.7 minutes and one of
28.7), has 28 commits: 50 an hour, of them 29 an hour by the agent and 22 by the remote writer. So the defaults make about 50 commits an hour on the
Git host, and the agent pushes each of its commits on its own, so about 50 pushes: one every 70 seconds. The 220 connections an
hour are all of the fetches, pushes and `ls-remote` calls of the agent and of the remote writer. The 33 commits an hour of the agent are
under the limit of 60, and `TooManyCommits` did not come up. The first hour has 20 commits more than the others, 10 of the agent and
10 of the remote writer, for the 200 files that each writer makes at the start. These are the counts of short windows, and not a
rate watched for days: a run of 14 days says what they are.

An application that changes a file every 10 seconds asks for far more than 60 commits an hour, and the limit of the CRD then
holds the Treebind back. That was run once, after the run at the defaults, with `SOAK_APP_INTERVAL=10` and the limit left at 60. On
that slow host the application made about 5 changes a minute. Ten minutes later, with the commits of the half hour before it, the
agent had made 60 commits in the hour, and `Synced` was `False` with the reason `TooManyCommits`. The log of the sync pod said: "the
agent made 60 commits in the last hour and its limit is 60 (spec.commit.maxPerHour), so no commit is made until enough of them are
more than an hour old; the changes stay on the volume". `compare.sh` with `SOAK_SETTLE_TIMEOUT=60` then said `NOT SETTLED` and
listed 11 files only on the claim, 8 only in the repository and 10 that differ, which were the changes that were held back.
`Synced` was `True` again seven minutes later, when the oldest commits of the hour were more than an hour old. That is why the
default interval of the application is 120 seconds: a Treebind that is held back for most of the run says little about the rest.
To run a busier application, raise `SOAK_MAX_COMMITS_PER_HOUR` with it.

### What the repository and `.treebind` grow by

In the same window of 19.9 minutes, with 17 commits, the repository on the Git host (a bare repository whose objects are loose)
grew from 5908 to 6764 KiB: 856 KiB, which is 50 KiB for each commit. `.treebind` on the claim grew from 4488 to 5372 KiB: 884 KiB,
which is 52 KiB for each commit. The synced directory grew by 60 KiB, because the number of files is held between its limits.
These are sizes on disk, from `du -sk`, which counts blocks of 4 KiB. A commit makes about 12 loose objects on average, 198 in these
17 commits: the blobs of the files that it changed, a tree for each directory above them, and the commit. Each takes a block. In both
runs the number of loose objects only went up with the commits: nothing repacked them, because the agent packs its Git directory
only at about 6700 loose objects or 50 packs ([ADR 0043](adr/0043-the-agent-packs-the-objects-of-its-git-directory-with-a-repack-under-the-writer-lock.md)),
and 17 commits make 198. A fast run, with an application change every 2 seconds and 237 commits, grew `.treebind` by 20520 KiB:
87 KiB for each commit, which is at most 5130 loose objects, also under the 6700.

At about 1200 commits a day (50 an hour):

| What | Arithmetic | A day | 14 days |
| :-- | :-- | --: | --: |
| The repository, as loose objects | 1200 x 50 KiB | about 59 MiB | about 820 MiB |
| `.treebind` on the claim, as loose objects, without the maintenance | 1200 x 52 KiB | about 61 MiB | about 850 MiB |
| `.treebind` on the claim, measured with the maintenance, over 9.3 days | 7361 KiB x 14 | 7.2 MiB | about 100 MiB |

A Git host keeps its objects packed, and a packed object takes no more than the loose one, which `du` rounds up to a block. So 820 MiB
is a ceiling for the repository after 14 days at the defaults, and it is under 1 GB. One packed size was measured: after `git gc`,
a copy of the branch with 49 commits and 415 files, which are 3.6 MB of text and binary files, was 1200 KiB. Most of that is the files
that are there at the end, and what each commit adds to a packed repository was not measured.

The second row is what `.treebind` takes without the maintenance, and it is not the figure to plan the claim for: the agent has
packed its Git directory since #289 ([ADR 0043](adr/0043-the-agent-packs-the-objects-of-its-git-directory-with-a-repack-under-the-writer-lock.md)).
After a pull it runs `git repack` when there are about 6700 loose objects, which puts them in a pack, and when there are 50 packs, which
puts every pack in one ([the Git directory](git-directory.md#room-on-the-claim) says how). The third row is the measured figure, and
the one to plan for. It is from the soak of v0.0.1-alpha.8, 9.3 days with the defaults against a private repository on github.com, at
about 1240 commits a day: 11538 commits on the branch, 7180 of them the agent's, with 4000 files of 1 to 16 KiB, one new file in twenty
binary. `.treebind` on the claim was 69556 KiB (67.9 MiB) at the end and 83876 KiB (81.9 MiB) at most, and it grew 7361 KiB (7.2 MiB)
a day from the first sample to the last. The size is not a straight line: it goes up with the loose objects and falls when the
maintenance packs them, which it did 13 times, one every 17 hours. The maximum was read two minutes before the last of these, and the
last sample about six hours after it. At the end the Git directory held 15 packs (46.6 MiB) and 2787 loose objects (11.2 MiB).

The repack of every pack has not run yet: it comes at 50 packs, about the 30th day at this rate. A `git gc` on a copy of the Git
directory at the end, which is not what the agent runs but puts the objects in one pack too, gave 1 pack and 50304 KiB (49.1 MiB) from
69508 KiB (67.9 MiB). That is about what that repack will take back: about a quarter. At the rate of 9.3 days, 14 days is about 100 MiB.
The 14 days were not run to the end: the soak was stopped at 9.3 days, so that is the rate carried on, and what `.treebind` does after
the repack of every pack was not seen. The default claim asks for 2 Gi, which holds it, and the `local-path` of kind does not hold a
claim to its size. The files that each writer keeps are 200 to 2000, from 1 to 16 KiB and about 8.5 KiB on average, which is 2 to 17 MB
for each writer.

## How big the host has to be

Three runs have numbers, on a host of 8 CPUs and 7.7 GiB of memory, with kind v0.33.0, the node image of Kubernetes v1.37.0 and
`SOAK_MODE=dev`. The kit was not run on a machine of 2 or 4 GiB. The first two are not clean: the host stalled in both, and the
operator pods restarted on lost leader elections while it did. The third repeated the fast settings on a quiet host.

**The fast run** is an application change every 2 seconds, a remote commit every 15 seconds and 10000 commits an hour allowed, with
the Git remote of the cluster: far more work than the defaults. It had a sample every 10 seconds, and 206 of them have the node. Six
readings were taken two minutes apart, from 13 to 23 minutes after the host had run again, of the node container in Docker, of the
node by metrics-server and of the memory of all the containers that `kubectl top pod -A --containers` lists (17 of them, those of
kube-system too):

| Time | `docker stats` | `kubectl top node` memory and CPU | Sum of `kubectl top pod -A` |
| :-- | --: | --: | --: |
| 19:33:13 | 1.216 GiB | 1255 Mi, 1564 m | 612 Mi |
| 19:35:15 | 1.193 GiB | 1221 Mi, 1468 m | 609 Mi |
| 19:37:17 | 1.206 GiB | 1235 Mi, 1984 m | 624 Mi |
| 19:39:18 | 1.218 GiB | 1249 Mi, 1048 m | 635 Mi |
| 19:41:20 | 1.230 GiB | 1264 Mi, 1269 m | 645 Mi |
| 19:43:21 | 1.236 GiB | 1265 Mi, 1215 m | 653 Mi |

Over all the samples of that run the node container had a median of 1227 MiB, a 95th percentile of 1263 MiB and a maximum of
1271 MiB, and the node used a median of 1090 millicores, a 95th percentile of 2618 and a maximum of 5121.

**The fast run again**, with the same settings and the same 17 containers, on a host whose load average stayed between 0.2 and 1.1
while the readings were taken, from 15 to 25 minutes after the start, and with nothing restarted but the pods that were deleted on
purpose:

| Time | `docker stats` | `kubectl top node` memory and CPU | Sum of `kubectl top pod -A` |
| :-- | --: | --: | --: |
| 11:21:04 | 1.257 GiB | 1290 Mi, 220 m | 633 Mi |
| 11:23:05 | 1.261 GiB | 1297 Mi, 511 m | 644 Mi |
| 11:25:07 | 1.270 GiB | 1303 Mi, 277 m | 655 Mi |
| 11:27:08 | 1.276 GiB | 1306 Mi, 252 m | 663 Mi |
| 11:29:09 | 1.282 GiB | 1313 Mi, 312 m | 671 Mi |
| 11:31:10 | 1.285 GiB | 1319 Mi, 228 m | 679 Mi |

Over its 200 samples the node container had a median of 1284 MiB, a 95th percentile of 1315 MiB and a maximum of 1321 MiB, and the
node used a median of 255 millicores, a 95th percentile of 636 and a maximum of 1761. The same work used about a quarter of the CPU
that it used on the loaded host of the first run.

**The default run** is the one of [the section above](#what-the-defaults-make): the Git host is outside the cluster, so there is
no Git remote in it. Over its 86 samples the node container had a median of 1187 MiB, a 95th percentile of 1270 MiB and a maximum of
1284 MiB, and the node used a median of 670 millicores. Its 95th percentile, 4927 millicores, is a few samples taken as the host came
out of a stall. The medians of the containers of the soak were: the sync agent 21 MiB and 7 millicores, the remote writer 17 MiB, the
two operators 10 and 12.5 MiB, and the application 4 MiB.

The memory is the working set that the kubelet reports, which has the cache of the files in it. In these runs, which held about 40,
35 and 33 minutes of work, some of it went up. The median of the node container went from 1071 MiB in the first tenth of the samples
of the default run to 1195 in the last, from 1124 to 1181 in the fast run and from 1218 to 1285 when it was run again. In the fast
run the median of the sync agent went from 25 to 37 MiB and that of the remote writer from 15 to 25; run again, the agent went from
17 to 52 MiB, the remote writer from 13 to 35 and the Git remote from 10 to 34. In the default run the agent's median did not go up
(22.5 and 20.8 MiB) and the writer's did (12.9 and 18.2). The operators and the application stayed where they were. The
repositories grew while this happened, so a short run cannot say whether it levels off. The 14 days can, and the report has these
columns for it.

What the numbers say:

- **Memory.** The node container is 1.2 to 1.3 GiB, and the pods are about half of that: 0.6 to 0.7 GiB in 17 containers, of which
  the API server is the largest, with 266 to 322 MiB. The rest is the kubelet, containerd and the cache of the kernel in the node. On
  the host, `dockerd` was 56 to 65 MiB and `containerd` 91 to 153 MiB. **4 GiB** leaves room for all of that and for the operating
  system. **2 GiB** leaves about 0.7 GiB for the operating system and Docker, which was not tried.
- **CPU.** The median is 0.7 core at the defaults and 1.1 at the fast settings on a loaded host, and 0.26 core at the fast settings
  on a quiet one. The 95th percentile of the first fast run is 2.6 cores, and a peak was 5, in the first minutes and after a stall
  of the host; on the quiet host they were 0.64 and 1.8. **2 vCPU** covers the medians. A host with less CPU than the node
  needs shows it as restarts of the operator with `leader election lost` in its log, and as a node that metrics-server cannot read.
  That happened here, with other work on the host: its load average was between 20 and 190 for most of an hour.
- **Disk.** The node image is 941 MB. Inside the node the images and the containers took 1.4 GB, and etcd 126 MB. The claim is about
  0.15 GB more after 14 days: about 100 MiB of `.treebind` ([above](#what-the-repository-and-treebind-grow-by)) and 48 MiB of the
  files that it syncs, at 4000 files. The Git remote of the cluster, with `SOAK_REMOTE=local`, is about 0.8 GB. That is 2.6 GB in
  all, or 3.4 GB with the local remote, so **10 GiB** of free disk is enough.
- **Time to start.** `up.sh` took 425 seconds in the fast run, 315 in the default run and 232 when the fast run was repeated, most of
  it the build of the images and the pulls. With `SOAK_MODE=release` there is no build.

## What it does not cover

- **Conflicts.** The writers change disjoint paths on purpose. A soak of conflicts, with the policies of
  [conflicts](conflicts.md), can be a later one.
- **Many Treebinds.** It runs one. How the operator behaves with many is in [the footprint](footprint.md).
- **Node loss, a drain and a move of the application.** There is one node. [Node loss and drain](node-loss-and-drain.md) says
  what is tested elsewhere.
- **A real volume driver.** kind uses `local-path`, which is a directory of the node. It ignores `fsGroup`, does not hold a claim
  to its size and has no snapshot or network between the pod and the data. [Storage support](storage-support.md) says which
  storage is tested.
- **A real cluster.** kind runs the node in a container of Docker on one machine. The CPU and the memory of the node are the
  machine's, the network is Docker's and the clock is the machine's.
- **The Git host.** With `SOAK_REMOTE=local` the remote is a throwaway sshd in the cluster. A real host adds rate limits, hooks
  and downtime that the soak does not make.
