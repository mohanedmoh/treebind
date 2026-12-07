# 0063. The sync pod takes its SELinux options and change policy from spec.agent

- Status: accepted
- Date: 2026-12-07
- Issue: #82
- Extends: [ADR 0044](0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md), which applies `spec.agent` to the
  sync pod, with two fields of the pod security context

## Context

#82 is for R-34: SELinux labels or a pod security profile stop the sync pod from writing the claim. Its mitigations are to pass
`seLinuxOptions` through, a preflight write test, settings per distribution, and an end-to-end test in a restricted namespace.
The agent's check `Writable` is the preflight test ([the pod security page](../pod-security.md#what-the-agent-checks-of-the-volume)),
and the end-to-end suite runs in a namespace that enforces `restricted`. `runAsUser` and `runAsGroup` (ADR 0044) and `fsGroup`
([ADR 0061](0061-the-operator-applies-spec-agent-fsgroup-and-every-sync-pod-says-onrootmismatch.md)) are in `spec.agent`. What was
left is SELinux, and what to set on each platform.

What was found, in the Kubernetes documentation
([SELinux in "Configure a Security Context"](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/#assign-selinux-labels-to-a-container)),
[KEP 1710](https://github.com/kubernetes/enhancements/tree/master/keps/sig-storage/1710-selinux-relabeling) and the source of
Kubernetes at `release-1.35` and `release-1.37`. None of it was run on a node with SELinux.

- **The label of a pod.** A pod has the label of its `seLinuxOptions`. Without them, "the container runtime will allocate a new
  unique SELinux label and assign it to a pod (container) by itself" (KEP 1710). The runtime does that only with its own setting
  on: `selinux` of CRI-O and `enable_selinux` of containerd, which are both `false` by default
  ([crio.conf](https://github.com/cri-o/cri-o/blob/main/docs/crio.conf.5.md),
  [containerd's CRI configuration](https://github.com/containerd/containerd/blob/main/docs/cri/config.md)).
- **How a claim gets the label.** Either the container runtime relabels every file of the volume to the label of the pod when the
  pod starts, or the kubelet mounts the volume with `-o context=<label>` and nothing is relabelled. With the relabel, a second pod
  with another label relabels the files again, and the first pod "loses access to data on the volume (i.e. it will get `EPERM`
  to all OS calls)", on the same node or on another (KEP 1710, "Conflicts with other Pods"). With the mount option, a second pod
  with another label on the same node "will fail to start and will be `ContainerCreating` until all Pods with other SELinux
  labels that use the volume are deleted" (the Kubernetes documentation); on another node it runs. The kubelet records the
  `Warning` event `FailedMount` with `conflicting SELinux labels of volume` on that pod (`desired_state_of_world.go` and
  `kubelet.go`). The kubelet labels no `hostPath` and no in-tree NFS volume (KEP 1710).
- **When the kubelet uses the mount option.** For a claim, a pod with a level in its pod security context or in every container
  that mounts the claim, the change policy `MountOption` or none, and a volume of the in-tree iSCSI or Fibre Channel plugins or of
  a CSI driver whose CSIDriver says `seLinuxMount: true` (the Kubernetes documentation). And only for the volumes that the feature
  gates allow (`pkg/features/kube_features.go`): `SELinuxMountReadWriteOncePod` (on since 1.28, GA in 1.36) allows only
  `ReadWriteOncePod`, which a Treebind refuses, and `SELinuxMount` (beta and off from 1.33 to 1.36, GA and on in 1.37) allows the
  others. So on Kubernetes 1.35 and 1.36 with their defaults the runtime relabels every claim that a Treebind takes and that
  takes labels, and from 1.37 on the kubelet mounts the claims of such drivers with the label.
- **The change policy.** `seLinuxChangePolicy` of the pod security context is `MountOption`, the default, or `Recursive`, which
  keeps the pod's volumes off the mount option. Its gate `SELinuxChangePolicy` is alpha in 1.32, beta and on in 1.33, and GA and
  locked on in 1.36, so the API server of 1.35, the oldest that the chart takes, keeps the field by default. A 1.35 cluster that
  turns the gate off drops the field from the pod, and the operator does not report that. The kubelet reads it only for
  a pod with a level (`GetMountSELinuxLabel` in `pkg/volume/util/selinux.go`). Two pods on one node with the same level and two
  policies want the claim mounted in two ways, and the second waits as for two levels (KEP 1710). The field's own reference says:
  "All Pods that use the same volume should use the same seLinuxChangePolicy, otherwise some pods can get stuck in
  ContainerCreating state." The Kubernetes documentation asks for `Recursive` when pods with different labels share a volume on a
  node, such as a privileged pod and an unprivileged one.
- **Where the sync pod runs.** For a `ReadWriteOnce` claim it runs on the node of the application
  ([where the sync pod runs](../storage-support.md#access-modes-and-where-the-sync-pod-runs)), so two pods on one node is the
  usual case. The sync pod mounts the whole claim, with no `subPath`.
- **SELinux enabled.** The kubelet takes SELinux as enabled when `selinuxfs` is mounted (`GetEnabled` of `go-selinux`), which a
  node in permissive mode has too: the mount option and its conflicts hold there, while a relabel locks nobody out, since a
  permissive node logs a denial and does not enforce it.
- **Pod Security Standards.** Baseline, and so restricted, allow a `type` of `container_t`, `container_init_t`, `container_kvm_t`
  or `container_engine_t`, and no `user` or `role`, and leave the level free
  ([Pod Security Standards](https://kubernetes.io/docs/concepts/security/pod-security-standards/)). They say nothing of the change
  policy.
- **OpenShift.** `restricted-v2` has the SELinux strategy `MustRunAs` without a level: admission takes the level from the
  annotation `openshift.io/sa.scc.mcs` of the namespace
  ([pre-allocated values](https://github.com/openshift/openshift-docs/blob/enterprise-4.20/modules/security-context-constraints-pre-allocated-values.adoc)),
  and a pod that names a level is admitted only under an SCC that allows it
  ([the examples](https://github.com/openshift/openshift-docs/blob/enterprise-4.20/modules/security-context-constraints-example.adoc)).
  So the pods of a namespace that are admitted that way have one level, as KEP 1710 says of OpenShift.
- **What a person sets.** The options have four fields, and the Kubernetes documentation says "Usually you only need to set
  the `level` section". It warns that all pods with the same MCS label can access the volume.

## Decision

- **`spec.agent.seLinuxOptions`** is copied into the pod security context of the sync pod, so that every container has it, the
  `passwd` init container too. It is not set on a container: no container of the sync pod sets options of its own, and the
  kubelet takes a level of the pod. Options that set nothing change nothing.
- **`spec.agent.seLinuxChangePolicy`** goes into the pod security context as it is set, with options or without, because a
  platform such as OpenShift gives the pod its level after the operator has written the template. It is added because the API
  server of 1.35 keeps it, and because an application that needs `Recursive` could not have a sync pod beside it without it,
  from 1.37 on, on a claim whose driver takes the mount option.
- **The CRD takes only what Pod Security baseline allows.** Three CEL rules on `seLinuxOptions` refuse a `user`, a `role`, and a
  `type` other than `container_t`, `container_init_t`, `container_kvm_t` and `container_engine_t`; an empty string counts as not
  set, and the level is free. `seLinuxChangePolicy` takes `MountOption` and `Recursive` only. All of it is refused when the
  Treebind is applied, in every namespace, also one that enforces no Pod Security level. That is the rule of ADR 0044: the sync
  pod keeps `runAsNonRoot`, no capabilities, no privilege escalation and the `RuntimeDefault` seccomp profile, and `spec.agent`
  does not loosen them, which is why the annotations that would take over the profile are left out. A type such as `spc_t`,
  with which a container "can access any file on the host, regardless of its SELinux label" (KEP 1710), would loosen the pod
  more than those annotations. And a rule of the CRD can be loosened in a later release without breaking a Treebind, while a
  rule added later would refuse manifests that the release before took. What the rules leave is checked by the admission of the
  namespace when the pod is made, which shows as `FailedCreate` in the events of the StatefulSet, such as an SCC of OpenShift
  for a level outside the namespace's (ADR 0044).
- **Nothing else of the pod security context is added.** Not `supplementalGroups`: the `fsGroup` of `spec.agent` already gives
  every container one supplementary group, and the claim is shared through one group. Not the seccomp or AppArmor profile and not
  `runAsNonRoot`: what the operator sets stays, as ADR 0044 decided.
- **`SpecSupported`** does not report the two fields: both are applied.
- **[The pod security page](../pod-security.md#settings-per-distribution)** says to give the sync pod the level and the policy of
  the application's pod, on a node that enforces SELinux, unless the platform gives both pods the same level, and what each
  platform needs, from the platform's own documentation.

## Consequences

- A Treebind that sets neither keeps its pod template and its hashes. The golden file holds the three templates that it held, as
  they were, and one of a Treebind that sets both. A Treebind that sets a level, a type or a policy gets a new template, and its
  sync pod is replaced once, as for any field of `spec.agent`; `seLinuxOptions: {}` changes nothing.
- On a node that enforces SELinux, a sync pod and an application with two levels lock each other out of the claim, by relabels
  or by the mount option, until they are given the same one. The agent's check `Writable` fails for the sync pod that lost access
  (`NotWritable` or `WriteFailed`); a sync pod that waits for the mount stays `0/1` with `SyncPodNotReady`, and its events say
  `FailedMount` with `conflicting SELinux labels of volume`.
- On OpenShift the sync pod and an application of the same namespace get the same level without the field, as before.
- Whoever may create a Treebind chooses the SELinux level of the sync pod and one of the four types, in every namespace, and no
  more: what a namespace that enforces baseline or restricted allows. The sync pod keeps `runAsNonRoot`, no capabilities, no
  privilege escalation and the `RuntimeDefault` seccomp profile.
  [The permissions page](../rbac.md#what-a-treebind-chooses-for-its-sync-pod) says so.
- An application whose own pod runs with a user, a role or another type, such as `spc_t`, cannot give the sync pod that label.
  For a privileged pod beside unprivileged ones on a volume, the Kubernetes documentation asks for `Recursive`, which the CRD
  takes. Should a case need more, a later release can loosen the rules.
- A level shared with the application gives the sync pod access to what SELinux keeps for that level, which is the point of it.
- Nothing here was run on a node with SELinux, on OpenShift, on Bottlerocket, or on Kubernetes 1.37 with a driver that takes the
  mount option. The unit tests hold where the fields go, and the API server of the test environment (1.37.0) took a StatefulSet
  with a level and `Recursive`. The schema tests apply the rules of the CRD to that API server: it refused a user, a role, the
  type `spc_t`, an empty policy and one that Kubernetes does not know, and took a level alone and each of the four types.
