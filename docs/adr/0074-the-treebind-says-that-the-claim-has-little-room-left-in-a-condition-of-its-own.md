# 0074. The Treebind says that the claim has little room left, in a condition of its own

- Status: accepted
- Date: 2026-12-15
- Issue: #49
- Extends: [ADR 0051](0051-the-agent-asks-for-room-on-the-volume-before-it-writes-and-keeps-the-lock-on-a-full-one.md), whose
  `InsufficientSpace` says that the claim is full, when a step is refused, and [ADR 0054](0054-the-treebind-says-that-changed-files-are-left-out-in-a-condition-that-names-none.md)
  and [ADR 0058](0058-the-agent-probes-the-git-host-after-a-call-that-got-no-answer-and-says-why-in-a-condition-of-its-own.md),
  whose conditions, events and metrics from the report of the agent it follows

## Context

The claim holds the files of the application and the Git directory of the agent, and the history in that directory only grows: the
agent never rewrites it. A claim that fills stops the sync with `InsufficientSpace`, and stops the application too, which the
reserve of 4 MiB that the agent keeps does not protect (R-30, R-21). Nothing said that the claim was filling before a step was
refused, and nothing said whether it was the files or the history that filled it.

## Decision

**The agent reports what it measured, and the operator decides.** At every pull, whatever the direction of the Treebind, the agent
reads what `statfs` says of the file system of the claim, its size and what is free, and at most once a minute the size of the
objects of its Git directory, which it reads from the `objects` directory as the repack does (ADR 0043) through an `os.Root`, so
that a link in a directory that the application can write is not followed, and bounded to 65536 entries, which it passes by at most one read of 256: a listing that an application can make takes some
tens of MiB at the most, and the sync container has 128 MiB by default. They are
`volume.sizeBytes`, `volume.freeBytes` and `volume.gitDirBytes` of the report, which are absent from an agent that did not
measure, and when the file system says no size.

**`VolumeRoomLow` is `True` with `RoomLow` when less than 10% of the claim is free, `False` with `RoomEnough` when 12% or more is,
and keeps the status that it had between the two**, with the previous status as the memory, so that a claim that is at the line
makes one event and not one at every pull. It is `Unknown` with `SyncPending` while the agent has not said, from an agent of an
earlier release, and for a file system that says no size, which is the case of some network file systems. The lines are the
operator's and fixed, and the agent reports only numbers, so that they can move without a new agent. The arithmetic is of integers,
halved first for a size that is near the largest the file system can say.

**The message is a fixed sentence with no number** (ADR 0037, ADR 0054), so that the status is written when the condition changes
and not at every poll. Its `True` is true in the band between the lines too: it says that less than 10% of the claim was free
and that it is not 12% free again. The numbers are three gauges, `treebind_volume_size_bytes`, `treebind_volume_free_bytes` and
`treebind_git_directory_bytes`, which are set from a report of the current spec and deleted when the poll says that the agent is
not known, as the condition goes `Unknown`. The numbers are in the log of the sync pod as well, in a line `claim has room`, when
the free share changes by a whole percent, at most once a minute, for whoever has no metrics. A change of the condition is an event, a `Warning` for `True`, and is counted in
`treebind_sync_outcome_changes_total`.

It changes neither `Synced` nor `Ready`: a claim with little room left is syncing, and `InsufficientSpace` is the failure that
follows when nobody acts.

Not chosen:

- **Only metrics.** An alert needs a Prometheus, and the project shows every state as a condition (NFR-6).
- **A reason on `VolumeReady`.** It is `False` for a claim that cannot be used, and makes `Ready` `False`. A claim that is filling
  is not that.
- **A field for the line.** It can be added to the condition later without breaking it, when someone needs it.
- **Numbers in the message.** It would write the status at every poll.
- **A warning at a size of the Git directory alone.** The history is a share of the claim, and the claim is what fills.

## Consequences

- A claim of 100 GiB makes the condition `True` at 10 GiB free, which is a lot of room, and a claim of 100 MiB at 10 MiB. The line
  is a share and not a size. An application that writes a large file at once can fill a claim from above the line, and
  `InsufficientSpace` is then the first word.
- A file system that says no size, as some network file systems do not, has no warning.
- The report holds three numbers more, and an operator of an earlier release ignores them.
- The history is not made smaller. It is a share of the claim in the metrics, and a new claim and a new checkout are what shrink it.
