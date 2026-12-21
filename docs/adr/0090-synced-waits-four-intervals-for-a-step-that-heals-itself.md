# 0090. Synced waits four intervals for a step that heals itself

- Status: accepted
- Date: 2026-12-21
- Issue: #458
- Supersedes in part: [ADR 0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md),
  where `Synced` is `False` as soon as a step failed, also with a reason that waits for the repository, and the consequence of
  [ADR 0030](0030-the-agent-is-ready-after-its-first-pull-and-stays-ready-while-it-runs.md) that a pull that fails after the first
  that passed shows in `Synced`
- Extends: [0004](0004-treebind-status-conditions.md), whose `Synced` is `False` when the last sync failed,
  [0011](0011-the-agent-status-endpoint.md), with a field of a check of the report, and
  [0038](0038-the-operator-records-an-event-and-a-metric-where-it-writes-a-condition-of-the-sync.md), whose events and series
  follow the condition

## Context

ADR 0004 gives `Synced` the outcome of the sync: `False` when the last sync failed. ADR 0030 keeps a sync pod ready while a pull
fails after the first that passed, and leaves the failure to `Synced`. ADR 0037 writes `Synced` from the agent's report: `False`
as soon as a step failed, with the reason of the first failed check, a reason that waits for a person before one that waits for
the repository. For the reasons that wait for the repository (`WaitsForRepository`: `FetchFailed` and `PushFailed`, and for a
Treebind that syncs in both directions `NonFastForward` and `Blocked`) `Ready` stays `True`, because the next try puts them right,
but `Synced` says each of them at the first poll that finds it.

The soak of #294 ran a `bidirectional` Treebind on github.com for 9.3 days, with a second writer, and tried 7,915 pushes. The
690 times that the `Push` check said `NonFastForward` were over in 16 seconds at the median, 41 seconds at the 99th percentile
and 268 seconds at the most, with 4 over 60 seconds and 2 over 120. Every `PushRejected` was over
within 36 seconds. A `FetchFailed` was over in 49 seconds at the median and 62 at the 90th percentile, and a `PushFailed` in 115
seconds at the 90th percentile. The operator reads the report every 30 seconds, and `Synced` turned `False` and back about 20
times a day. Each turn is an event `Warning` and a change of `treebind_sync_outcome_changes_total` (ADR 0038), for a step that had
put itself right before anyone could look. A person who reads `Synced` learns to ignore `False`, and an alert on it fires for
nothing; both then miss the failure that lasts.

## Decision

**`Synced` says a failure that waits for the repository once the step has failed with that reason for four sync intervals**:
`4 * spec.sync.interval`, 2 minutes with the default of 30 seconds. Until then the failure is passed over, and `Synced` is what
the report makes of the rest: `True` with `InSync`, or `PullRequestOpen`, and the ordinary message of `True`. At four intervals
and after, it is `False` with the reason and the message that it had before this record. A reason that waits for a person is
said at once, as before, `PushRejected` among them: the soak's were short, but the reason is the one of a rule or a hook of the
host as well, which waits. Of two failures, one within the four intervals and one past them, `Synced` says the one past them,
whichever comes first in the report.

The grace is four intervals because the step is tried again about once an interval, less often while pulls fail and their wait
grows (ADR 0024), so a failure that lasts four intervals has outlived about four tries. With 30 seconds it covers the 99th
percentile of `NonFastForward` and the 90th of `FetchFailed` in the soak, and a failure that lasts longer, as two of the 690 did
and as a host that is down does, is still said. It follows the interval, so a Treebind that pulls once an hour gets four tries
too. It is one function of the operator, `healGrace`, and not a setting.

**The agent says since when a check has failed.** A check of the report gets `since` (`status.Check.Since`), omitted when zero
as `checkedAt` is: when the check began to fail with its reason, by the agent's clock, over the results of the check that have
all failed with that reason, one after another. The step that publishes the report keeps it, and every check, the `Reachability`
of the report too, goes through that step: a check that fails with the reason that it failed with in the report before keeps
that `since`; one that fails with another reason, or after a result that passed or was skipped, takes the time of its result;
one that did not fail has none. It is in memory, as the rest of the report, so a restart of the agent starts a new run.

**The operator measures it on the agent's clock.** The failure has lasted `time - since`, with `time` the agent's clock when it
made the report, so no clock of the operator is compared with the agent's. A failure with no `since`, as from an agent of an
earlier release, one whose `since` is after `time`, as when the clock of the agent was set back, and one of a report with no
`time` are said at once: what cannot be measured is shown. An operator of an earlier release ignores `since`.

**Only a `True` is held.** Before the agent has seen the volume and the repository agree since it started, `Synced` is
`SyncPending`, whose message says that no step has failed. A failure is said at once there, as before, rather than hidden behind
a message that it would make untrue.

Not changed: `Ready`, which is already `True` for these reasons; `Conflict`, which says at once a conflict that was not resolved,
from its own check, also when its reason is `Blocked`; `GitHostReachable`, which says at each poll whether the host answered; the
checks of the report and the log of the sync pod, which say every failure as it comes; the CRD, which gets no setting.

## Options not taken

- **A count of failed loops in a row**, with `Synced` `False` from the second or the third. The soak log shows every failure
  followed by a pass, so a count would have hidden every one of them, the `NonFastForward` of 268 seconds too, and a count is a
  different length of time for every interval and every step of the back-off.
- **A setting in the spec**, such as a grace of its own. It is a field of the API to keep for a number that follows the interval
  already, and no one has asked for another.
- **Only documenting it**, that a `Synced` `False` with these reasons can be gone at the next poll. `Synced` would go on turning
  `False` 20 times a day, with an event each time, and the advice would be to ignore the condition that is meant to be read.
- **The operator counting from the first poll that saw the failure.** It needs a memory of each Treebind that a change of leader
  or a restart of the operator loses, and it measures with polls 30 seconds apart; the agent knows the time of each result.

## Consequences

- A failure of the Git host that comes and goes every few minutes is shown by `GitHostReachable` and not by `Synced`, because the
  sync did work through it. A host that stays away is shown by both, `Synced` four intervals and up to a poll after the first
  failure.
- `Synced` `False` with `FetchFailed`, `PushFailed`, or, in both directions, `NonFastForward` or `Blocked`, its event and its
  series come four intervals later than before: 2 minutes with the default, 4 hours for a Treebind that pulls once an hour. Its
  `lastTransitionTime` is when it said the failure, and `treebind_in_sync_last_seen_timestamp_seconds` goes on moving until
  then, so an alert on either comes that much later. The `Pull` and `Push` checks and the log say the failure at once, for
  whoever looks there.
- A step that keeps switching between two reasons that are held, `NonFastForward` and `PushFailed` for example, with each run
  shorter than four intervals, never turns `Synced` `False`, because `since` starts again with each reason, and the alert on
  `treebind_in_sync_last_seen_timestamp_seconds` that [Metrics and events](../metrics-and-events.md) recommends never fires on it,
  where it would have before this change. The `Push` check of the report and the log still show it, and `GitHostReachable` only
  while the host does not answer.
- With `Blocked` in a Treebind that syncs in both directions, `Conflict` is `True` while `Synced` can still be `True` for up to four
  intervals. The two say different things: `Conflict` that a resolution could not be made, `Synced` whether the sync has stopped
  for longer than it puts itself right in.
- The report has a new field of a check, so `Version` stays 1 (ADR 0011). An agent of an earlier release beside an operator of
  this one shows every failure at once, as before, until it is replaced.
- The spec of the e2e suite in which the remote goes away waits up to 90 seconds instead of 60 for `Synced` to say `FetchFailed`:
  four of its intervals of 5 seconds, 20 seconds, now come before the poll that can see it.
