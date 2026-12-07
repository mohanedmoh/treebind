# 0062. The sync container requests ephemeral storage for its log, and has no limit of it

- Status: accepted
- Date: 2026-12-07
- Issue: #83
- Extends: [ADR 0044](0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md), whose way of combining
  `spec.agent.resources` with the defaults now covers a default of ephemeral storage, which it passed on before

## Context

#83 asks for resource defaults and ephemeral storage for two risks. R-22 is a large first clone that is killed for memory or
evicted, and starts again forever. R-36 is a sync pod that is evicted for its ephemeral storage, or delayed by a slow change of
the ownership of the claim, which [ADR 0061](0061-the-operator-applies-spec-agent-fsgroup-and-every-sync-pod-says-onrootmismatch.md)
settled with `OnRootMismatch`. #375 bounded the memory of the first clone and says when Git is killed
([the checkout page](../checkout.md#memory)). The sync container had requests of 10m CPU and 32Mi memory and a limit of 128Mi
memory, and nothing of ephemeral storage, so that any use of it was above its request.

What the kubelet counts as the ephemeral storage of a pod is the writable layer and the log of each container and the volumes
of the pod that are not claims, such as an `emptyDir` or a ConfigMap. A pod that uses more than its limit is evicted whatever the node has left. When the node runs
short of disk, the kubelet evicts first the pods that use more than they request, and a pod that requests nothing uses more
than it requests as soon as it uses anything. That order is the one that the Kubernetes documentation gives, and was not
measured here.

What was measured, on a kind cluster of one node (`kindest/node:v1.37.0`, the kubelet's defaults, Linux 5.15 with cgroup v2,
8 processors), with the agent of the change before this one (#375 included), and its operator and then the operator of this
change:

- **What the kubelet counts of a sync pod**, from the stats summary of the node, every 5 seconds. A Treebind of `git/git`
  (branch `master`: 414,012 objects, a pack of 314 MiB, 4,876 files), bidirectional over ssh to a Git server in the cluster,
  with an application that wrote 12 files 10 seconds apart: at most 80 KiB, the writable layer 36 KiB, the log 16 KiB, and
  the ConfigMaps of the known hosts and the status keys and the Secret of the key 28 KiB. During the first clone, while Git
  fetched the pack of 314 MiB into the claim, it stayed at 68 KiB. The next pod of the same Treebind, idle for 13.8 hours:
  68 KiB, of which 2,491 bytes of log. A Treebind with `runAsUser: 1000`, which has the `passwd` init container: 76 KiB, of
  which 8 KiB in the `emptyDir` of the passwd file, whose size limit is 1Mi.
- **How much log the kubelet keeps.** A pod that wrote the agent's log over and over, 2 MiB every 4 seconds: the kubelet
  rotated the log once it had passed 10 MiB at one of its checks, which are 10 seconds apart by default, kept the newest
  rotated file as it was, compressed the older ones, and kept 5 files. 10 MiB of the agent's lines, with a new time, file and
  commit in each, as a script wrote them, compress to 0.74 MiB with gzip. So with the defaults (`containerLogMaxSize: 10Mi`,
  `containerLogMaxFiles: 5`) the kubelet keeps up to about 22 MiB of the agent's log: two files of 10 MiB and three
  compressed ones. A file also grows by what is written between two checks, which for that pod was up to 8 MiB, and its log
  took up to 32.5 MiB at once. The agent writes less than 1 KiB for a commit and its push, so 10 MiB is about 12,500 of them.
- **A limit evicts for the log alone.** A pod with a limit of 4Mi of ephemeral storage and no volume, which wrote 8 MiB to its
  log in 20 seconds, was evicted after 12: `Pod ephemeral local storage usage exceeds the total limit of containers 4Mi.`
- **What the namespace admits**, by server-side dry runs of a pod, and by a Treebind. A ResourceQuota of
  `requests.ephemeral-storage` and `limits.ephemeral-storage` admits a pod that states neither: only a quota of CPU or memory
  asks for them. A quota of `limits.cpu` refuses the sync container, which has no CPU limit: `must specify limits.cpu`, as
  before this change. A LimitRange with a `max` of 32Mi and no default gives a request of 32Mi a limit of 32Mi, and one with a
  default limit of 1Gi a limit of 1Gi. A LimitRange whose default and `max` are 16Mi refuses a request of 32Mi:
  `must be less than or equal to ephemeral-storage limit of 16Mi`. In that namespace a Treebind with
  `spec.agent.resources.limits.ephemeral-storage: 16Mi` and `runAsUser: 1000` got a sync pod whose sync container and
  `passwd` init container both had a request and a limit of 16Mi, and it was admitted and started.
- **Memory.** The first clone of `git/git` in that sync pod, under the default limit of 128Mi, sampled every 100 milliseconds
  from the cgroup of the pod: the memory that the kernel could not reclaim (`anon`) was at most 58.7 MiB, the agent's
  included, the page cache filled the rest of the limit and was reclaimed, and `memory.events` counted no `oom` and no
  `oom_kill`. That agrees with the 56 MiB that Git alone held with one thread ([the checkout page](../checkout.md#memory)).
  The next pod, idle, had a working set of at most 22 MiB over 13.8 hours, and 15.4 MiB of `anon` at the end.
- **CPU.** The same idle pod, which pulled every 30 seconds and scanned its 4,876 files, used 6.8 millicores on average over
  its first 13.9 hours, and 11.2 over 5 minutes after them, from `usage_usec` of `cpu.stat` of the cgroup of the pod.

## Decision

- **The sync container requests 32Mi of ephemeral storage.** That is above the most of the log that the kubelet keeps with
  its defaults, the 1Mi of the `passwd` volume and the KiB of the rest, so a sync pod stays within its request, and is among
  the last that the kubelet evicts when the node runs short of disk. The disk that the sync takes does not grow with the
  repository: the checkout, the Git directory and Git's temporary files are on the claim, and the root filesystem is
  read-only. No `emptyDir` is added for scratch space.
- **It has no default limit of ephemeral storage.** What would reach one is the log, how much of the log the kubelet keeps is a
  setting of the node that the operator cannot read, and a pod over its limit is evicted, which stops the sync for nothing that
  the node lacks.
- **`spec.agent.resources` combines with it as with the others** (ADR 0044): a request or a limit that is set takes the place
  of the default of its resource, and a default request above a limit that is set is lowered to it, which is what the API
  server does to a request that is not set. The `passwd` init container takes the result, as before.
- **The defaults of CPU and memory stay.** The limit of 128Mi took the first clone of `git/git` with the agent beside it, and
  the request of 32Mi is above what the idle pod used. 10m of CPU is about what it used, and a pod that uses more CPU than it
  requests is not evicted for it: it gets less than the others only while the node is busy. A larger repository needs the
  memory limit that the checkout page works out, with the request set to it.

## Consequences

- The template of every sync pod changes at the upgrade to this release, which replaces each sync pod once, a few at a time
  ([ADR 0060](0060-the-operator-replaces-the-sync-pods-a-few-at-a-time-for-a-change-of-its-own.md)). An upgrade from a release
  before the one of ADR 0061 replaces them once for both. The golden file of the templates and the pinned hashes hold the
  request.
- In a namespace whose LimitRange has a default limit of ephemeral storage below 32Mi, or a `max` below it and no default, the
  new sync pod is refused when it is made: the StatefulSet says `FailedCreate`, and the Treebind has no sync pod until
  `spec.agent.resources.limits.ephemeral-storage` fits the LimitRange. [The pod security page](../pod-security.md#the-resources-of-the-sync-pod)
  says to set it before the upgrade. A full quota of `requests.ephemeral-storage` refuses it the same way, since each sync pod
  now counts 32Mi.
- The scheduler counts 32Mi of the node's ephemeral storage for each sync pod, which it does not use.
- On nodes that keep more of a log than the defaults, a busy agent's log can pass its request; the pod security page says to
  raise the request there. A limit that is set is the person's, and evicts the pod when its log reaches it.
- Not proven here: the order of evictions when a node runs short of disk, which no test caused, and a node with other log
  settings, such as those of a cloud.
