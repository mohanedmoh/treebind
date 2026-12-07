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
of the pod that are not claims, such as an `emptyDir` or a ConfigMap. A pod that uses more than its limit is evicted whatever
the node has left. When the node runs short of disk, the kubelet evicts first the pods that use more than they request, and a
pod that requests nothing uses more than it requests as soon as it uses anything. That order is the one that the Kubernetes
documentation gives, and was not measured here.

Two platforms treat a request of ephemeral storage in their own way:

- **GKE Autopilot** sets the limit to the request: "Ephemeral storage limits must always be explicitly set equal to requests.
  GKE modifies your Pods to enforce this rule"
  ([resource requests in Autopilot](https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests)).
  The same page gives a container that requests none 1 GiB. So on Autopilot the request is also the size at which the sync pod
  is evicted.
- **A node without local storage capacity isolation**, such as one of kind on rootless Docker or Podman, where the kubelet
  cannot measure the root filesystem. The kubelet's reference says of `localStorageCapacityIsolation`: "Once disabled, user
  should not set request/limit for container's ephemeral storage, or sizeLimit for emptyDir"
  ([kubelet configuration](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/)). In the source of
  Kubernetes, such a kubelet reports no ephemeral storage of the node (`GetCapacity` of the container manager), and the
  scheduler checks ephemeral storage only for a pod that requests more than 0 (`resource_fit.go`), so a pod with a request
  above 0 cannot be placed there and one with a request of 0 can. That was read, and not run.

What was measured, on a kind cluster of one node (`kindest/node:v1.37.0`, the kubelet's defaults, Linux 5.15 with cgroup v2,
8 processors), with the agent of the change before this one (#375 included), and its operator and then the operator of this
change with the request of 32Mi that this record first proposed:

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
- **What the namespace admits**, by server-side dry runs of a pod on that cluster, and by a Treebind. A ResourceQuota of
  `requests.ephemeral-storage` and `limits.ephemeral-storage` admits a pod that states neither: only a quota of CPU or memory
  asks for them. A quota of `limits.cpu` refuses the sync container, which has no CPU limit: `must specify limits.cpu`, as
  before this change. A LimitRange with a `max` of 32Mi and no default gives a request of 32Mi a limit of 32Mi, and one with a
  default limit of 1Gi a limit of 1Gi. A LimitRange whose default and `max` are 16Mi refuses a request of 32Mi:
  `must be less than or equal to ephemeral-storage limit of 16Mi`. In that namespace a Treebind with
  `spec.agent.resources.limits.ephemeral-storage: 16Mi` and `runAsUser: 1000` got a sync pod whose sync container and
  `passwd` init container both had a request and a limit of 16Mi, and it was admitted and started.
- **What a LimitRange says to the request of 128Mi**, by dry runs of a pod with the default resources against the API server
  of the test environment (Kubernetes 1.37.0). A `min` of 256Mi refuses it (`minimum ephemeral-storage usage per Container is
  256Mi, but request is 128Mi`) and admits a request of 256Mi. A `maxLimitRequestRatio` of 4 with a default limit of 1Gi
  refuses it (`max limit to request ratio per Container is 4, but provided ratio is 8`), and admits a request of 256Mi or a
  limit of 64Mi; it refuses a request of 0 too. A default limit or a `max` of 64Mi refuses it, and admits a limit of 64Mi,
  which lowers the request, or a request of 0.
- **Memory.** The first clone of `git/git` in that sync pod, under the default limit of 128Mi, sampled every 100 milliseconds
  from the cgroup of the pod: the memory that the kernel could not reclaim (`anon`) was at most 58.7 MiB, the agent's
  included, the page cache filled the rest of the limit and was reclaimed, and `memory.events` counted no `oom` and no
  `oom_kill`. That agrees with the 56 MiB that Git alone held with one thread ([the checkout page](../checkout.md#memory)).
  The next pod, idle, had a working set of at most 22 MiB over 13.8 hours, and 15.4 MiB of `anon` at the end.
- **CPU.** The same idle pod, which pulled every 30 seconds and scanned its 4,876 files, used 6.8 millicores on average over
  its first 13.9 hours, and 11.2 over 5 minutes after them, from `usage_usec` of `cpu.stat` of the cgroup of the pod.

## Decision

- **The sync container requests 128Mi of ephemeral storage.** What was measured of the pod is at most 80 KiB, its short log
  included, and the kubelet keeps up to about 22 MiB of a long log with its defaults, and up to 32.5 MiB for a while after a
  burst. 128Mi is about four times that peak, so that where a platform makes the limit equal to the request, as Autopilot does, a burst of the log does not get
  the pod evicted. Within its request, a sync pod is among the last pods that the kubelet evicts when the node runs short of
  disk; that held for every pod that was measured, and a node that keeps more of a log can let a busy agent go over it. The
  disk that the sync takes does not grow with the repository: the checkout, the Git directory and Git's temporary files are
  on the claim, and the root filesystem is read-only. No `emptyDir` is added for scratch space.
- **It has no default limit of ephemeral storage.** What would reach one is the log, how much of the log the kubelet keeps is a
  setting of the node that the operator cannot read, and a pod over its limit is evicted, which stops the sync for nothing that
  the node lacks.
- **`spec.agent.resources` combines with it as with the others** (ADR 0044): a request or a limit that is set takes the place
  of the default of its resource, and a default request above a limit that is set is lowered to it, which is what the API
  server does to a request that is not set. A request of 0 is kept as it is: that is what a node without local storage
  capacity isolation needs. The `passwd` init container takes the result, as before.
- **The defaults of CPU and memory stay.** The limit of 128Mi took the first clone of `git/git` with the agent beside it, and
  the memory request of 32Mi is above what the idle pod used. 10m of CPU is about what it used, and a pod that uses more CPU than it
  requests is not evicted for it: it gets less than the others only while the node is busy. A larger repository needs the
  memory limit that the checkout page works out, with the request set to it.

## Consequences

- The template of every sync pod changes at the upgrade to this release, which replaces each sync pod once, a few at a time
  ([ADR 0060](0060-the-operator-replaces-the-sync-pods-a-few-at-a-time-for-a-change-of-its-own.md)). An upgrade from a release
  before the one of ADR 0061 replaces them once for both. The golden file of the templates and the pinned hashes hold the
  request.
- The new sync pod is refused when it is made, with `FailedCreate` in the events of the StatefulSet and no sync pod until the
  Treebind or the namespace changes, in a namespace whose LimitRange has a `min` of ephemeral storage above 128Mi or a
  `maxLimitRequestRatio` that a default limit breaks, which a request in `spec.agent.resources` that fits mends; one whose
  LimitRange has a default limit or a `max` below 128Mi, which a limit mends, since it lowers the request; and one whose quota
  of `requests.ephemeral-storage` has less than 128Mi left, which room in the quota or a smaller request mends.
  [The pod security page](../pod-security.md#the-resources-of-the-sync-pod) says which to set before the upgrade.
- A limit that a person sets below what the node keeps of the log, about 22 MiB with the kubelet's defaults and more for a
  while after a burst, gets the sync pod evicted when the log reaches it.
- On a node without local storage capacity isolation, the sync pod stays `Pending` with `Insufficient ephemeral-storage`
  (`SyncPodUnschedulable`) until the Treebind sets `spec.agent.resources.requests.ephemeral-storage: "0"`. Before this change it
  requested nothing and was placed. The `emptyDir` of the passwd file keeps its size limit there, which such a node does not
  enforce.
- On GKE Autopilot the sync pod requests 128Mi and has a limit of 128Mi, where before it had the 1 GiB that Autopilot gives a
  container that requests none.
- The scheduler counts 128Mi of the node's ephemeral storage for each sync pod, which it does not use: 100 sync pods on one
  node count 12.5 GiB.
- Not proven here: the order of evictions when a node runs short of disk, which no test caused; a node with other log
  settings, such as those of a cloud; Autopilot; and a node without local storage capacity isolation, whose behaviour comes
  from the reading of the source above.
