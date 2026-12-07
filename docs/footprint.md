# The footprint of the sync agent and the operator

Every Treebind has a sync pod of its own, so what one agent uses is used again for every Treebind of the cluster. This page gives
what the agent and the operator used when they were measured, how they were measured and what was not measured, so that the
resources of the sync pod and of the operator can follow from numbers. The numbers are measurements of one commit on one
machine, and not limits or promises. `make footprint` measures them again ([how to run it](development.md#the-footprint)), and a
change that changes them should change this page.

## The sync agent

A Treebind that syncs in both directions, with the defaults of the CRD, against two generated repositories of text files:

| Repository | Files | Bytes of the files | Directories | Commits | Objects | Pack |
| :-- | --: | --: | --: | --: | --: | --: |
| Small | 100 | 0.4 MiB | 5 | 11 | 266 | 0.3 MiB |
| Large | 20,000 | 97.6 MiB | 200 | 11 | 23,500 | 67.8 MiB |

Each file is random text in lines of 64 characters, of 2 to 6 KiB in the small repository and of 2.5 to 7.5 KiB in the large one.
The first commit adds the files, and each of the 10 after it edits one line in 10 files (small) or in 200 files (large). The
phases are [below](#the-agent-in-a-container). In each cell, the middle of 3 runs, and the least and the most of them:

**Small repository**

| Phase | Time (s) | CPU (s) | of it the agent (s) | Mean CPU (millicores) | Peak anonymous (MiB) | Peak working set (MiB) | Peak RSS, all processes (MiB) | Mean RSS of the agent (MiB) |
| :-- | --: | --: | --: | --: | --: | --: | --: | --: |
| First checkout | 0.6 (0.5–0.7) | 0.28 (0.22–0.32) | 0.10 (0.08–0.10) | 475 (435–480) | 11.8 (9.0–11.9) | 13.8 (10.5–14.4) | 36.1 (26.5–36.6) | 9.6 (9.3–9.6) |
| Idle, 5 minutes | 300 | 0.87 (0.86–0.92) | 0.36 (0.36–0.36) | 2.9 (2.9–3.1) | 14.0 (14.0–14.1) | 17.2 (16.2–18.6) | 38.8 (38.7–39.1) | 19.1 (18.9–19.1) |
| Pull of a commit that edits 100 files | 26.7 (18.4–31.6) | 0.30 (0.25–0.31) | 0.09 (0.08–0.10) | 11.1 (9.9–13.6) | 14.1 (13.8–14.1) | 17.2 (16.3–18.6) | 38.7 (32.9–38.8) | 19.4 (19.3–19.5) |
| Commit and push of 100 new files | 12.2 (12.2–12.3) | 0.62 (0.60–0.64) | 0.20 (0.19–0.20) | 51.0 (49.6–52.1) | 15.9 (15.8–15.9) | 20.6 (19.3–21.8) | 41.1 (40.0–41.2) | 20.1 (19.8–20.1) |

**Large repository**

| Phase | Time (s) | CPU (s) | of it the agent (s) | Mean CPU (millicores) | Peak anonymous (MiB) | Peak working set (MiB) | Peak RSS, all processes (MiB) | Mean RSS of the agent (MiB) |
| :-- | --: | --: | --: | --: | --: | --: | --: | --: |
| First checkout | 7.2 (5.9–7.3) | 7.50 (6.21–7.70) | 0.44 (0.40–0.46) | 1,058 (1,021–1,071) | 13.2 (13.2–16.6) | 74.8 (67.7–76.1) | 83.1 (77.8–83.4) | 10.7 (10.2–10.8) |
| Idle, 5 minutes | 300 | 4.55 (3.87–4.82) | 0.59 (0.58–0.60) | 15.2 (12.9–16.1) | 17.4 (17.4–17.7) | 99.7 (90.9–100.2) | 37.9 (35.6–40.9) | 18.3 (17.2–20.1) |
| Pull of a commit that edits 100 files | 24.4 (6.5–31.4) | 1.23 (1.12–1.32) | 0.12 (0.08–0.12) | 54 (39–172) | 20.2 (20.1–20.3) | 97.9 (92.9–103.4) | 39.3 (39.3–41.8) | 18.9 (17.2–20.4) |
| Commit and push of 100 new files | 10.9 (10.9–11.0) | 1.51 (1.45–1.75) | 0.16 (0.16–0.21) | 139 (134–159) | 18.6 (18.4–18.8) | 96.9 (91.3–99.2) | 40.3 (37.2–42.5) | 20.0 (17.2–20.7) |

The agent's own process held at most 20.5 MiB (20.0–20.6) over a run with the small repository and 20.1 MiB (18.0–21.3) with the
large one (`VmHWM`).

What they show:

- **The agent's process is about 20 MiB, whatever the repository.** Its resident memory was 17 to 21 MiB once the checkout was
  made, in every phase and with both repositories.
- **Git and ssh use most of the CPU, and the files of the repository decide how much.** Idle, the container used 2.9 millicores
  with 100 files and 15.2 with 20,000: 0.87 and 4.55 CPU-seconds in the 5 minutes, of which the agent's own process used 0.36 and
  0.59. The rest is the Git and ssh processes of the pulls and of the scans, which each come every 30 seconds.
- **The memory that the kernel cannot take back stayed at 9 to 21 MiB.** The anonymous memory of the container, the agent and
  Git together, was at most 21 MiB in every phase, the first checkout of the large repository included. The resident memory of
  all processes added up is about twice that and more, because it also counts the pages of the binaries that the processes run,
  and a page that several of them share once for each.
- **A large checkout fills the working set with what the kernel caches.** With the large repository the working set was 91 to
  103 MiB at its peak in each phase after the first checkout, against a limit of 128 MiB. In one more run, read while the agent
  was idle, it was 87 MiB: 13 MiB of anonymous memory, 41 MiB of page cache that the kernel counted as active, because it was
  read more than once, and 32 MiB of kernel memory that it can reclaim (`slab_reclaimable`), where it caches, among other
  things, the names and the inodes of the files. The cgroup held 124 MiB of its 128, with 36 MiB of inactive page cache that the
  working set leaves out. The kernel takes this memory back when the container needs it, so it did not make the agent fail, but
  it is what `kubectl top` and the kubelet count as the memory of the sync pod.
- **A sync takes a short burst of CPU.** The first checkout of the large repository took a little more than one processor for
  about 7 seconds. A pull of 100 edited files took 0.3 CPU-seconds with the small repository and 1.2 with the large one, and a
  commit and a push of 100 new files 0.6 and 1.5, each counting the idle work of the phase too. The sync pod has no CPU limit, so
  a burst uses what the node has free; the time of the pull is mostly the wait for the next pull, up to 30 seconds.

## The operator

The operator with no Treebind, with 10 and with 100, under envtest, where no sync pod ever runs
([how](#the-operator-under-envtest)). In each cell, the middle of 3 runs, and the least and the most of them:

| Treebinds | Phase | Time (s) | CPU (s) | Mean CPU (millicores) | Peak anonymous (MiB) | Peak working set (MiB) | Peak RSS (MiB) | Mean RSS (MiB) |
| --: | :-- | --: | --: | --: | --: | --: | --: | --: |
| 0 | Start | 1.3 (1.2–1.3) | 0.21 (0.21–0.21) | 162 (155–167) | 10.2 (10.1–10.4) | 11.2 (11.1–11.3) | 43.7 (43.1–43.8) | 40.0 (39.5–40.9) |
| 0 | Idle, 5 minutes | 300 | 0.92 (0.73–0.97) | 3.1 (2.4–3.2) | 11.3 (11.3–11.3) | 12.3 (12.3–12.4) | 45.1 (44.6–46.1) | 44.6 (44.4–45.1) |
| 10 | Start | 1.0 (1.0–1.1) | 0.41 (0.38–0.45) | 395 (357–428) | 13.8 (13.6–14.1) | 14.8 (14.7–15.1) | 48.9 (48.4–49.7) | 42.6 (41.3–42.9) |
| 10 | Idle, 5 minutes | 300 | 1.47 (1.34–1.48) | 4.9 (4.5–4.9) | 16.3 (16.2–16.6) | 17.5 (17.2–17.8) | 52.3 (51.0–52.4) | 51.2 (50.3–51.6) |
| 100 | Start | 5.4 (5.2–8.6) | 1.80 (1.75–3.31) | 339 (332–385) | 20.0 (19.3–22.1) | 21.1 (20.2–23.1) | 55.8 (55.0–58.1) | 50.8 (50.6–52.0) |
| 100 | Idle, 5 minutes | 300 | 6.88 (6.19–7.19) | 22.9 (20.6–24.0) | 24.1 (24.1–24.3) | 25.4 (25.2–25.4) | 60.3 (59.9–60.7) | 59.8 (59.3–60.0) |

The operator's process held at most 45.1 MiB (44.6–46.1) over a run with no Treebind, 52.4 MiB (51.0–52.4) with 10 and
60.3 MiB (59.9–60.7) with 100 (`VmHWM`).

What they show:

- **Idle, its CPU and its memory grew with the Treebinds.** It used 3.1 millicores with none, 4.9 with 10 and 22.9 with 100,
  and its anonymous memory was 11.3, 16.3 and 24.1 MiB. Without sync pods it goes through each Treebind and polls each agent
  more and less often than in a cluster ([how](#the-operator-under-envtest)), so these are not the figures of a cluster, and
  nothing here says whether a cluster's are higher or lower.
- **Its RSS is 33 to 35 MiB above its working set.** The RSS counts the pages of the operator's binary that the process maps,
  which the kernel charges to the container as page cache and keeps among the inactive pages, which the working set leaves
  out. In one run with 10 Treebinds, apart from the 3 of the table, the process had 37.0 MiB of file pages and 14.8 MiB of
  anonymous memory resident, and the cgroup 43.3 MiB of inactive page cache.
- **The start took a few seconds.** It led and had a StatefulSet for each Treebind after 1.0 to 1.3 seconds with up to 10
  Treebinds and 5.4 seconds (5.2–8.6) with 100, with a mean of 162 to 395 millicores. The chart's CPU limit of 500 millicores
  is above these means; how much it would stretch the start was not measured.

## How it was measured

`make footprint` ran the Go test in `test/footprint` with its defaults: each measurement 3 times, phases without changes of
5 minutes, and 100 files in each sync. The tables give the middle of the 3 runs, and the least and the most in parentheses. The
agent and the operator were built from their code at `5473f00` of `main`, which the branch that added the measurement did not
change.

| | |
| :-- | :-- |
| Processor | 12th Gen Intel Core i7-12700H, of which Linux sees 8 processors, x86_64 |
| Memory | 7.7 GiB, and swap, which the containers were not given |
| Kernel | Linux 5.15.0-204-generic of Ubuntu 22.04.5, with cgroup v2 |
| Docker | 29.1.5, with the systemd cgroup driver |
| Go | 1.26.11 |
| The agent's image | The binary in the base image that `.ko.yaml` pins, `cgr.dev/chainguard/git@sha256:d498c026…`: Git 2.56.1 and OpenSSH 10.6p2 |
| The operator's image | The binary in the base image that `.ko.yaml` pins, `gcr.io/distroless/static:nonroot@sha256:25ac8f0c…` |
| The Git remote | A bare repository on the machine, served on the loopback by its OpenSSH 8.9p1 `sshd`, run as the user of the test, and its Git 2.34.1 |
| The volume | A directory on the ext4 disk of the machine, mounted into the agent's container |
| The API server | kube-apiserver 1.37.0 and etcd 3.7.0 of envtest, started anew for each run of the operator |

The machine was not idle: a kind cluster of one node ran on it for other work. The tables give the CPU time and the memory of the
processes of each container, which other processes change little, and not the load of the machine. The time that a phase took
can stretch when the machine is busy.

### The agent in a container

The agent ran in a container and not in a pod. The Git of the machine, 2.34.1, is older than the 2.41 that the agent needs
([ADR 0013](adr/0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md)), and it stops at start with it; in a container
of its own image it runs with the Git and the OpenSSH of the sync pod, and the container's cgroup counts what its processes use.
The container had what the sync pod has: a read-only root filesystem, no capabilities, no privilege escalation, a memory limit of
128 MiB without swap, which is the default limit of the sync container at this commit, and no CPU limit. It ran as the user of the
machine, with the passwd file that the agent writes for a user that the image does not know, as the operator's init container
does for one ([ADR 0042](adr/0042-the-sync-pod-can-write-a-passwd-entry-for-its-user-in-an-init-container.md)), and in the network
of the machine, to reach the `sshd`.

Its environment was the one that the operator gives the sync pod (`internal/controller/statefulset.go`) of a Treebind that syncs
the whole claim in both directions with the defaults of the CRD: a pull every 30 seconds, a settle time of 5 seconds, the
conflict policy `followRemote`, at most 60 commits an hour and the secret scan on. Its status endpoint listened on a free port of
the loopback in place of `:8080`. The test called its probes every 10 seconds, as the kubelet does, and its report every 30
seconds with a token that it accepted, as the operator does.

The phases, each in every run:

- **First checkout**: from the start of the container until the agent logged that the checkout passed, which is the clone over
  ssh and the files on the volume. The agent is ready after the pull that comes next, within the interval.
- **Idle**: 5 minutes from when the agent was ready, with no change on either side. The agent asks the remote for the tip of the
  branch every 30 seconds, and scans the directory for local changes 30 seconds after each scan ends
  ([local changes](local-changes.md#what-it-does)).
- **Pull of a commit that edits 100 files**: from when the test pushed to the remote a commit that changes one line of 64
  characters in each of 100 files, spread over the directories, until the change was on the volume, and 5 seconds more. It
  includes the wait for the next pull, up to about 30 seconds, in which the agent does what it does when idle.
- **Commit and push of 100 new files that the application wrote**: from when the test began to write 100 new files, of the size of
  the files of the repository, in a new directory of the volume, until the remote had all of them, and 5 seconds more. It includes
  the settle time of 5 seconds.

What each column is:

- **CPU**: the CPU time of every process that the container had in the phase, from `usage_usec` of the cgroup's `cpu.stat`, the
  Git and ssh processes that ended included; **of it the agent**, that of the agent's own process, from `/proc/<pid>/stat`.
  **Mean CPU** is the CPU divided by the time of the phase, in millicores, as a request of CPU is.
- **Working set**: the memory charged to the cgroup less its inactive page cache, `memory.current` less `inactive_file` of
  `memory.stat`, which is what the kubelet and `kubectl top` call the working set. It holds the page cache of the files that the
  agent and Git wrote and read, which the kernel takes back when the container needs the memory.
- **Anonymous**: `anon` of `memory.stat`, the memory of the processes that is not a file and that the kernel cannot take back
  without swap.
- **RSS, all processes**: the resident memory of every process of the cgroup added up, from `/proc/<pid>/statm`. A page that
  several processes share, as the pages of the Git binary do, is counted once for each.
- **RSS of the agent**: the resident memory of the agent's own process, the most of the phase and the mean over the phase.

The memory was sampled every 5 milliseconds, and a peak is the most that one sample saw: a process that lived less than that, as
a small Git command can, may be missed. The agent's own peak over the whole run is `VmHWM` of `/proc/<pid>/status`, which the
kernel keeps and no sample can miss. The binary of the agent was taken out of the page cache before each container started, so
that the container was charged for the pages of it that it read, as a container is whose image is not in the page cache of the
node; the binaries of Git and ssh were charged to whatever read them first.

### The operator under envtest

The operator ran in a container of its own image, with the restrictions of its pod, a memory limit of 128 MiB without swap,
which is the limit of the chart, no CPU limit, where the chart has one of 500 millicores, and the arguments of its Deployment:
`--leader-elect`, the probes on a free port of the loopback, and no metrics, which nothing would have scraped. For each run the
test started envtest, made the namespace of the operator, its service account, and the claims and the Treebinds, which sync in
both directions over ssh as the sample does, and then started the operator.

- **Start**: from the start of the container until it held the lease, had written the status of every Treebind and had made a
  StatefulSet for each.
- **Idle**: the 5 minutes that follow, with no change.

envtest is an API server and etcd, without a kubelet and without the controllers of Kubernetes, so the StatefulSets that the
operator makes never have a pod. That changes what the operator does while it is idle: no sync pod is ready, so it goes through
each Treebind again about every 30 seconds instead of about every 5 minutes, and its poll of each agent fails, because the name
of the pod does not resolve, and is tried again about every minute instead of every 30 seconds with an answer to read. The
operator's cache holds every Treebind, StatefulSet and Service of the namespaces that it serves; envtest had no others than those
of the Treebinds and the Service `kubernetes`.

## What was not measured

- **A pod.** Neither ran in a pod: there was no kubelet, no container runtime of Kubernetes, no pod cgroup with its pause
  container, and no init container. The figures are those of a Docker container with the restrictions of the pod.
- **Other machines.** No arm64, no other kernel than 5.15, no node of a cloud and its disks, and no network file system: the
  volume was a local ext4 disk.
- **A Git host over a network.** The remote was on the loopback, so no fetch or push waited for a network, and the CPU time of the
  host is not counted. Only ssh was measured, not https with a token.
- **Other Treebinds.** Not one that only pulls (`direction: pull`), which does not scan, commit or push; not a `subPath`,
  `spec.paths`, `repository.path`, a conflict, the deletion guard, large files or binary files; not a repository larger than the
  large one here (the first checkout of large histories is measured in [the checkout](checkout.md#memory)); and not a repack of
  the Git directory, which comes after about 6,700 loose objects or 50 packs
  ([room on the claim](git-directory.md#room-on-the-claim)), far more than a run of a few minutes makes.
- **Time.** Each run lasted a few minutes. Nothing says how the memory of the agent or of the operator grows over hours or days.
- **The operator in a cluster.** Not with sync pods that run and answer its polls, not with other objects in the cluster, not
  with more than 100 Treebinds, not with its metrics scraped, not the standby replica, and not a change of many Treebinds at
  once, such as an upgrade, beyond its start.

## What the numbers suggest

These are targets that the numbers would support, for the maintainers to decide; nothing here changes a default. Each holds
only as far as what was measured, and the defaults named are those of this commit.

- **The memory of the sync container.** The agent and its Git held at most 21 MiB that the kernel cannot take back, in every
  phase and with both repositories, under the request of 32 MiB: a target could be that an idle agent stays under 32 MiB of
  anonymous memory. The working set of the large checkout, 91 to 103 MiB, was above that request, though most of it was cache
  that the kernel takes back: either the request follows the working set of the repositories that users sync, or the docs say
  that `kubectl top` counts the cache of the checkout. The limit is set by the first checkout of a large history
  ([memory](checkout.md#memory)), not by these numbers.
- **The CPU of the sync container.** Idle, the agent used 2.9 millicores with 100 files and 15.2 with 20,000, against a request
  of 10: a target could be that an idle agent stays under its request with a small repository, and whether the request should
  cover one of 20,000 files, or the docs say that it uses more, is open. A sync takes a burst of up to about one processor, which
  no CPU limit holds back today.
- **The operator.** Under envtest, idle, it used 3.1 to 22.9 millicores and a working set of 12 to 25 MiB with up to 100
  Treebinds, against the chart's request of 10 millicores and 64 MiB and limit of 500 millicores and 128 MiB. Its memory would
  support a target of a working set under the request with 100 Treebinds. Its CPU with 100 Treebinds was above the request, but
  under envtest its idle work is not that of a cluster, so a target for its CPU needs a measurement with running sync pods first.
