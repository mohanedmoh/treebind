# 0061. The operator applies spec.agent.fsGroup, and every sync pod says OnRootMismatch

- Status: accepted
- Date: 2026-12-06
- Issue: #96
- Supersedes in part: [ADR 0044](0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md), which leaves `fsGroup`
  out of what the operator applies and has `SpecSupported` report it
- Extends: [ADR 0045](0045-the-agent-takes-back-a-state-directory-that-a-walk-for-fsgroup-opened.md), whose take-back follows
  the walk of the sync pod's own `fsGroup` too

## Context

ADR 0044 applied every field of `spec.agent` to the sync pod but `fsGroup` and `resources.claims`, and left `fsGroup` until the
agent could keep its state directory private on a claim that the kubelet walked for one. ADR 0045 has the agent take that
directory back after a walk, and left to #96 the applying of `fsGroup` and the change policy that goes with it. FR-28 asks for
`fsGroup`; R-36 is the risk that a slow change of the ownership of the whole claim delays or kills the sync pod, with
`fsGroupChangePolicy: OnRootMismatch` as the planned mitigation.

What was known, from ADRs 0007, 0044 and 0045 and the Kubernetes API:

- **What an fsGroup gives the pod.** It is a supplementary group of every container of the pod, init containers too, on any
  volume. On a volume to which Kubernetes applies it, a `local` PersistentVolume and most block volumes and not `hostPath`,
  kind's `local-path` or most NFS, the kubelet also walks the volume when it mounts it into the pod, and gives every file the
  group with group read and write, and every directory group search and setgid. With the default policy `Always` it walks at
  every mount; with `OnRootMismatch` only while the root of the volume does not have the group, those bits and setgid. The
  policy has no effect on the Secret, ConfigMap and `emptyDir` volumes of the pod, which are small and made for the pod.
- **What a walk does to the agent.** It opens `.treebind`, `.treebind/git` and `.treebind/lock` from 0700 to 2770, and the agent
  takes them back at its next start (ADR 0045). The walk of the sync pod's own mount comes before the agent starts, so the
  directory is open from the walk to the take-back, while the application may run. With `Always` that is every start of the
  sync pod; with `OnRootMismatch` it is the first start on a claim whose root does not have the group, a start after the group
  changed, and a start after another pod walked the claim for another group or someone changed the root.
- **What a walk costs.** It visits every file of the claim, and the containers do not start until it is done: minutes on a
  claim of many files (R-36). The change time of every file moves, so Git and the agent's scan read each file once more after
  it, and find it the same (ADR 0044).
- **Where an fsGroup comes from.** Not only from `spec.agent`. OpenShift's `restricted-v2` gives a pod that names no `fsGroup`
  the first group of the range of the namespace when it admits the pod, after the operator has written the template ([the pod
  security page](../pod-security.md#what-the-volume-needs)). The policy of such a pod is the default `Always`, so on a volume that
  applies `fsGroup` every start of a sync pod walks the claim and opens `.treebind`, without anything in `spec.agent`.
- **The user and the group.** An `fsGroup` changes neither the user nor the primary group of the pod: a `runAsUser` without a
  `runAsGroup` still runs in group 65532 (ADR 0044), and the passwd init container still comes with a `runAsUser` other than
  65532 (ADR 0042), and with the setting of the operator. A file that the agent makes in a setgid directory, as a walk leaves
  them, takes the group of the directory; elsewhere, as on a volume that ignores `fsGroup`, the primary group of the agent.
- **The SSH key and the token** are Secret files of root, with mode 0444 (ADRs 0007 and 0049). With an `fsGroup` they get the
  group and stay root's, and OpenSSH loads a key of root whatever its group and mode (ADR 0007).
- **On a platform that gives the IDs**, a group outside the range of the namespace is refused when the pod is made, as a
  priority class that does not exist is: the StatefulSet's events say `FailedCreate` (ADR 0044).
- **Why `0` is allowed.** `runAsNonRoot` refuses the user 0, and a group is not a user: with `fsGroup: 0` the pod is still
  not root, its root file system is read-only, and it can write only the volumes that it mounts. Group 0 is the group that a
  platform which gives arbitrary user IDs gives to what such a user makes, so a claim that the application made there is open
  to it. What `0` also does is give the files of the claim the group 0 on a volume that applies `fsGroup`, which opens them
  to every pod that mounts the claim in group 0, the consequence that the last bullet below states for any group.
- **A field of the API for the policy** would let a Treebind ask for `Always`, the only other value. What that would give is a
  walk at every start that gives the group to what was made since without it, at the price of opening `.treebind` at every
  start and of the time of the walk. The application's own pod can ask for `Always` where that is wanted, and the
  application's umask of 0002 makes it unneeded.

## Decision

- **The operator applies `spec.agent.fsGroup`** as the `fsGroup` of the pod security context, `0` included. It changes nothing
  else of the pod: the user, the group and the passwd init container are what they are without it. `SpecSupported` no longer
  reports it, and `resources.claims` is the one field of `spec.agent` that it reports.
- **Every sync pod says `fsGroupChangePolicy: OnRootMismatch`**, with an `fsGroup` of `spec.agent` and without one. The operator
  cannot see an `fsGroup` that a platform adds after it has written the template, and a pod without an `fsGroup` does not read
  the policy. No field of the API is added for it.
- **The documentation says to give the sync pod the group of the application**, through `spec.agent.fsGroup`, or neither of them
  one on a platform that gives one to both. Two pods that mount the claim with two groups walk it in turn, each at its start
  after the other's, and each walk opens `.treebind` again.

## Consequences

- The template of every sync pod changes at the upgrade to this release, which replaces each sync pod once, a few at a time
  (ADR 0060), as the new agent image does anyway; with a pinned agent image too. The golden file of the templates holds the
  policy, and the `fsGroup` of the Treebind that sets every field.
- A Treebind that set `spec.agent.fsGroup` before gets it at the upgrade. On a volume that applies `fsGroup`, the first mount of
  its new sync pod walks the claim, which takes as long as the claim is large, and opens a `.treebind` that is there for the
  agent to take back, with what ADR 0045 says that leaves open. Later starts do not walk while the root keeps the group.
- On OpenShift, and wherever an admission gives the pod an `fsGroup`, the sync pod walks the claim at its first start on it and
  not at every start, and the agent takes `.treebind` back that once.
- What the application makes later without group write is not given it by a start of the sync pod. The pod security page
  asks for a umask of 0002 in the application, or `Always` on the application's pod where that is not possible.
- On a volume that ignores `fsGroup`, `spec.agent.fsGroup` is only a supplementary group: the agent may write the files of that
  group that have group write, as on an NFS export that gives the group on the server. What the agent makes outside a setgid
  directory has its primary group there, and `runAsGroup` set to the same group gives it that group.
- A walk while the agent runs, by the application's pod with another group, is still not noticed until the agent starts again
  (ADR 0045).
- A run by hand, which no test of the suite repeats, on a kind cluster with a `local` PersistentVolume on a directory of root with mode 0755, and the operator and the agent of
  this change, a Treebind with `runAsUser: 1000` and `fsGroup: 2000` got a sync pod with both, the policy and the passwd init
  container. Its first mount walked the claim: the root went to `root:2000` with mode 2775, and a file of root with mode 0600
  to 0660. The agent wrote to the claim through the supplementary group (`groups [2000 65532]`), made `.treebind` 2700 in the
  group, passed `GitDir` without a take-back and cloned over ssh with the key of mode 0444. A new sync pod did not walk the
  claim: the file of root kept the mode 0600 that it was given after the walk. A change of `fsGroup` to 3000 walked the claim
  once more, the agent took `.treebind` back (19 directories and 14 files closed, 10 files copied) and reopened the checkout,
  and the pod after that did not walk. `SpecSupported`, `Synced` and `Ready` were `True`.
- Whoever may create a Treebind may give every file of the claim, on a volume that applies `fsGroup`, a group of their choice
  with group read and write. The sync pod already writes the files of the claim; the group opens them to every other pod that
  runs in it and mounts the claim. [The permissions page](../rbac.md) says so.
