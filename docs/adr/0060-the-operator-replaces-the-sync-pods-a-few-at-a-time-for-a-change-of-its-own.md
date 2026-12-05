# 0060. The operator replaces the sync pods a few at a time for a change of its own

- Status: accepted
- Date: 2026-12-04
- Issue: #87
- Extends: [0015](0015-the-operator-reads-the-agents-status.md), [0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md)

## Context

R-31: an upgrade of the operator replaces every sync pod at once. Each Treebind has a StatefulSet of one pod, and the
operator writes its pod template when the hash of the template that it would write differs from the hash on the
StatefulSet (`treebind.example.org/template-hash`). A release changes the agent image, so the first pass of the new
operator over each Treebind rewrites every template, and the StatefulSet controller replaces every pod. Every sync stops
together, every node pulls the new image together, every agent asks its Git host when it starts, and an agent image that
does not work breaks every Treebind before anyone can look.

What goes into the template, read from `desiredStatefulSet` and the code it calls:

- the spec of the Treebind;
- the agent image, which a release changes on purpose;
- the settings of the operator: `AGENT_ARBITRARY_USER_ID`, and the issuer and the subject of the operator's token, which
  come from `--status-issuer` and `--status-subject` or from the cluster and the service account that the chart names;
- the access modes of the claim, for the affinity of `spec.placement.appSelector`;
- the code of the release: the variables, the probes, the security context, the volumes and their order.

Nothing in it names the version of the operator: the labels are the name of the Treebind and fixed words, and there is no
annotation. The templates that the newest release, 0.0.1-alpha.7, and alpha.6 make for the same Treebinds with the same
image are byte for byte the ones of this change. The hash is of the JSON of the template, so the risk that is left is a
change that nobody meant: a new field, another order of the variables, or a new version of `k8s.io/api` that writes a field
in another way. The version of `k8s.io/apimachinery` that the operator builds with leaves `creationTimestamp` out of the
JSON; one that wrote `null` for it, as older ones did, would replace every sync pod with nothing to say why.

## Decision

**The template changes only on purpose.** `TestThePodTemplateChangesOnlyOnPurpose` holds the templates of three Treebinds
(the smallest, one with every setting of the spec that reaches the template, and the smallest with any user ID), with fixed
settings, to `internal/controller/testdata/pod-templates.json`, and fails on any change with the first line that differs and
what to do: say it in the upgrade notes, and write the file again with `UPDATE_GOLDEN=1`.

**A change of the operator's own replaces at most N sync pods at a time.** A change of the template is the operator's own
when the StatefulSet is there, its pod is ready, and its template is of the current spec: the annotation
`treebind.example.org/template-generation`, which every pass that goes through writes, names the generation of the Treebind.
A pass that could not read the claim, and so kept the affinity that the StatefulSet had, leaves it as it was: what the spec
says of the placement is not written yet. The generation that the status has observed would not do: the reconcile writes it
also after a pass whose write failed, so a change of the spec that failed once would then wait for its turn, and the poller
would take the reports of the pod of the spec before for reports of this one. That covers a new agent image, a new setting,
the code of a new release, and a change of the access modes of the claim. Such a change is written when fewer than N other
sync pods are being replaced for one, and waits otherwise. A change of the spec, the change of a Treebind whose sync pod is
not ready, and a new Treebind are written at once and do not count: the person who changed the spec waits for it, a pod that
is not ready takes no sync away when it is replaced, and a new Treebind has nothing to replace. Such a write over a
replacement that is under way keeps its time, since the template that it writes carries the operator's change still and its
pod is not ready: the replacement ends as any other does, when the pod is ready or the time is past. A new issuer or subject
of the operator's token is written at once as well: the agent checks the token against the ones of its template, so a pod
that waited would refuse the operator, and every Treebind that waits would be `AgentUnreachable` and its sync unseen.

N is `--agent-max-unavailable` (`AGENT_MAX_UNAVAILABLE`, the chart value `agent.maxUnavailable`), 1 by default, and 1 or
more. One at a time is what a DaemonSet does by default, and it is what limits the harm of an agent image that does not
work to one Treebind at a time. The cost is time: a sync pod takes about its interval and a minute to be replaced, so 100
Treebinds take an hour or two, and a cluster of many raises N.

**A replacement counts until its pod is ready, or for 5 minutes and the sync interval of its Treebind.** The StatefulSet
controller makes the revision of the new template the current one once its pod is ready, which the agent is after its first
pull, up to one interval after it started. At most 10 minutes of the interval count: the CRD does not bound it, so one
Treebind that pulls once a day would hold back the others for a day, and an interval near the largest duration would make
the time overflow into the past and not count at all. 10 minutes is more than the intervals of the Treebinds that sync, and
the pod of one that pulls less often is ready later. When the pod is not ready in that time, the operator records the
`Warning` event `SyncPodReplacementLate` on the Treebind and stops counting it, so that one Treebind whose repository does
not answer does not hold back the others for ever. When the replacement begins, it records the `Normal` event
`SyncPodReplacementStarted`. `Synced` turning `True` again is not waited for: it comes from the same first pull, up to 30
seconds later by the poll.

**The state is on the StatefulSets.** A replacement that counts has the annotation `treebind.example.org/replacing-until`
with the time it counts until. Only the StatefulSet <name>-sync of a Treebind that controls it counts, while that Treebind
is there with the UID that the reference names, and only a time that the operator can have set, no later than its longest
bound and a minute for the clocks of two replicas from now: anyone who may write a StatefulSet in a watched namespace can
put the label of the operator and the annotation on it, and would otherwise hold a place for as long as they like. Someone
who may write the StatefulSet of a Treebind of their own can still hold one place by writing the time again before it
passes, for as long as they keep doing it. The count is of the StatefulSets of the operator in the cache that have a time
that is not past and whose replacement is not done, which an operator that restarts or another replica that takes the lead
reads the same: only the leader reconciles, and the old leader has stopped before the new one starts (ADR 0014). The process
keeps two things in memory, and loses nothing when it loses them. The replacements that it wrote count from the write on,
until its cache shows the template that it wrote, so that the pass after a write does not take the same place, and a write
that fails gives back only the place that it took: a pass can come before the cache shows the write of the pass before it,
and its own write then fails on the conflict. And the Treebinds that wait, in the order in which they began to wait, so that
the end of a replacement (its pod of the new template is ready, its time is taken away, or its StatefulSet is deleted with
its Treebind) wakes as many of them as N at once. The pass of a Treebind whose replacement is late takes its time away at
that time, which is such an end too. A Treebind in line whose pass failed keeps its place, and the wake-ups pass it over
until a pass of it goes through, so that one whose spec the API server refuses does not take every wake-up; and a woken
Treebind that does not take the place, as one whose sync pod is not ready and is written at once, wakes the next ones. A
Treebind that waits is otherwise looked at again about every 5 minutes, as every Treebind is for the keys of the cluster: if
each looked again when the first replacement that holds it back reaches its time, they would all come at once, each with a
read of its claim.

**A Treebind that waits says so, and its reports count.** `Ready` keeps what the pod says, and its message adds that a
change of the operator's own waits to replace it, with N, and no count that changes while it waits, so that the status is
written when the wait begins and when it ends. The status poller takes a report of the template that the StatefulSet has,
by the hash that its agent is given, for one of the current spec while `treebind.example.org/template-generation` is the
generation of the Treebind, so that a Treebind that waits is not `Unknown` with `AgentOutdated` for as long as it waits. A
change of the spec makes the generation another until its template is written, and the report one of the spec before
again.

A StatefulSet of a release before this one has none of the annotations. Its template is not of the current spec when its
affinity is not the one that the spec gives: what the spec says of the placement was not written, and the hash that the
agent is given leaves the affinity out, so it is written at once. It is known to be of the current spec when the status has
observed the spec and the template is the one that this release makes of that spec with the settings that the template
shows: the image, the issuer and the subject of the token, and the passwd file or not, by the hash that its agent is given.
That holds for 0.0.1-alpha.6 and alpha.7, whose templates are the ones of this release. Otherwise it is taken for one of the
spec that the status of its Treebind has observed, so that the upgrade from an older release is a few at a time too, but it
is not said to be of the current spec while it waits: that release wrote the generation also after a write that failed, so
the template can be of the spec before, and the poller says `AgentOutdated` for it until its template is written.

## What was tried

- The templates of alpha.6, alpha.7 and this change, for the three Treebinds of the test and with the same image, have the
  same hashes.
- `hack/test-upgrade.sh` upgraded alpha.7 with 8 Treebinds and N set to 2, three times on kind, the last after the fixes of
  the review, and sampled the sync pods every second: at most 2 were not ready at a time, each for 10 to 25 seconds (they
  pull every 10 seconds), the next one began as soon as one was ready, the last of the 8 was ready 75, 96 and 84 seconds
  after the upgrade began, and every Treebind was `Synced` at the tip of the remote afterwards. The same script with the one
  Treebind of before ran in 222 seconds and with the 8 in 281, so the 7 more add about a minute (`docs/development.md`).

## Consequences

- An upgrade takes longer, and the sync pods of one cluster run two agent images while it lasts. The operator reads the
  reports of both, as it did for the minute of an upgrade before.
- An agent image that does not work still reaches every Treebind, one per 5 minutes and interval: the operator does not stop
  the upgrade. The `SyncPodReplacementLate` events say it. Rolling the operator back to a release with this gate puts the
  image before back at once on the sync pods that the bad image left not ready, which take no sync away, a few at a time
  on the ones that run it and are ready, and changes nothing for the ones that never got it. A release before this one has
  no limit, and replaces every sync pod that has the new image at once.
- A change of a setting of the operator, such as `AGENT_ARBITRARY_USER_ID`, is applied a few at a time too.
- A spec change that the API server refused (`ReconcileFailed`) keeps the generation before on the StatefulSet, so when it
  is tried again during an upgrade it is still written at once.
- The operator lists the StatefulSets from its cache for a change that may wait, which is only while one does.

## Alternatives

- **The partition of the rolling update of the StatefulSet.** The template would be written at once and the pod held by
  `partition: 1`. The status poller would then have to read the revision before to know the hash of the pod that runs, and
  a StatefulSet that the operators before made has no partition to start from.
- **A percentage of the Treebinds.** A Deployment counts `maxUnavailable` in percent. One sync pod is one Treebind, and the
  harm of a bad image is per Treebind, so a number says what is at stake; a cluster of many raises it.
- **Waiting for `Synced`.** It comes from the same first pull that makes the pod ready, up to a poll later, and a sync pod of
  an agent that cannot be read would wait for its bound every time.
- **Stopping the upgrade on a pod that is not ready.** It is what a canary does, and it would hold every other Treebind on
  the old image behind one repository that is down. The bound and the warning were chosen instead.
