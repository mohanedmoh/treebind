# 0078. The agent measures what its volume does, and reports it

- Status: accepted
- Date: 2026-12-17
- Issue: #101
- Extends: [ADR 0009](0009-volume-preflight-checks-and-their-reasons.md), whose checks run before the probe,
  [ADR 0057](0057-the-treebind-refuses-a-volume-that-cannot-hold-a-checkout-safely.md), whose probe directory the measurements
  share, [ADR 0066](0066-status-volume-gets-the-type-of-the-file-system-from-the-sync-agents-mount-table.md), whose mount type
  one of them is told from, and [ADR 0029](0029-the-agent-looks-for-local-changes-with-a-scan-and-events-only-make-it-scan-sooner.md),
  which left the choice of the scan interval and of the use of events to the volume probe
- Extended by: #102, which chooses from the result

## Context

FR-23 asks that the agent probes its volume (the type of the file system, writability, atomic rename, exclusive create, symlinks,
the executable bit, case, and the events of other clients) and chooses the scan interval, the use of events and the Git settings
from the result. R-43 is the risk behind it: network file systems differ from local disks, and another client's writes make no
event. The checks of #31 and ADR 0057 already read the mount type, test writability and probe exclusive create and rename. Symlinks,
the executable bit, case and events were not measured, and nothing of them reached the agent. `git init` finds out symlinks, the
executable bit and case on the work tree and writes them to the repository config, which the agent allows (ADR 0019), but the
Runner forces `core.symlinks=true` over it, the agent cannot read it before the first checkout, and it says nothing of events.

The issue is split: this record is the half that measures, #102 is the half that chooses.

## Decision

**The agent takes five measurements once at each start, after the `POSIX` check passed**, in a numbered directory of the state
directory, which the probe of that check uses too, and reports them as `probe`:

| Measured | How | Answers |
| :-- | :-- | :-- |
| `symlinks` | makes a link, reads it back, looks at its mode | `yes`, `no`, `unknown` |
| `executableBit` | `chmod 0755` shows an execute bit and `chmod 0644` clears it | `yes`, `no`, `unknown` |
| `case` | makes `Probe-Case`, looks it up as `probe-case` | `folds`, `keeps`, `unknown` |
| `ownEvents` | watches the directory as the agent watches the synced one, makes a file, waits 2 s for the event | `yes`, `no`, `unknown` |
| `otherClientsEvents` | told from the type of the mount, because one pod cannot write as another client | `complete`, `thisNodeOnly`, `unknown` |

- **`otherClientsEvents`.** A type of a block device or of memory of this node (`ext4`, `xfs`, `btrfs`, `zfs`, `f2fs`, `tmpfs`,
  `overlay` and the like) has every writer on this node, so the events are complete. A network type (`nfs`, `nfs4`, `ceph`,
  `cifs`, `smb3`, `glusterfs`, `lustre`, `gpfs`, `9p`, `ocfs2`, `gfs2`, `fuse` and `fuse.*`) can be written from another node,
  which makes no event here. **A type that is not in either list, and an agent that could not read the mount table, is `unknown`,
  the weaker answer**: #102 must not rely on events for it.
- **The probe never refuses a volume.** A volume with no symlinks works for a repository that has none. Only an error that is the
  volume saying that it does not do the thing (not supported, not permitted) is `no`; any other error, such as an I/O error, is
  `unknown`. `ownEvents` is `unknown` when the watcher cannot be made or watch the directory, since the limits of the kernel on
  watches and on instances say nothing of the volume.
- **The measurements have a time of their own**, 10 s after the check, and a measurement that hangs on a volume that does not
  answer ends as `unknown`. It does not turn a `Passed` `POSIX` check into a failure. The directory is named like that of the
  `POSIX` probe, so the next start of the pod removes what a killed run left.
- **No link stays in the state directory.** The take-back of a state directory that a walk for an `fsGroup` opened refuses
  every link ([ADR 0045](0045-the-agent-takes-back-a-state-directory-that-a-walk-for-fsgroup-opened.md)), and runs before
  the next probe, so a link that a cut-off run left would refuse the volume at every start. The link of `symlinks` is removed
  as soon as it has been read, and before the take-back the agent removes a link named `link` that is left in a directory of
  the probe. It follows nothing, and every other link is refused as before.
- **The result is a field of the agent's report**, `probe`, with the five answers as strings, and one line of the log, `volume
  probe`, once the volume checks have passed. The report stays of version 1: an operator of an earlier release ignores the field,
  and an agent of an earlier release leaves it out.

**No field is added to the status of a Treebind.** The status should show what the agent chose and why, which only #102 knows, so
that the API is drawn once. Until then a person reads the log line, or the report.

**Nothing changes in what the agent does.** The scan interval, the use of events, the settle time, the Git settings and the filter
are as before on every volume.

## Consequences

- #102 reads the probe in the agent to choose the interval, the use of events, the settle time and the Git settings, and to set
  the case option of the filter that ADR 0029 left to this issue.
- The conformance suite can print the probe for each class that it runs on, so that a row of the storage matrix says what the
  volume does (the next pull request of #101).
- A type of mount that is new or unusual is `unknown` until it is added to a list, which costs a table entry and not a failure.
- Each start of a sync pod spends up to the time of the event wait, 2 s, on a volume that delivers no event, and the time of
  four small operations otherwise. A measurement that hangs adds up to its 10 s to the start.
- The threat model has no row for R-43, so none changes.
