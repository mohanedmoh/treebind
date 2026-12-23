# 0096. A suspended Treebind has no sync pod, and says when its claim is free

- Status: accepted
- Date: 2026-12-23
- Issue: #480

## Context

Some work on a volume needs it to itself: a restore, a move to another storage class, an upgrade of the application that rewrites its
files. The sync pod holds the claim and writes to it, and there was no way to stop it for a while. Deleting the Treebind stops it and
keeps the data, but its settings have to be kept elsewhere and applied again. The operator sets a StatefulSet that is scaled by hand back,
and a long interval stops the pulls and not the commits.

## Decision

**`spec.suspend: true` scales the sync pod to none and changes nothing else.** The StatefulSet, its Service, the claim and the state
directory on it stay. Taking the field off starts the pod again, and it goes on as after any restart. With `direction: bidirectional`, what
the application changed meanwhile is committed, and a file that changed on both sides follows `spec.sync.conflictPolicy`.

**The pause is the first thing that the operator does, and the only one.** It does not bring the Service or the template of a suspended
Treebind up to date, so nothing that is wrong with either keeps the pod running. The write that puts the replica back brings the current
template with it. So an upgrade of the operator leaves a suspended Treebind alone: it takes no place among the sync pods that are replaced a
few at a time ([0060](0060-the-operator-replaces-the-sync-pods-a-few-at-a-time-for-a-change-of-its-own.md)), gives back one that it had, and
asks for nothing of the budget of its Git host
([0091](0091-the-operator-gives-the-agents-of-a-git-host-a-floor-under-their-pull-interval.md)).

**`Ready` has two reasons, `Suspending` and `Suspended`, and `Suspended` is a promise that nothing of this Treebind can write to the claim.**
Whoever restores a volume waits for it and then writes over the files, so a wrong one costs data. The operator says it only after it has
asked the API server itself, and not its cache, for three things, in this order:

1. The StatefulSet has no replica, and its controller has seen that and counts no pod. From then on no new pod is made.
2. There is no sync pod. The controller counts from a cache of its own, so the pod is asked for too.
3. No pod of the application has the container of the agent. One that was made in the mode `sidecar` keeps it until it is made again, also when
   the mode was changed and the pause was asked for in one edit.

When one of the three cannot be read, `Ready` says `ReconcileFailed`, and so it does for a StatefulSet of that name that the Treebind does not
control. At the end of the pause the operator takes `Suspended` back in the status before it starts the pod, so that an old one is never read
while the pod starts. Both reasons come before what is wrong with the spec or the claim, because the pause is asked for to free the claim.

**Everything that comes from the agent or the claim is `Unknown` with `Suspended`**, `VolumeReady` too: the claim may be taken away and made
again during the pause, and that is no fault to call a person for. The time that the Treebind was last seen in sync has no series during
the pause and starts again at its end. So the alerts that sites have copied from the documentation stay quiet as they are.

**A delivery of the webhook of the Git host is answered with 204 and dropped**, because the first pull after the pause gets what was pushed.
An error would be counted against the webhook by the Git host, and GitLab switches one off after errors that repeat. The signature is not
checked: only the agent has the secret, and the operator reads no Secret (NFR-21).

**The field is refused with `spec.placement.mode: sidecar`**, by the schema. The agent is then a container of the application's own pod,
which the operator cannot take out. Scaling the application to no pod frees the claim.

## Consequences

- A pause is not a flush. An edit that has not settled, or a commit that is not pushed yet, waits on the claim until the pause ends.
- Another Treebind that names the same claim is not paused.
- A pod on a node that does not answer keeps the Treebind at `Suspending`. Nobody knows whether it still writes, so nothing says that
  the claim is free.
- A suspended Treebind costs the API server three small reads at each reconcile, which comes about every 30 seconds while it is `Suspending`.
- What is wrong with the spec, the claim or the Service is said when the pause ends, and not during it.
- Whoever sends a delivery with any signature learns from the 204 that the Treebind is suspended, where a wrong signature is
  answered with 401 otherwise.
- A release that does not have the field starts the pod again after a rollback.
- A pause that somebody forgot raises no alert of the documentation. The page of the metrics has an expression for it.

## Not here

- **A pause of only the commits or only the pulls.** Neither frees the claim, and `spec.sync.direction: pull` stops the commits.
- **An end of the pause at a set time.** Whoever sets the field can set it back, also from a CronJob.
