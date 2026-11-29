# 0051. The agent asks for room on the volume before it writes, and keeps the lock on a full one

- Status: accepted
- Date: 2026-11-29
- Issue: #78
- Extends: [0009](0009-volume-preflight-checks-and-their-reasons.md), whose `WriteFailed` no longer covers a full volume
- Extends: [0012](0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md), whose heartbeat counts a slot that has no
  record because the volume has no room for it
- Extends: [0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md)
  with a reason that waits for a person

## Context

R-30: a volume that fills up during a pull or a commit leaves a half-written checkout. Git writes a file until the volume
refuses it, and an update whose objects compress well can be fetched into room that its files do not fit in. Two things
made a full volume hard to read. A first checkout whose fetch could not write said `FetchFailed`, which blames the Git host
and leaves `Ready` `True`. A volume full to the last block refused the record of the lock's next slot, so the agent counted the
lock as lost after 30 seconds, stopped, and came back to a failed `Writable` check.

## Decision

Before each step that writes, the agent asks `statfs` what the volume has free, and does not begin a step that would leave
less than a reserve. The check that the repack already made (ADR 0043) is the same call, now in `internal/agent/diskspace`.

### What is asked for

The reserve is **4 MiB** and **256 files**, and beside it what the step can count:

| Step | Beside the reserve |
| :-- | :-- |
| Fetch (first checkout, start, pull) | Nothing. The size of what a fetch brings is not known before it |
| The files of a first checkout, an update | What the files grow by, in blocks of 4 KiB, and the files that are new, from `diff-tree` and `ls-tree -l` against the files that are there |
| A resolved conflict | The reserve before it writes, then, before its commit and its ref, what the update to its target needs, which is what really moves: the files that the volume wins are not written |
| Commit | The sizes of the files in it, and one file each, but for content that Git has an object for already |
| Push | Not asked |
| The repair of an update that was cut off | Not asked |
| Repack | Its own measure and reserve of 1 MiB (ADR 0043), unchanged |

- **The reserve** is for what cannot be counted: the index, which is written beside the one it replaces (about 1 MiB for
  10,000 files), trees, commits, refs, reflogs, the journal, the slots of the lock, and most fetches of a configuration
  repository. 4 MiB is under 1 percent of a claim of 1 GiB. 256 files hold a fetch of fewer than 100 objects, which Git
  keeps as a file each, in directories that may be new. The numbers are not settings: nobody has asked for one, and a
  setting is API.
- **A file counts by what it grows by**, since Git removes a file before it writes the new one. Counting the whole size would
  refuse updates that fit.
- **A resolution is not counted from the checkout to the tip of the repository.** With `followLocal` the volume's version of a
  file that both sides changed stays, and the tip's is never written, so that count would refuse a resolution that fits. The
  reserve is asked for first. The tree of the resolution then says what moves, and that is asked for before the commit and the
  ref are written, and again at the update: a resolution that does not fit adds no commit and no ref at each interval. The
  tree is written before the check, and a later try of the same two sides does not write it again.
- **A commit counts new content only.** A file that was renamed, or whose mode changed, is an index entry and a tree for Git,
  which has its content. When the changes do not fit as they are, the agent asks Git for the id of each large file, the largest
  first, and stops as soon as the rest fits; one that Git has counts nothing. Under a setting that converts a file the id is
  not the one that is staged, so the file is counted by its size, which is the safe side.
  The answer is remembered for the file as the scan saw it, so that a commit that is refused at every scan does not read it
  at each.
- **A commit is of all the settled changes or of none.** When they do not fit, nothing is written and the failure is
  `InsufficientSpace`. A commit of the part that fits was considered and left out: it can hold the removal of a rename or of a
  replacement without the new file, which a push would take to the repository; the path of a file that a directory replaced
  stages what is below it, with what was left out; and the `Commit` check, and `Synced` and `Ready` with it, would turn at
  every commit of a part and every scan that finds the rest. The issue asks to stop with a condition instead of writing.
- **A push is not held back.** It writes a tracking ref, or for a directory of the repository a few small objects, and it is
  what takes the application's commits off a volume that is filling.
- **The repair is not held back.** It puts back what an update wrote, and an agent that cannot repair commits nothing.
- **A start with a checkout is not stopped for want of room.** A start that has something to fetch, and no room for it or a
  volume that refuses the write, opens the checkout without it. Failing the checkout instead would end before the pulls, for
  ever: the commits that wait would not be pushed and the objects not packed, which need no room or make it. The pull asks for
  the room again and says so. A start compares the checkout with what it fetched, to refuse a Git directory of another
  repository (ADR 0017); a start that did not fetch leaves that to the first pull that does, which refuses a tip with no
  history in common as `RepositoryMismatch`, before a conflict policy could apply it. A push before that is not forced, so
  another repository does not take it over its own commits.
- **A step that writes nothing asks nothing**: a pull that finds nothing new, and a start whose checkout holds the tip of the
  branch, so that its commits can still be pushed.
- **A volume that cannot be asked, or does not count its files, is not refused.** The step says what the volume refuses.

### The reason

A step that was not begun, and a write that the volume refused with `ENOSPC` or `EDQUOT`, fail their check with the new reason
`InsufficientSpace` (API, ADR 0004): `Checkout`, `Pull`, `Commit`, `Push`, `Conflict`, and `Writable` and `GitDir` at a start.
A writer lock that cannot be checked because the volume has no room for its next slot is such a refused write too.
A read-only volume keeps the reasons it had, since making room does not help it. The message says what is free, what is needed
and what to do.

`Synced` is `False` with it, and it **waits for a person**: `Ready` is `False` with `NotSynced` in both directions. No try of
the agent and nothing that the Git host does makes the claim larger. Room can come back without a person, when the
application removes files, and then `Ready` follows.

### It clears itself

Every step asks again at its next try, with no restart and no state: a commit and a push at the next scan, a pull at the next
interval, a checkout with the wait of a checkout that failed. A pull whose *write was refused* waits longer each time, up to
ten minutes, as before, because the next try fetches the same again and fills the volume again, and so does a push that a full
volume refused. A first checkout that fetched and has no room for the files takes the fetch back, and one whose fetch the volume
refused leaves nothing that the next try keeps, so both ask for the same objects again, and their wait grows to ten times that
of any other failure of the checkout, ten minutes, and not one minute: asking the Git host for the same objects every minute for
ever is what R-19 is against. A checkout that was refused before it asked for an object keeps the wait of a checkout, so that it
goes on within a minute of there being room. A pull, a checkout or a commit that fails for room first removes
the temporary object files that a Git which was stopped left, which would otherwise keep the volume full with no step left to
fail and have them removed.

A pull that was not run for want of room is followed by the repack when it is due, as a pull that passed is, and the repack asks
for room of its own (ADR 0043). A claim that loose objects fill is one that no fetch is run on, and the repack is what makes
room for it. A write that the volume refused is not followed by it: what the command left is removed first.

### The writer lock

The lock counts a slot by its being there, whatever it holds (ADR 0012). So when the volume lets the slot be made and has no
room for its record (`ENOSPC`, `EDQUOT`), and the directory entry is synced, the slot renews the lock. Contenders see the
number go up and wait, as they should. The guarantee is unchanged: it is the exclusive create. A slot without a record says
nothing of who holds the lock, which only people read, and a release without one is waited out for a TTL, as before.

A volume with no file left, or one that turned read-only, still refuses the slot itself, and the agent stops after a TTL with
the line that the heartbeat could not be written (ADR 0012). The reserve of 256 files keeps the agent's own steps away from
that.

## Consequences

- A claim with less than 4 MiB free syncs nothing in from the repository and commits nothing, where it could have for small
  changes. It says why, and goes on by itself.
- The check is not a guarantee. The application writes the same volume, a fetch can be larger than what is free, and `statfs`
  does not see a quota of a user or a project, or the real room of some network file systems. A write that is refused then
  fails as before, is repaired as before (ADR 0028), and says `InsufficientSpace`.
- A first checkout that is refused for the room of its files is taken back, as one that is refused for the directory is
  (ADR 0017), so it fetches again at each try, which is why its wait grows to ten minutes. A claim that has room again waits
  for the end of that wait. The size that was needed is not remembered between tries, which would have to be kept on a volume
  that has no room to keep it.
- A commit is asked for the size of its files and not of its objects, so a large new file that compresses well can be held back
  on a volume that would have taken it.
- One new file that does not fit holds back the commits of every other file, until the claim has room, or the file is moved
  out of the directory or left out with `spec.paths.exclude`. The condition says so to the person who can act.
- The take-back of ADR 0045 copies files, and on a volume with no room for the copies it stays unfinished, with its marker,
  and is tried again with the checkout until there is room. The files it has not renewed are the ones that were there.
- The maintenance is tried after a pull that was not run for room, but not after a write that the volume refused. A claim whose
  repack needs more room than it has, as the claim that loose objects have filled may, is still not packed, and the `Pull`
  check says how much the repack needs.
- A listing of a tree too large for the Runner (over 16 MiB of output) counts nothing, and the reserve alone is asked for.
- The messages say to make the claim larger or to free room on it, and not to remove files: a synced file that a person
  removes is a change, and is committed as a removal once there is room.
- Whether a file system with no free block can still make an empty file is its own matter. One that has its inodes set aside
  can; one that takes them, or its metadata, from the free blocks may refuse, and the agent then stops as before.
- The pod template and the CRD schema do not change.
