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
| Small | 100 | 0.4 MiB | 5 | 11 | 276 | 0.3 MiB |
| Large | 20,000 | 97.6 MiB | 200 | 11 | 23,501 | 67.8 MiB |

Each file is random text in lines of 64 characters, of 2 to 6 KiB in the small repository and of 2.5 to 7.5 KiB in the large one.
The first commit adds the files, and each of the 10 after it edits one line in 10 different files (small) or in 200 (large). The
phases are [below](#the-agent-in-a-container). In each cell, the median of the 3 runs, and the least and the most of them:

**Small repository**

| Phase | Time (s) | CPU (s) | of it the agent (s) | Mean CPU (millicores) | Peak anonymous (MiB) | Peak working set (MiB) | Peak RSS, all processes (MiB) | Mean RSS of the agent (MiB) |
| :-- | --: | --: | --: | --: | --: | --: | --: | --: |
| First checkout | 0.8 (0.8–0.8) | 0.36 (0.32–0.36) | 0.18 (0.17–0.21) | 434 (395–453) | 10.4 (7.5–11.9) | 11.7 (8.9–13.3) | 24.7 (24.6–27.6) | 9.6 (9.5–9.6) |
| Idle, 5 minutes | 300 | 0.84 (0.79–0.90) | 0.36 (0.33–0.38) | 2.8 (2.6–3.0) | 14.0 (13.9–14.2) | 16.4 (16.1–16.5) | 39.4 (39.4–40.2) | 19.4 (19.1–19.4) |
| Pull of a commit that edits 100 files | 29.8 (29.1–31.5) | 0.28 (0.27–0.29) | 0.08 (0.08–0.10) | 9.1 (9.0–9.6) | 14.1 (13.9–14.3) | 16.5 (16.3–16.6) | 39.6 (33.2–39.9) | 19.7 (19.7–19.7) |
| Commit and push of 100 new files | 12.2 (10.7–12.2) | 0.61 (0.40–0.62) | 0.19 (0.14–0.21) | 49.7 (37.6–50.4) | 15.8 (14.9–16.3) | 19.2 (18.6–19.9) | 41.0 (40.5–41.5) | 20.3 (20.1–20.3) |

**Large repository**

| Phase | Time (s) | CPU (s) | of it the agent (s) | Mean CPU (millicores) | Peak anonymous (MiB) | Peak working set (MiB) | Peak RSS, all processes (MiB) | Mean RSS of the agent (MiB) |
| :-- | --: | --: | --: | --: | --: | --: | --: | --: |
| First checkout | 6.3 (5.9–6.4) | 6.65 (6.22–6.65) | 0.46 (0.40–0.53) | 1,048 (1,040–1,051) | 13.2 (13.1–13.6) | 64.0 (60.3–69.6) | 82.5 (82.0–84.2) | 10.9 (10.0–11.3) |
| Idle, 5 minutes | 300 | 5.22 (3.76–5.58) | 0.56 (0.55–0.63) | 17.4 (12.5–18.6) | 17.5 (17.1–17.7) | 93.3 (88.8–107.5) | 39.5 (37.7–39.8) | 18.7 (18.5–18.9) |
| Pull of a commit that edits 100 files | 17.0 (12.5–24.1) | 1.12 (1.06–1.23) | 0.09 (0.07–0.11) | 72.6 (46.4–84.4) | 19.8 (19.8–20.3) | 97.3 (93.5–111.7) | 39.5 (37.7–39.6) | 19.3 (18.1–19.7) |
| Commit and push of 100 new files | 10.9 (10.9–10.9) | 1.50 (1.48–1.58) | 0.19 (0.16–0.19) | 138 (136–145) | 18.3 (18.1–18.9) | 96.2 (91.3–104.2) | 38.9 (37.6–39.8) | 18.8 (16.8–19.8) |

The agent's own process held at most 20.7 MiB (20.3–20.7) over a run with the small repository and 19.9 MiB (19.2–20.0) with the
large one (`VmHWM`).

What they show:

- **The agent's process is about 20 MiB, whatever the repository.** Its resident memory was 17 to 21 MiB once the checkout was
  made, in every phase and with both repositories.
- **Git and ssh use most of the CPU, and the files of the repository decide how much.** Idle, the container used 2.8 millicores
  with 100 files and 17.4 with 20,000: 0.84 and 5.22 CPU-seconds in the 5 minutes, of which the agent's own process used 0.36 and
  0.56. The rest is the Git and ssh processes of the pulls and of the scans, which each come every 30 seconds.
- **The memory that the kernel cannot take back stayed at 7.5 to 20.3 MiB.** The anonymous memory of the container, the agent
  and Git together, was at most 20.3 MiB in every phase, the first checkout of the large repository included. The resident
  memory of all processes added up is about twice that and more, because it also counts the pages of the binaries that the
  processes run, and a page that several of them share once for each.
- **A large checkout fills the working set with what the kernel caches.** With the large repository the working set was 89 to
  112 MiB at its peak in each phase after the first checkout, against a limit of 128 MiB, while its anonymous memory was at
  most 20.3 MiB. A reading of `memory.stat` in a run apart from the 3 of the table, while the agent was idle, showed what the
  rest is: page cache that the kernel counted as active, because it was read more than once, and kernel memory that it can
  reclaim (`slab_reclaimable`), where it caches, among other things, the names and the inodes of the files. The kernel takes
  this memory back when the container needs it, and on ext4 the agent helps it to
  ([0106](adr/0106-the-agent-keeps-pages-that-the-kernel-may-take-beside-a-git-that-looks-at-many-files.md)), so it did not make the agent
  fail, but it is what `kubectl top` and the kubelet count as the memory of the sync pod.
- **A sync takes a short burst of CPU.** The first checkout of the large repository took a little more than one processor for
  about 6 seconds. A pull of 100 edited files took 0.3 CPU-seconds with the small repository and 1.1 with the large one, and a
  commit and a push of 100 new files 0.6 and 1.5, each counting the idle work of the phase too. The sync pod has no CPU limit, so
  a burst uses what the node has free; the time of the pull is mostly the wait for the next pull, up to 30 seconds.

## The operator

The operator with no Treebind, with 10 and with 100, under envtest, where no sync pod ever runs
([how](#the-operator-under-envtest)). In each cell, the median of the 3 runs, and the least and the most of them:

| Treebinds | Phase | Time (s) | CPU (s) | Mean CPU (millicores) | Peak anonymous (MiB) | Peak working set (MiB) | Peak RSS (MiB) | Mean RSS (MiB) |
| --: | :-- | --: | --: | --: | --: | --: | --: | --: |
| 0 | Start | 1.7 (1.6–1.7) | 0.37 (0.34–0.41) | 223 (207–250) | 10.0 (9.9–10.2) | 11.1 (11.0–11.3) | 42.7 (40.9–43.3) | 38.8 (36.7–39.7) |
| 0 | Idle, 5 minutes | 300 | 0.86 (0.80–0.90) | 2.9 (2.7–3.0) | 11.2 (11.1–11.8) | 12.5 (12.1–12.8) | 44.1 (42.4–45.6) | 43.5 (42.1–45.1) |
| 10 | Start | 1.3 (1.2–1.5) | 0.50 (0.44–0.63) | 399 (371–405) | 14.0 (13.7–14.0) | 14.9 (14.6–14.9) | 49.4 (48.2–49.7) | 42.6 (40.6–43.2) |
| 10 | Idle, 5 minutes | 300 | 1.44 (1.40–1.63) | 4.8 (4.7–5.4) | 16.3 (16.2–16.4) | 17.4 (17.3–17.6) | 51.7 (50.5–52.8) | 51.0 (50.3–52.0) |
| 100 | Start | 8.6 (8.4–8.6) | 3.34 (3.25–3.41) | 390 (388–395) | 21.9 (21.8–22.5) | 23.1 (22.8–23.6) | 57.1 (56.8–58.6) | 52.0 (51.7–53.1) |
| 100 | Idle, 5 minutes | 300 | 5.95 (5.85–6.28) | 19.8 (19.5–20.9) | 23.7 (23.6–24.3) | 25.0 (24.9–25.4) | 59.2 (59.0–60.3) | 58.7 (58.4–59.8) |

The operator's process held at most 44.1 MiB (42.4–45.8) over a run with no Treebind, 51.7 MiB (50.5–52.8) with 10 and
59.2 MiB (59.0–60.3) with 100 (`VmHWM`).

What they show:

- **Idle, its CPU and its memory grew with the Treebinds.** It used 2.9 millicores with none, 4.8 with 10 and 19.8 with 100,
  and its anonymous memory was 11.2, 16.3 and 23.7 MiB. Without sync pods it goes through each Treebind and polls each agent
  more and less often than in a cluster ([how](#the-operator-under-envtest)), so these are not the figures of a cluster, and
  nothing here says whether a cluster's are higher or lower.
- **Its RSS is 32 to 34 MiB above its working set.** The RSS counts the pages of the operator's binary that the process maps,
  which the kernel charges to the container as page cache and keeps among the inactive pages, which the working set leaves
  out. A reading of `/proc/<pid>/status` and `memory.stat` in a run with 10 Treebinds apart from the 3 of the table showed most
  of the operator's RSS as file pages (`RssFile`), and most of the page cache of the cgroup as inactive.
- **The start took a few seconds.** It led and had a StatefulSet for each Treebind after 1.3 to 1.7 seconds with up to 10
  Treebinds and 8.6 seconds (8.4–8.6) with 100, with a mean of 223 to 399 millicores. The chart's CPU limit of 500 millicores
  is above these means; how much it would stretch the start was not measured.

## How it was measured

`make footprint` ran the Go test in `test/footprint` with its defaults: each measurement 3 times, phases without changes of
5 minutes, and 100 files in each sync. The tables give the median of each figure over the 3 runs, and the least and the most of
it in parentheses. Each figure is taken on its own, so the figures of one row can come from different runs. The test was that
of commit `cd2d83f` of the pull request that added it, and the agent and the operator were built from their code there, which is the
same as at `5473f00` and at `4bcda90` of `main`.

| | |
| :-- | :-- |
| Processor | 12th Gen Intel Core i7-12700H, of which Linux sees 8 processors, x86_64 |
| Memory | 7.7 GiB, and swap, which the containers were not given |
| Kernel | Linux 5.15.0-204-generic of Ubuntu 22.04.5, with cgroup v2 |
| Docker | 29.1.5, with the systemd cgroup driver |
| Go | 1.26.11 |
| The agent's image | The binary in the base image that `.ko.yaml` pinned then, `cgr.dev/chainguard/git@sha256:d498c026…`: Git 2.56.1 and OpenSSH 10.6p2 |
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
the loopback in place of `:8080`. The test called its probes every 10 seconds from the start, as the kubelet does with the
probes of the sync pod, and its report every 30 seconds with a token that it accepted, as the operator does.

Each run started from the same repository: the test put back a copy of the bare repository as it was generated before each run,
checked that it had its 11 commits and its files, and checked that the first checkout had put all the files on the volume.

The phases, each in every run:

- **First checkout**: from the start of the container, when Docker records it (`State.StartedAt`), until the agent logged that
  the checkout passed, which is the clone over ssh and the files on the volume. The agent is ready after the pull that comes
  next, within the interval. Its CPU counts from when the container's cgroup was made, a little before that start, so it also
  holds what runc did in the cgroup to start the container, which the time of the phase does not: that raises the mean CPU of a
  short first phase a little.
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

The CPU of the first phase is all that the cgroup and the agent's process used since they were made. The memory was sampled every
5 milliseconds from when the test had found the container's cgroup, 0.20 to 0.32 seconds after the start of the container in
these runs, so a peak before that is missed. A peak is the most that one sample saw: a process that lived less than 5
milliseconds, as a small Git command can, may be missed too. The agent's own peak over the whole run is `VmHWM` of
`/proc/<pid>/status`, which the kernel keeps and no sample can miss. The binary of the agent was taken out of the page cache
before each container started, so that the container was charged for the pages of it that it read, as a container is whose
image is not in the page cache of the node; the binaries of Git and ssh were charged to whatever read them first.

### The operator under envtest

The operator ran in a container of its own image, with the restrictions of its pod, a memory limit of 128 MiB without swap,
which is the limit of the chart, no CPU limit, where the chart has one of 500 millicores, and the arguments of its Deployment:
`--leader-elect`, the probes on a free port of the loopback, and no metrics, which nothing would have scraped. The test called its
probes as the kubelet does, on the delays and the periods of its Deployment (`config/manager/manager.yaml`, which the chart's has
too): `/healthz` after 15 seconds and then every 20, and `/readyz` after 5 seconds and then every 10. For each run the test
started envtest, made the namespace of the operator, its service account, and the claims and the Treebinds, which sync in both
directions over ssh as the sample does, and then started the operator.

- **Start**: from the start of the container, when Docker records it, until it held the lease, had written the status of every
  Treebind and had made a StatefulSet for each. Its CPU and its memory are taken as those of the agent's first checkout.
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

- **The memory of the sync container.** The agent and its Git held at most 20.3 MiB that the kernel cannot take back, in every
  phase and with both repositories, under the request of 32 MiB: a target could be that an idle agent stays under 32 MiB of
  anonymous memory. The working set of the large checkout, 89 to 112 MiB, was above that request, though most of it was cache
  that the kernel takes back: either the request follows the working set of the repositories that users sync, or the docs say
  that `kubectl top` counts the cache of the checkout. The limit is set by the first checkout of a large history
  ([memory](checkout.md#memory)), not by these numbers.
- **The CPU of the sync container.** Idle, the agent used 2.8 millicores with 100 files and 17.4 with 20,000, against a request
  of 10: a target could be that an idle agent stays under its request with a small repository, and whether the request should
  cover one of 20,000 files, or the docs say that it uses more, is open. A sync takes a burst of up to about one processor, which
  no CPU limit holds back today.
- **The operator.** Under envtest, idle, it used 2.9 to 19.8 millicores and a working set of 12.5 to 25.0 MiB with up to 100
  Treebinds, against the chart's request of 10 millicores and 64 MiB and limit of 500 millicores and 128 MiB. Its memory would
  support a target of a working set under the request with 100 Treebinds. Its CPU with 100 Treebinds was above the request, but
  under envtest its idle work is not that of a cluster, so a target for its CPU needs a measurement with running sync pods first.
