# Pod Security and file ownership

Treebind runs under the `restricted` Pod Security level. This page says what its
two pods set, and what a volume needs when a user other than the agent has
written to it.

## What the pods set

The operator's Deployment and the sync pod that the operator creates for each
Treebind use the same settings, and both are admitted in a namespace that
enforces `pod-security.kubernetes.io/enforce=restricted`:

| Setting | Value |
| :-- | :-- |
| `runAsNonRoot` | `true` |
| `seccompProfile` | `RuntimeDefault` |
| `allowPrivilegeEscalation` | `false` |
| `capabilities` | drop `ALL` |
| `readOnlyRootFilesystem` | `true` |

Neither pod sets `runAsUser`, `runAsGroup`, `fsGroup` or `seLinuxOptions`, so each container runs
as the user its image names, unless the platform gives the pod another or `spec.agent` of a Treebind sets them for its sync
pod ([the overrides](#the-overrides-of-specagent)). The sync pod sets `fsGroupChangePolicy: OnRootMismatch`, which matters
only when the pod has an `fsGroup` ([what the volume needs](#what-the-volume-needs)). The
operator image is built on distroless `nonroot`, which is UID 65532 and GID 65532.
The agent image is built on Chainguard's `git` image, which runs as the user `git`,
also UID 65532 and GID 65532. It carries Git and OpenSSH. What is in the image and
how it is kept current is in [releasing](releasing.md#the-agent-image).

## Any user ID

On a platform that gives the pod a user ID of its own, such as the user ID from the
range of the namespace with group 0 that OpenShift's `restricted-v2` assigns, ssh
does not run in the sync pod: it refuses a user that has no passwd entry
(`No user exists for uid ...`), and the image has one only for 65532. `Synced` then
says that the repository cannot be asked for its branches. `ssh-keygen`, which signs the
commits of a Treebind with [`spec.commit.signing`](local-changes.md#it-signs-what-it-commits),
and checks the SSH signatures of the commits of a Treebind with [`spec.repository.verification`](pull.md#it-verifies-what-it-pulls),
refuses the same user, and `Synced` says `SigningFailed`, or `VerificationFailed`, with a message that names the passwd
file, also for a repository that is reached over https and needs no ssh. Tell the operator to give
the sync pods a passwd file for their user:

- with the chart, set `agent.arbitraryUserID=true`;
- with `install.yaml`, set the variable `AGENT_ARBITRARY_USER_ID` of the operator's
  Deployment to `"true"`, in the file or afterwards:
  `kubectl -n treebind-system set env deployment/treebind-controller-manager AGENT_ARBITRARY_USER_ID=true`.

Each sync pod then has an init container, `passwd`, of the agent image. It runs as
the same user, before the agent, and writes a copy of the image's `/etc/passwd`, with
an entry for its user ID when the copy has none, into an `emptyDir`. The sync container
sees that file at `/etc/passwd`, read-only. Both containers start in `/`. The reasons
are in [ADR 0042](adr/0042-the-sync-pod-can-write-a-passwd-entry-for-its-user-in-an-init-container.md).

What to know before you turn it on:

- Turning it on, or off again, changes the pod template of every Treebind, so every
  sync pod is replaced once ([upgrading the operator](agent-status.md#upgrading-the-operator)).
- With it on, the sync pods have an `emptyDir`, so `kubectl drain` refuses them unless
  you pass `--delete-emptydir-data`. Nothing of value is lost: the file is written
  again when the pod starts. The pods carry the annotation
  `cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes: passwd`, so the
  cluster autoscaler may still take their node down.
- It needs an agent image of the release that brought it or newer. An older agent
  ignores the arguments of the init container and starts as the agent, so the init
  container never finishes and the sync pod never starts. That matters when you pin
  `agent.image` or `AGENT_IMAGE` to a digest or a mirror, and when you upgrade with
  `helm upgrade --reuse-values`, which keeps the agent image of the release before.

The agent writes only to the claim. Git and ssh read no home directory and write
nothing to `/tmp`, so the sync container has no volume for either, and its root
filesystem stays read-only.

### When the user ID changes

The files the agent makes belong to the user ID it runs as. Its state directory,
`.treebind` at the root of the claim, is private to that user (mode 0700). If the
pod later runs as another user ID, after a move to a platform that assigns one or a
change of the user, the agent refuses the directory with `GitDirUnsafe`, and the
message names both users. Give the directory to the new user, from a pod that mounts
the whole claim and runs as root, because only root may give a file to another user
(on OpenShift that takes a security context constraint such as `anyuid`):

```sh
chown -R <new uid>:<new gid> "$MOUNT/.treebind"
```

The agent then carries on with the checkout as it was. Removing `.treebind` instead
also clears the check, but it loses the commits that were not pushed, and the agent
makes the checkout as on a first start: it takes the files of the synced directory
when they match the branch and refuses them with `DirectoryNotEmpty` when they do not
([the Git directory](git-directory.md#what-the-agent-checks)). The files that it
synced are group-writable, as below, so they stay writable for a user in the same
group.

`spec.agent.runAsUser` changes the user ID of the sync pod, and the same applies:
see [the overrides of `spec.agent`](#the-overrides-of-specagent).

## The overrides of spec.agent

A Treebind can change some of its sync pod with `spec.agent`. What the operator sets
itself stays: `runAsNonRoot`, the seccomp profile, the security context of the
container, the labels that select the pod and the annotations the operator puts on
it. [ADR 0044](adr/0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md)
has the reasons, and the [threat model](threat-model.md#a-person-who-may-create-or-change-a-treebind-3) what is
left. Each field that is set changes the pod template, so the sync pod is
replaced once when you set or change one.

| Field | What it does |
| :-- | :-- |
| `resources` | The requests and limits of the sync container, and of its `passwd` init container when it has one. Each one takes the place of the default of its resource (requests of `10m` CPU, `32Mi` memory and `128Mi` ephemeral storage, a limit of `128Mi` memory). A default limit below a request that you set is raised to it, and a default request above a limit that you set is lowered to it. A request above a limit, both set, is refused by the API server. `claims` is not applied. A large repository needs more memory for its first checkout: [the resources of the sync pod](#the-resources-of-the-sync-pod) |
| `nodeSelector`, `tolerations`, `priorityClassName`, `imagePullSecrets` | Those of the pod, as set |
| `labels`, `annotations` | Added to the pod. A key that the operator sets keeps the operator's value. The annotations of the deprecated security fields, `container.apparmor.security.beta.kubernetes.io/*`, `seccomp.security.alpha.kubernetes.io/*` and `container.seccomp.security.alpha.kubernetes.io/*`, are left out, so that they cannot loosen the profile of the pod |
| `runAsUser`, `runAsGroup` | The user and the group of the pod, the init container's too. `0` is refused, and a user without a group gets group 65532 (below) |
| `fsGroup` | The `fsGroup` of the pod: a supplementary group of its containers, and on a volume that supports it the group of the claim (below) |
| `seLinuxOptions`, `seLinuxChangePolicy` | Those of the pod: the SELinux label of its containers, the init container's too, and how the label is applied to the claim (below) |

- **A user other than 65532**, the image's, gives that sync pod the `passwd` init
  container of [any user ID](#any-user-id), whatever the operator's setting, because
  ssh refuses a user without a passwd entry. Its `emptyDir` means that `kubectl drain`
  of the node needs `--delete-emptydir-data`. The init container needs an agent image
  of this release or newer, as with the setting: mind a pinned `agent.image` or
  `AGENT_IMAGE` and `helm upgrade --reuse-values`.
- **A user without a group** runs in group 65532, the image's, and not in group 0,
  which is what the runtime gives a pod that sets only `runAsUser`. The files of the
  claim are shared with that group (below). Set `runAsGroup` for another.
- **A group without a user** runs as user 65532, the image's, because a pod that
  names a group and no user does not start. With
  [any user ID](#any-user-id) turned on, the user is left to the platform, which
  has to give one.
- **`runAsUser: 0`** gets no sync pod: the kubelet would refuse to start a pod that
  is non-root as root. `Ready` is `False` with `UnsupportedAgentUser`, the operator
  creates or changes no sync object, and a sync pod that the Treebind had runs on as
  it was until you set another user.
- **A change of the user** on a claim that the agent has used is refused by the
  agent with `GitDirUnsafe`, because its state directory belongs to the user before:
  see [when the user ID changes](#when-the-user-id-changes).
- **`fsGroup`** is a supplementary group of every container of the sync pod, and changes neither its user nor its group.
  On a volume to which Kubernetes applies `fsGroup`, the kubelet gives every file of the claim the group, with group read
  and write, when it mounts the claim into the sync pod and the root of the claim does not have the group yet: every sync
  pod sets `fsGroupChangePolicy: OnRootMismatch` ([ADR 0061](adr/0061-the-operator-applies-spec-agent-fsgroup-and-every-sync-pod-says-onrootmismatch.md)). That walk opens the agent's own `.treebind` as well,
  which the agent takes back at its start, as after a walk from the application's pod
  ([what the volume needs](#what-the-volume-needs)). The sync pod does not start until the walk is done, which on a claim of
  many files takes a while. Give the sync pod the `fsGroup` of the application: two pods with two groups walk the claim in
  turn, each at its start. On a volume that ignores `fsGroup`, such as `hostPath`, `local-path` and most NFS, the group lets the agent
  write the files of that group that have group write, and what the agent makes there has the group it runs in, 65532
  unless `runAsGroup` sets another. On a platform that gives the pods their groups, a group outside the range of the namespace is refused when the pod
  is made, and the events of the StatefulSet say `FailedCreate`.
- **`seLinuxOptions` and `seLinuxChangePolicy`** go into the security context of the pod, so every container of the sync pod
  has them, the `passwd` init container too, and they change neither its user nor its groups. On a node that enforces SELinux,
  give the sync pod the `level` of the application's pod, and its `seLinuxChangePolicy` when it sets one: two pods with two
  levels lock each other out of the claim ([settings per distribution](#settings-per-distribution),
  [ADR 0063](adr/0063-the-sync-pod-takes-its-selinux-options-and-change-policy-from-spec-agent.md)). The CRD takes what the
  `baseline` Pod Security level allows, in every namespace: a `level`, and a `type` of `container_t`, `container_init_t`,
  `container_kvm_t` or `container_engine_t`. It refuses a `user`, a `role` and any other type when the Treebind is applied, and
  a policy other than `MountOption` and `Recursive`. A level that the platform does not allow in the namespace, as on
  OpenShift, is refused when the pod is made, and the events of the StatefulSet say `FailedCreate`.
- **What the API server refuses**, such as a label value that a label cannot have,
  makes `Ready` `False` with `ReconcileFailed` and the API server's words. A pod that
  is refused only when it is made, for a priority class that does not exist or a
  quota, shows as `FailedCreate` in the events of the StatefulSet
  ([what you see](agent-status.md)).

## The resources of the sync pod

| Resource | Request | Limit |
| :-- | :-- | :-- |
| CPU | `10m` | none |
| Memory | `32Mi` | `128Mi` |
| Ephemeral storage | `128Mi` | none |

`spec.agent.resources` changes them ([the overrides](#the-overrides-of-specagent)), and the `passwd` init container has the
same. What was measured to choose them is in
[ADR 0062](adr/0062-the-sync-container-requests-ephemeral-storage-for-its-log-and-has-no-limit-of-it.md).

**Memory is what a large repository needs.** The first checkout fetches the whole history of the branch, and Git needs
memory for it that grows with the history: the default limit takes a history of up to about 900,000 objects of files of a
usual size, and [the checkout page](checkout.md#memory) says how much to give a larger one. Set the request to the limit when
you raise it, so that the sync pod runs on a node that has the memory and is not among the first pods that the kubelet evicts
when the node runs short of it. Once the checkout is made, the agent needs far less.

**Ephemeral storage does not grow with the repository.** The checkout and the Git directory are on the claim, and the agent
writes nothing else (above), apart from the temporary file of a signature. What the kubelet counts as the ephemeral storage of the sync pod is the log of the sync
container, a few KiB of its read-only root filesystem, the ConfigMaps and the Secret that it mounts, and the `emptyDir` of
the `passwd` file, which may hold 1 MiB, and, with [`spec.commit.signing`](local-changes.md#it-signs-what-it-commits) or
[`spec.repository.verification`](pull.md#it-verifies-what-it-pulls), the `emptyDir` of
the temporary files of a signature, of 16 MiB at most. All of that came to less than 100 KiB in a measurement, the first checkout of
`git/git` included. The request is there for the log: with its defaults (`containerLogMaxSize: 10Mi` and
`containerLogMaxFiles: 5`) the kubelet keeps up to about 22 MiB of it, and more for a while after a burst of lines. A pod
within its request is among the last pods that the kubelet evicts when the node runs short of disk, and the request leaves
room for platforms that make it the limit. Where the nodes keep more of a log, raise the request to what they keep. There is
no default limit: a pod whose log takes it over its limit is evicted, whatever the node has left, and how much of a log the
kubelet keeps is a setting of the node.

**When the namespace or the platform does not take the default**, set the value that it needs in `spec.agent.resources`. The
`passwd` init container gets it too. The sync pod is then refused when it is made, which shows as `FailedCreate` in the
events of the StatefulSet, and the Treebind has no sync pod until its spec or the namespace lets the pod in:

| What refuses the sync pod | What it says | What to set |
| :-- | :-- | :-- |
| A ResourceQuota of `requests.ephemeral-storage` with less than 128Mi left | `exceeded quota` | Room in the quota, or a smaller `requests.ephemeral-storage` |
| A LimitRange with a `min` of ephemeral storage above 128Mi | `minimum ephemeral-storage usage per Container is ...` | `requests.ephemeral-storage` of at least the `min` |
| A LimitRange with a `maxLimitRequestRatio` of ephemeral storage that its default limit over 128Mi breaks | `max limit to request ratio per Container is ...` | `requests.ephemeral-storage` of at least the default limit divided by the ratio |
| A LimitRange with a default limit of ephemeral storage below 128Mi, or a `max` below it and no default | `must be less than or equal to ephemeral-storage limit` | `limits.ephemeral-storage` of that value, which lowers the request to it |
| A ResourceQuota of `limits.cpu` | `must specify limits.cpu` | `limits.cpu`: the sync container has no CPU limit |

A limit of ephemeral storage that you set gets the sync pod evicted when its log reaches it, so keep it above what the node
keeps of a log: about 22 MiB with the kubelet's defaults, and more for a while after a burst. A quota of ephemeral storage
alone does not ask a pod to state its request or its limit.

On **GKE Autopilot**, the limit of ephemeral storage is always the request
([resource requests in Autopilot](https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests)), so a
request that you set there is also the size at which the sync pod is evicted: do not set it below what the log needs.

On **a node without local storage capacity isolation** (`localStorageCapacityIsolation: false` in the kubelet's configuration),
such as one of kind on rootless Docker or Podman, the node has no ephemeral storage to give, and a sync pod that requests any
stays `Pending` with `Insufficient ephemeral-storage` (`SyncPodUnschedulable`). Kubernetes says not to set a request there.
Set a request of 0, which the scheduler does not count:

```yaml
spec:
  agent:
    resources:
      requests:
        ephemeral-storage: "0"
```

A LimitRange with a `maxLimitRequestRatio` of ephemeral storage refuses a request of 0 (`no request is specified or
request is 0`), so in a namespace that has one, on such a node, no request works: the ratio has to go from the LimitRange.

## The SSH key

The Secret with the SSH key is mounted at `/etc/treebind/ssh` with mode `0444`.
The kubelet makes Secret files owned by root, and the agent runs as a non-root
user without an `fsGroup`, unless `spec.agent` or the platform gives it one, so a stricter mode such as `0400` would leave the
agent unable to read its key. OpenSSH accepts a key that root owns even when
others can read it. With an `fsGroup` the file gets the group and stays root's, and the key loads the same. The file is on a memory-backed volume that only the agent
container mounts. The reasons and the alternatives are in
[ADR 0007](adr/0007-ssh-key-is-mounted-readable-by-the-agent.md).

## What the volume needs

The agent writes to the claim as UID 65532 and GID 65532, or as the user and
group that the platform gives the pod, with umask 0002, so the files and
directories it creates are group-writable (`0664` and `0775`). On a platform that
assigns user IDs, read the user ID of the pod where this section says UID 65532, and
see below for the group.

For a claim that your application wrote to first:

- The agent must be able to write to the mount point. A new volume is often owned
  by root and not group-writable, so the agent gets "permission denied" on its
  first write. Make the root of the volume owned by 65532, or writable by a
  group the agent is in.
- Files your application wrote must be writable by UID 65532 or GID 65532, or the
  agent cannot update them when the remote changes.

Set it on both pods of a new volume, the application's and, as `spec.agent.fsGroup`, the sync pod. On some volumes, a
`local` PersistentVolume for one, Kubernetes does not apply the `fsGroup` of a pod to a volume that another pod of the node
has mounted already, and gives the event `AlreadyMountedVolume`: a sync pod that mounted first, without the group, then
keeps the agent from writing.

For your application's pod:

- Run it with `fsGroup: 65532`, or with the `spec.agent.fsGroup` of the Treebind when you give the sync pod one. Kubernetes
  then makes the volume group-owned by that GID, so the application can change what the agent wrote. On drivers that
  honour it, the volume's directories are also setgid, so new files keep the
  group. Not every storage driver supports this, NFS for one: on those the
  setting has no effect, so set the owner, the group and the mode on the storage
  side instead.
- Set `fsGroupChangePolicy: OnRootMismatch` beside it. Where Kubernetes applies
  `fsGroup` (a `local` PersistentVolume and most block volumes), it otherwise walks
  the whole claim at every start of the pod and gives every file the group with
  group read and write, the agent's `.treebind` too, which then has mode `2770`.
  With `OnRootMismatch` Kubernetes skips the walk once the root of the volume has the
  group and its mode, but the first mount of a root that does not match still walks
  once. The sync pod sets `OnRootMismatch` itself.
- After a walk, the agent takes `.treebind` back at its next start
  ([#313](https://github.com/mohanedmoh/treebind/issues/313),
  [ADR 0045](adr/0045-the-agent-takes-back-a-state-directory-that-a-walk-for-fsgroup-opened.md)):
  it closes it to the group again, as `chmod -R g-rwxs` would, without following a
  link, copies the files outside the object store into new ones, and then checks what
  is in the Git directory as always. The message of the check `GitDir` begins with
  `the agent took back .treebind, which a walk for an fsGroup had opened to group ...`.
  It does that only when the directories have exactly the mode that a walk gives
  them. While `.treebind` was open, a member of the group could change what is in it,
  and the content check does not catch everything: it could have moved the branch to
  a commit of its own, or added an entry to the index. Such a commit can no longer reach
  a path outside what the Treebind syncs: before every push the agent checks each commit
  that it would send, from where the repository says its branch is, and sends nothing
  when one changes a path outside `spec.paths` or `spec.repository.path`, a workflow
  directory such as `.github/`, or `.gitmodules` (`PushOutOfScope`,
  [ADR 0053](adr/0053-the-agent-pushes-only-commits-that-change-what-the-treebind-syncs.md)).
  Inside that scope it can still change what the synced files say, as the application
  can by writing them. Keep the walk rare with
  `OnRootMismatch`, and give the Treebind a `subPath`, so that the application does not
  mount `.treebind` at all ([where the agent keeps its Git directory](git-directory.md)).
- When the take-back refuses, the check `GitDir` fails with `GitDirUnsafe`, and the
  message names the file and what a walk does not make of it: a link, a file of another
  user, a file with a second name (a hard link) outside the object store or outside
  `.treebind`. Someone put it there while the directory was open. For a hard link the
  message names the other names in `.treebind` and gives the `find -inum` that lists the
  ones outside it: remove the name that was planted and keep the one that Git or the
  agent made, which for the config, `HEAD`, a ref or an object is its name in
  `.treebind/git`. Anything else that it names, remove. For an entry in `.treebind/git`
  you can instead empty `.treebind/git` for the agent to make it again, which loses the
  commits that were not pushed; for one in `.treebind/lock`, remove it while no sync pod
  of the claim runs. A `.treebind` that is open to the group in another
  way, such as `0770` or `2775`, is refused as before. To close one by hand, run, as
  UID 65532 (or the user the agent runs as), in a pod that mounts the claim:

  ```sh
  chmod -R g-rwxs "$MOUNT/.treebind"
  ```

  The check `GitDir` then passes, and the agent goes on by itself.
- A walk while the agent runs is not noticed until the agent starts again.
- Give the application a umask of 0002 as well, or have it create files with
  group write. With the default 0022 the agent cannot change what the
  application creates, even with the same group.

On a platform that assigns the user ID with group 0, such as OpenShift's
`restricted-v2`, do not set `fsGroup: 65532`, and do not set `fsGroup: 0` either:
`restricted-v2` refuses both. It gives a pod that sets no `fsGroup` the first group of
the range of the namespace, the annotation `openshift.io/sa.scc.supplemental-groups`,
so leave `fsGroup` out of your application's pod and out of `spec.agent`. Both pods of the namespace then share that group
on the volume, and the sync pod walks the claim for it only at its first start, by its `OnRootMismatch`. If you set one, take
a value of that range, the same for both pods.

See the Kubernetes documentation on
[configuring volume permissions](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/#configure-volume-permission-and-ownership-change-policy-for-pods)
for how `fsGroup` and `fsGroupChangePolicy` behave on your storage driver.

## Settings per distribution

What the sync pod needs from `spec.agent` depends on what the platform gives its pods. What this section says of a platform
comes from the platform's own documentation, which each part links. None of it was tested on the platform.

### SELinux

On a node that enforces SELinux, the sync pod and the application's pod need the same SELinux level to use the claim at once.
A pod that sets no level gets one of its own from the container runtime
([KEP 1710](https://github.com/kubernetes/enhancements/tree/master/keps/sig-storage/1710-selinux-relabeling#selinux-label-assignment)),
and the claim is labelled for the pod that mounts it, in one of two ways:

- **The runtime relabels every file of the claim** to the label of the pod when the pod starts. A pod with another label then
  loses access to the files, on the same node or on another, and the two pods lock each other out in turn. For the sync pod the
  check `Writable` fails (`NotWritable` or `WriteFailed`), although the owner and the mode of the directory allow the write.
  Kubernetes 1.35 and 1.36, with their defaults, do this for every claim that a Treebind takes, and 1.37 for a claim whose
  driver does not take the mount option below. `hostPath` and in-tree NFS volumes are not labelled.
- **The kubelet mounts the claim with the label** of the pod (`-o context`), from Kubernetes 1.37 on, when the pod has a level,
  its `seLinuxChangePolicy` is `MountOption` or not set, and the CSI driver of the claim says `seLinuxMount: true` in its
  CSIDriver, or the claim is an in-tree iSCSI or Fibre Channel volume
  ([efficient SELinux volume relabeling](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/#efficient-selinux-volume-relabeling)).
  A second pod on the same node with another label or none, or with the same label and the policy `Recursive`, stays in
  `ContainerCreating` until the first is gone, and its events say `FailedMount` with `conflicting SELinux labels of volume`.
  For the sync pod, `Ready` is `False` with `SyncPodNotReady`. A pod on another node is not held up. The kubelet does this on a
  node in permissive mode too. `kubectl get csidrivers -o custom-columns=NAME:.metadata.name,SELINUXMOUNT:.spec.seLinuxMount`
  lists the drivers that take it.

So give the sync pod the level of the application's pod, and set the same level on the application's pod if it has none. Set
only `level`: the rest of the label comes from the defaults of the node, and the CRD refuses a `user` and a `role` (above).
Pick a level that no other application uses, because all pods of one level can access each other's volumes
([the warning of the Kubernetes documentation](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/#discussion)).
If the application's pod sets `seLinuxChangePolicy: Recursive`, which Kubernetes asks for when pods of other labels, such as a
privileged one, use the same volume on a node, set it on the sync pod too:

```yaml
spec:
  agent:
    seLinuxOptions:
      level: "s0:c123,c456"   # the level of the application's pod
    # seLinuxChangePolicy: Recursive   # only when the application's pod sets it
```

On a node without SELinux, both fields do nothing. Kubernetes 1.35 keeps `seLinuxChangePolicy` by default, but a 1.35 cluster
that turns the feature gate `SELinuxChangePolicy` off drops the field from the pod, and the operator does not report that.

### A namespace that enforces the restricted Pod Security level

The sync pod is admitted without any setting in a namespace labelled `pod-security.kubernetes.io/enforce=restricted`, on any
cluster: the end-to-end tests run in such a namespace. The `baseline` and `restricted` levels allow `seLinuxOptions` with a
`level` and a `type` of `container_t`, `container_init_t`, `container_kvm_t` or `container_engine_t`, and no `user` or `role`
([Pod Security Standards](https://kubernetes.io/docs/concepts/security/pod-security-standards/)). That is all that the CRD
takes, so the SELinux options of `spec.agent` are admitted there.

### OpenShift

The SCC `restricted-v2`, which every authenticated user may use, gives a pod what it does not set from the annotations of its
namespace
([pre-allocated values](https://github.com/openshift/openshift-docs/blob/enterprise-4.20/modules/security-context-constraints-pre-allocated-values.adoc)):
the first user ID of `openshift.io/sa.scc.uid-range`, an `fsGroup` from `openshift.io/sa.scc.supplemental-groups`, and the
SELinux level of `openshift.io/sa.scc.mcs`. So the sync pod and an application of the same namespace that sets none of them,
both admitted under that SCC, get the same level and the same group, and share the claim:

- Turn on [any user ID](#any-user-id) (`agent.arbitraryUserID=true` of the chart), so that ssh has a passwd entry for the user
  that the pod is given.
- Leave `runAsUser`, `runAsGroup`, `fsGroup` and `seLinuxOptions` out of `spec.agent`, and out of the application's pod.
- If you set one, take a value that the namespace allows. A pod that asks for another one is admitted only under an SCC that
  allows it
  ([the examples](https://github.com/openshift/openshift-docs/blob/enterprise-4.20/modules/security-context-constraints-example.adoc)),
  which the sync pod is not given unless the service account `default` of the namespace may use one. Otherwise it is refused
  when it is made, and the events of the StatefulSet say `FailedCreate`.
- Give the sync pod the `seLinuxChangePolicy` of the application's pod when it sets one: OpenShift gives both pods a level, so
  the policy matters wherever the kubelet mounts the claim with the label.

### Nodes of your own that enforce SELinux

On nodes that run SELinux in enforcing mode, such as nodes of RHEL, Fedora or Rocky Linux set up that way, the runtime uses
SELinux to keep the pods apart only with its own setting on: `selinux = true` for CRI-O
([crio.conf](https://github.com/cri-o/cri-o/blob/main/docs/crio.conf.5.md)) and `enable_selinux = true` for containerd
([its CRI configuration](https://github.com/containerd/containerd/blob/main/docs/cri/config.md)), both `false` by default. With
it on, set the same `level` on the application's pod and in `spec.agent`, as [above](#selinux).

**Bottlerocket** runs SELinux in enforcing mode, which cannot be turned off
([its security features](https://github.com/bottlerocket-os/bottlerocket/blob/develop/SECURITY_FEATURES.md#selinux-enabled-in-enforcing-mode)).
"Every Kubernetes pod gets an MCS pair assigned automatically", and volumes such as Amazon EBS volumes are relabelled for the
pod when it starts, while `hostPath` and Amazon EFS volumes are not
([the SELinux changes of Bottlerocket 1.3.0](https://github.com/bottlerocket-os/bottlerocket/discussions/1747)). So on a claim of
EBS, set the same `level` on both pods. Bottlerocket recommends limiting the use of any SELinux label other than
`container_t`
([its security guidance](https://github.com/bottlerocket-os/bottlerocket/blob/develop/SECURITY_GUIDANCE.md#limit-use-of-privileged-selinux-labels)):
set only the level.

### GKE, EKS and AKS

- **GKE.** Autopilot nodes always run Container-Optimized OS
  ([node images](https://cloud.google.com/kubernetes-engine/docs/concepts/node-images)). Its security overview names seccomp and
  AppArmor among its features and does not mention SELinux
  ([Container-Optimized OS security](https://cloud.google.com/container-optimized-os/docs/concepts/security)). Whether its nodes
  have SELinux was not checked. Set nothing, unless the application's pod sets a level: then give the sync pod the same one.
- **EKS.** EKS publishes node images of Amazon Linux 2023 and of Bottlerocket
  ([Amazon Linux 2023 on EKS](https://docs.aws.amazon.com/eks/latest/userguide/al2023.html)). Amazon Linux 2023 runs SELinux in
  permissive mode by default, which logs a denial and does not enforce it
  ([SELinux modes of AL2023](https://docs.aws.amazon.com/linux/al2023/ug/selinux-modes.html)): set nothing, unless the
  application's pod sets a level, because the kubelet still mounts a claim with a label there. On Bottlerocket nodes, see above.
- **AKS.** A node pool runs Ubuntu unless it is told otherwise
  ([node images](https://learn.microsoft.com/en-us/azure/aks/node-images)), and the security guidance of AKS names AppArmor and
  seccomp ([cluster security](https://learn.microsoft.com/en-us/azure/aks/operator-best-practices-cluster-security)). Whether
  Ubuntu nodes of AKS have SELinux was not checked: set nothing, unless the application's pod sets a level. Azure Container Linux
  runs SELinux in enforcing mode by default
  ([its security features](https://learn.microsoft.com/en-us/azure/azure-linux/azure-container-linux-security-features)): on such
  a node pool, set the same `level` on both pods. Whether its runtime gives each pod a level of its own was not checked.

## What the agent checks of the volume

When the sync pod starts, the agent checks that it can write to the volume as the
user above: it creates, writes to and removes a hidden file at the mount point of
the claim (the check `Writable`). A claim that is mounted read-only fails it with
`ReadOnlyVolume`, a directory that the agent's user cannot write to with
`NotWritable`, a volume that is full or over its quota with `InsufficientSpace`
([room on the claim](git-directory.md#room-on-the-claim)), and any other failure with `WriteFailed`. The message of
`NotWritable` names the user, and the owner and mode of the directory. The agent
stays up and checks again, with a longer wait each time up to a minute, so it
carries on once you put the volume right. The operator shows a failed check in the
condition `Synced` ([the conditions](agent-status.md#synced), [the checks of the
report](agent-status.md#what-the-report-holds)).

The hidden file is named `.treebind-preflight-`, then the name of the sync pod, an
underscore and a random number. A sync pod that is killed between the create and the
remove leaves it behind, and the next start of a pod of the same name removes it before
it checks. It removes only such files of its own name, and only regular files: not those
of another pod, which may be checking at that moment, and not a link or a directory.
Without a `subPath` the file is in the synced directory, and the agent never commits a
file whose name starts with `.treebind-preflight-` at the top of it.

Git's refusal of a directory that another user owns does not stop the agent: every
Git command of the agent sets `safe.directory` to the work tree of the checkout,
and to nothing else
([ADR 0013](adr/0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md)).
