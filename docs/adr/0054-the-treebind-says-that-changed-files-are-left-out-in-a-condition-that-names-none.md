# 0054. The Treebind says that changed files are left out, in a condition that names none

- Status: accepted
- Date: 2026-11-30
- Issue: #333
- Extends: [ADR 0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md),
  with a third condition from the report, [ADR 0038](0038-the-operator-records-an-event-and-a-metric-where-it-writes-a-condition-of-the-sync.md),
  with its events, and [ADR 0052](0052-the-agent-commits-only-what-had-settled-and-leaves-out-a-sqlite-database-in-use.md),
  whose database in use the status now says
- Extended by: [ADR 0073](0073-the-agent-leaves-out-of-its-commits-a-file-larger-than-a-limit.md), which gives it the reason `FileTooLarge`, for a changed file larger than `spec.commit.largeFiles.maxMiB`

## Context

The agent leaves some changed files out of its commits for reasons that the user did not choose: a SQLite database that is
in use (ADR 0052), a file that it may not read, and a file that took the name of a directory in which the repository holds
a file that is not synced. Only the report and the log said so. The operator builds `Synced` from the checks that failed,
and these leave the check passed, so a Treebind said `Synced` `True` while a database that its application keeps open
was never committed. Secret scanning (#65) will leave files out too.

## Decision

The operator, whose status poller owns it, writes a condition `FilesLeftOut` from a new field of the agent's report.

| Status | Reasons | When |
| :-- | :-- | :-- |
| `True` | `FileUnreadable`, `FileBlocked`, `DatabaseInUse`, `OtherReason` | Some changed files are left out. With several kinds, the reason is the first of this list |
| `False` | `NoFilesLeftOut` | A scan has looked and none is, or the Treebind only pulls |
| `Unknown` | `SyncPending`, and those of `Synced` | The agent has not scanned, or the operator cannot tell |

**`Synced` and `Ready` do not change for it.** A database in use is a normal state of an application. `Synced` `False` for it
would alert for every application that keeps one open, and `Synced` keeps its meaning: no step of the sync failed.

**The message counts and names nothing.** It says how many files there are of each kind. ADR 0037 keeps what the agent
wrote, file names among it, out of the conditions, because everyone who can read the Treebind reads them. The names are in
the `Commit` and `Changes` checks and in the log of the sync pod. The operator takes only the numbers and the reasons that
it knows from the report, and never prints a reason that it does not know.

**The report gets `leftOut`,** a list of a reason and a count. It is absent until a scan has looked, and empty when
nothing is left out, so that the operator can tell the two apart. Fields are only added within a version of the report
(ADR 0011).

**What counts, and since when.**

- A database counts once every scan for five minutes has found it in use with changes. One that is written now and then
  is not worth a warning, and would make the condition flap.
- A file that cannot be read, or is blocked, counts at once. The agent remembers it until a scan no longer lists it as a
  change, or a commit that looked at all it was given takes it. A commit that failed, was put off or had its fill says
  nothing about the file.
- Not counted: what `spec.paths` and the default secret names leave out, which the user chose or can read about, and
  files that wait for their quiet period or to settle again.

**Events.** A `Warning` when the condition turns `True` or its reason changes while it is, and a `Normal` event when it
goes back to `False` from `True`. A change of the number alone is no event.

## Consequences

- A user who wants to be told alerts on the condition, in `treebind_status_condition`, or on the events. `kubectl get`
  has no column for it.
- The names of the files take a look at the log of the sync pod, or at the report.
- The agent keeps what it knows in memory. After a restart a database counts again after five minutes, and a file that
  cannot be read or is blocked at its next commit.
- An agent of a release before this one sends no `leftOut`, and the condition stays `Unknown` with `SyncPending`. The
  operator replaces such an agent when it upgrades; only a Treebind whose agent image is pinned keeps one. An older
  operator ignores the field.

## Alternatives

- **`Synced` `False` while a file is left out.** One thing to watch instead of two, and wrong for the normal case above.
- **The names in the message, a few of them.** Quicker to act on, and it shows the names of files on the volume to everyone
  who can read Treebinds, which ADR 0037 decided against.
- **The message of `Synced` alone.** No reason to match on, and no event.
