# 0084. The agent runs in the pods of an application that asks for it with a label

- Status: accepted
- Date: 2026-12-20
- Issue: #114
- Extends: [ADR 0003](0003-reserved-placement-and-agent-fields.md), whose reserved value `sidecar` it makes work
- Supersedes: the part of [ADR 0041](0041-what-the-breaking-release-before-beta-changes-in-the-api.md) that takes `sidecar` out of
  `spec.placement.mode`
- Extended by: [0085](0085-the-operator-makes-the-certificate-of-its-webhook-in-memory-and-may-update-one-configuration.md), which
  says how the webhook of this record is served

## Context

`spec.placement.mode: sidecar` has been in the API since [ADR 0003](0003-reserved-placement-and-agent-fields.md) and did nothing:
`SpecSupported` said so. ADR 0041 takes the value out at the breaking release, because a beta should not accept a value that does
nothing, and says it can come back when it works. It works now, for two reasons that the standalone mode cannot answer. A claim of
`ReadWriteOncePod` is used by one pod, so no separate sync pod can share it, and the operator refuses such a claim
(`ReadWriteOncePodClaim`). And an application may want its sync to be a part of its own pods, as a Job does (FR-13, FR-27).

## Decision

**The value `sidecar` stays in `spec.placement.mode`.** The row of ADR 0041 that removes it, and the line of its migration notes
that refuses a manifest with it, are withdrawn. Nothing else of that record changes.

**A pod asks for the agent with a label, and nothing else does.** The label is `<group of the API>/treebind` (today
`treebind.example.org/treebind`), and its value is the name of a Treebind. The webhook reads the Treebind of that name in the
namespace of the request, which the API server sets and the metadata of the pod cannot change. The selector of a Treebind is not used,
so that a person who may create a Treebind cannot put a container, with a mounted credential, into the pods of other people.

**The agent is added as a native sidecar.** An init container with `restartPolicy: Always`, which the three supported versions of
Kubernetes have, before the init containers of the pod and after one that writes the passwd entry ([ADR 0042](0042-the-sync-pod-can-write-a-passwd-entry-for-its-user-in-an-init-container.md)).
It has the container, the environment and the volumes of the sync pod, from one function that both modes call, so that they cannot
drift, with these differences: its own status port, 18080; a liveness probe and no readiness or startup probe, so that a pod is never
unready because of its sync (R-45) and a standby that waits for the writer lock is not taken for a fault; an empty directory over the
place of the service account token, so that it holds no Kubernetes credential in either placement ([ADR 0011](0011-the-agent-status-endpoint.md));
and Secrets and ConfigMaps that are optional, so that a name that is wrong does not keep the application in `ContainerCreating`.
Of `spec.agent`, the user, the group and the resources are the agent's, and the rest of what it says about a pod is the pod's, since the
application's author owns the pod. A `fsGroup` of the Treebind that differs from the pod's is not applied silently: the pod gets no agent.

**The webhook never denies a pod.** A pod that carries the label and cannot have the agent is admitted as it was, with a warning that
`kubectl` shows and the reason in the annotation `<group>/sidecar-declined`: no Treebind of that name, a Treebind that is not in the
mode `sidecar` or that the operator refuses, a pod that does not mount the claim or mounts it read-only or as a block device, `hostNetwork`,
Windows, user 0 where the agent has none of its own, a different `fsGroup`, a container that declares the status port, a name that the agent adds
to the pod, or a sidecar that could not be made. A bug of the operator
does not deny one either. `failurePolicy` is `Ignore`, so an outage of the operator, or of the path to it, starts the pods of the
application without an agent, and the operator says so: `Ready` is `False` with `PodsWithoutSidecar`, which names the pods, and
`NoAgentPod` when none runs. `Fail` would let an outage of the operator stop every application that has the label.

**In this mode the operator makes no StatefulSet and no Service.** A StatefulSet of an earlier mode that the Treebind controls is scaled to no pod,
since a sync pod that stays holds the writer lock, and for a `ReadWriteOncePod` claim the claim itself. The StatefulSet and its Service stay, with no
pod, and a change back to `standalone` puts the replica back. The operator touches no StatefulSet that the Treebind does not control, and deletes
none. It lists the pods that carry the label, calls each running agent on port 18080 as it calls a sync pod ([ADR 0015](0015-the-operator-reads-the-agents-status.md)),
and takes the report of the one that holds the writer lock as the report of the Treebind. When none holds it, the first pod by name that answers speaks. The
agents of the other pods wait for the lock as they do today ([ADR 0012](0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)), so one is active and the
rest are standby. `ReadWriteOncePodClaim` does not apply to this mode.

## Not taken

- **Edit the Deployment or the Job.** It fights Argo CD, Flux and the like, and needs the right to write every kind of workload.
- **A snippet to copy, and no webhook.** The environment of the agent is an internal contract, long and changing, and a copy drifts.
- **The selector of the Treebind picks the pods.** See above.
- **A plain container.** A container that is not a native sidecar holds the pod of a Job from completing, and starts with the application and
  not before it.
- **`failurePolicy: Fail`.** See above.

## Consequences

- The credentials of a Treebind are mounted into a pod that the application's author runs. The container of the agent mounts them, and so can
  anything that shares its user or its process namespace, or that mounts its volumes by name, and whoever may `exec` into the pod can read them,
  which for a sync pod only the administrators of the namespace could. The threat model has the row (W-1).
- The operator cannot replace the agent of a pod: it is what the webhook added when the pod was made. A new agent image, a changed spec
  and an upgrade reach a pod when it is made again, and until then `Synced` says `AgentOutdated`. `docs/sidecar.md` says so.
- Not in this version: more than one Treebind in a pod, an injection into a pod that exists, a pod that mounts the claim twice, and a field
  of the Treebind that decides the label. The breaking release ([#308](https://github.com/mohanedmoh/treebind/pull/308)) has to keep the value `sidecar`:
  its draft still removes it, and has to drop that row when it is rebased.
