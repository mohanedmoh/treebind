# 0051. The agent asks for room on the volume before it writes, and keeps the lock on a full one

- Status: accepted
- Date: 2026-11-29
- Issue: #78
- Extends: [0009](0009-volume-preflight-checks-and-their-reasons.md), whose `WriteFailed` no longer covers a full volume
- Extends: [0012](0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md), whose heartbeat counts a slot that has no
  record because the volume has no room for it
- Extends: [0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md)
  with a reason that waits for a person
- Superseded in part by: [0052](0052-the-agent-commits-only-what-had-settled-and-leaves-out-a-sqlite-database-in-use.md), which
  bounds the files and bytes of one commit: room is still asked for all that has settled, and with room for all of it the
  changes can be several commits
- Extended by: #50, on 2026-12-05, which gives the longer wait of a checkout that fetched for nothing to one whose fetch the
  kernel killed for memory, too, and to a first checkout whose Git was killed after its fetch, whose next try fetches again from
  an empty Git directory, and takes such a first checkout back. A checkout that is opened again and is killed after a fetch that
  finished keeps what it fetched and has the usual wait. No room that the claim gains ends the longer wait early
- Extended by: [0074](0074-the-treebind-says-that-the-claim-has-little-room-left-in-a-condition-of-its-own.md), which says that the claim has little room left, in a condition of its own, before a step is refused with `InsufficientSpace`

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
| The files of a first checkout, an update | The bytes and the files that they add, less the ones that they remove, from `diff-tree --no-renames` and `ls-tree -l` against the files that are there |
| A resolved conflict | The reserve before it writes, then, before its commit and its ref, what the update to its target needs, which is what really moves: the files that the volume wins are not written |
| Commit | One file for each content that Git has no object for. No bytes |
| Push | Not asked |
| The repair of an update that was cut off | Not asked |
| Repack | Its own measure and reserve of 1 MiB (ADR 0043), unchanged |

- **The reserve** is for what cannot be counted: the index, which is written beside the one it replaces (about 1 MiB for
  10,000 files), trees, commits, refs, reflogs, the journal, the slots of the lock, and most fetches of a configuration
  repository. 4 MiB is under 1 percent of a claim of 1 GiB. 256 files hold a fetch of fewer than 100 objects, which Git
  keeps as a file each, in directories that may be new. The numbers are not settings: nobody has asked for one, and a
  setting is API.
- **The count is on the side of too little.** A step is never refused when it would fit: what the count lets through and does
  not fit is refused by the volume, is put back as before (ADR 0028), and says `InsufficientSpace` all the same, while a step
  that the count refused would never be tried. Where the agent cannot cheaply know, it counts less. Only the reserve is a firm
  limit. Three reviews found counts that refused work that fits, and each part of a count that could not be made to err on this
  side was taken out rather than refined.
- **An update counts the files in the order that Git writes them.** Git (`check_updates` of `unpack-trees`) first removes the
  files that the update removes, and then writes the others one after the other in the order of their paths, each in place of
  the one it replaces. So the update needs the most that the volume holds at any point of that order: a removal gives its room
  to every file, and a file that shrinks only to the ones after it. A rename, a file replaced by one of its size or smaller, and
  a change of mode need no room, and a renamed directory needs no files; a file that grows before one that shrinks needs what
  it grows by. A file that is removed is credited with the blocks that `stat` says it has, and at least the whole blocks of
  4 KiB of its size, but nothing for one that has another name, which keeps them. A new file is counted by its size, which it
  takes at least on a file system that does not compress, and not by whole blocks, which a file system that keeps a small file
  in its inode does not use. A symbolic link counts no bytes. An update lists only the files that it changes, by literal
  pathspecs in batches of 64 KiB. A listing that fails counts nothing, and the `Pull` warning or the `Checkout` check says that
  only the reserve was asked for.
- **Bytes are asked for only on ext4, XFS and tmpfs** (`statfs` `f_type`), which keep a file in no less room than its size. ZFS
  and Btrfs may compress, and a network file system does not say what its server does, so a file there can take less room than
  its size, and an update that fits would be refused for it. There the reserve and the files are asked for. Other systems than
  Linux are not asked for bytes either.
- **A resolution is not counted from the checkout to the tip of the repository.** With `followLocal` the volume's version of a
  file that both sides changed stays, and the tip's is never written, so that count would refuse a resolution that fits. The
  reserve is asked for first. The tree of the resolution then says what moves, and that is asked for before the commit and the
  ref are written, and again at the update: a resolution that does not fit adds no commit and no ref at each interval. The
  tree is written before the check, and a later try of the same two sides does not write it again.
- **A commit counts its new contents, and no bytes.** Git compresses what it keeps, by as much as it finds when it reads the
  file, so the size of a file says nothing that is on the side of too little, and a file that compresses well was refused on a
  volume that would hold it. Git keeps each new content as a file of its own until the repack, so a commit asks for one file for
  each regular file whose content Git has no object for. A file that was renamed, copied or whose mode changed is an index entry
  and a tree for Git, however small, and two files of one content are one. Which contents Git has is looked up only when the
  files do not fit as they are, and then for all of them in a few commands: `hash-object` with the paths, which gives the id that
  the file is staged with under the attributes of its path, and `rev-list --objects --no-walk --ignore-missing` with the ids,
  which names the ones that Git has, loose or packed. The Runner gives no command anything to read, so the ids go on the command
  line, in batches of 64 KiB. The ids are remembered by what the scan saw of the file, so that a commit refused at every scan
  does not read a large file at each; whether Git has them is asked again, which reads no file, so that what a commit that the
  volume cut off wrote counts as had. When a batch fails, as for one file that is gone or cannot be read, its files are asked one
  by one, and only that file counts nothing; every file of a look for what Git has that fails counts nothing.
- **A commit that a full volume refused while it was written is not tried again at each scan.** With no bytes counted, a large
  file that does not compress is tried by Git, fills the volume for as long as the try runs, also for the application, and is
  refused. The agent remembers the changes of that try, as the scan saw them (paths, sizes, times), and what the volume had free
  before it, and does not try the same changes again until the volume has the reserve more free, or a wait has passed that
  starts at one minute and doubles to ten. The wait is for room that `statfs` does not show, as a quota that was raised.
  Changes that differ, as when the file is moved out of the directory, are tried at once. The `Commit` check says
  `InsufficientSpace` while they wait, and when they are tried again.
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
  another repository does not take it over its own commits. For a directory of the repository (`repository.path`), the start and
  that pull compare the tip that was fetched with the one that the checkout holds before the snapshot of it is made: a snapshot
  of another repository would be held in place of the checkout's own, and would have no history in common with the right
  repository either, so the URL that is set back, as the message says, would be refused again.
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
volume refused. A first checkout that fetched and has no room for what comes after the fetch, before its marker is written (the files, the
index or the branch of an adoption, the marker itself), takes the fetch back at once, and one whose fetch the volume
refused leaves nothing that the next try keeps, so both ask for the same objects again, and their wait grows to ten times that
of any other failure of the checkout, ten minutes, and not one minute: asking the Git host for the same objects every minute for
ever is what R-19 is against. A first checkout whose fetch the volume cut off is taken back at once too, so that the objects and
packs it wrote give their room back during the wait. That wait looks at the volume every few seconds (`RetryMin`) and ends once
the volume has what the checkout lacked, or, after a write that the volume refused, the reserve more than it had after it: a
claim that a person makes larger goes on at once, and one that stays full is not asked for the objects again. A checkout that
was refused before it asked for an object keeps the wait of a checkout, so that it goes on within a minute of there being room. A pull, a checkout or a commit that fails for room, the removal of the lock files that a stopped Git left before it included,
first removes the temporary object files that a Git which was stopped left, which would otherwise keep the volume full with no step left to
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
  (ADR 0017), so it fetches again at each try, which is why its wait grows to ten minutes. A claim that gains the room it
  lacked ends that wait. The size that was needed is remembered only in memory, and not between starts, which would have to
  be kept on a volume that has no room to keep it.
- A commit is not asked for bytes, so a large new file that does not compress is tried by Git once on a volume that cannot take
  it: for as long as the try runs the volume is full, also for the application, then the commit fails with `InsufficientSpace`
  and its temporary objects are removed. It is tried again only when the volume has gained the reserve, or after its wait of up
  to ten minutes, and not at each scan. The objects that it finished stay, and the next try does not write them again. What is
  remembered is in memory: a restart tries the commit once more.
- An update that is counted too little is begun and cut off by the volume, and is put back by the journal (ADR 0028).
- One new file that does not fit holds back the commits of every other file, until the claim has room, or the file is moved
  out of the directory or left out with `spec.paths.exclude`. The condition says so to the person who can act.
- The take-back of ADR 0045 copies files, and on a volume with no room for the copies it stays unfinished, with its marker,
  and is tried again with the checkout until there is room. The files it has not renewed are the ones that were there.
- The maintenance is tried after a pull that was not run for room, but not after a write that the volume refused. A claim whose
  repack needs more room than it has, as the claim that loose objects have filled may, is still not packed, and the `Pull`
  check says how much the repack needs.
- A listing of a tree too large for the Runner (over 16 MiB of output) counts nothing, and the reserve alone is asked for; the
  step says so.
- The messages say to make the claim larger or to free room on it, and not to remove files: a synced file that a person
  removes is a change, and is committed as a removal once there is room.
- Whether a file system with no free block can still make an empty file is its own matter. One that has its inodes set aside
  can; one that takes them, or its metadata, from the free blocks may refuse, and the agent then stops as before.
- The pod template and the CRD schema do not change.

## Cases that were looked at

Each way that a count could refuse a step that fits, or let a step leave a partial result:

| Case | What the count does |
| :-- | :-- |
| A rename or a move of a large file, in an update or a resolution | Credits the old path, which Git removes first: needs nothing (was refused) |
| A file that grows before, in the order of paths, one that shrinks | Needs what it grows by: Git writes it before the other gives room back (the sum let it through) |
| A file that shrinks before one that grows | Its room is counted for the one after it |
| A renamed directory of many small files, in an update | Files removed against files added: needs no files (was refused) |
| The same in a commit | Every file is looked up, however small: needs no files (was refused) |
| A copy | In the work tree a full new file, which Git writes; in a commit nothing, since Git has the content |
| A change of mode | Same size in the work tree, the same content for a commit: nothing |
| A symbolic link | No bytes in the work tree; nothing in a commit. Too little for a long target, which the reserve is for |
| A file that compresses, or a file system that compresses | Commit: no bytes. Work tree: bytes only on ext4, XFS and tmpfs |
| A sparse file, or one with room set aside | Credited with what `stat` says it has, and at least its size in blocks |
| A file system with blocks larger than 4 KiB | Credited by what `stat` says, so a small file that is replaced is not counted |
| A file with another name that is removed or replaced | Not credited: the other name keeps its blocks and its inode |
| A case-only rename on a file system that ignores case | The new name is found on disk and credited twice: too little |
| A deletion | Credited in an update; nothing in a commit |
| A file replaced by a directory, or a directory by a file | The files below are removals and credited; the one at the path is new |
| Directories that an update makes or removes | Neither counted nor credited; the reserve is for the ones it makes. An update that removes many and adds few is counted a few files too many, which only matters within the reserve |
| Many tiny files on ext4 or XFS | Counted by their size, not their blocks: too little, so Git tries and the volume says no |
| ext4 with `inline_data` (not the default) | A file of some hundred bytes is kept in its inode and is counted by its size: too much by at most that, a file |
| Two new files of one content in a commit | One file |
| Content that an earlier commit cut off by the volume wrote | Had, since whether Git has it is asked at each try |
| A file that `.gitattributes` converts | Its id is taken with the attributes of its path, which is the id that it is staged with |
| A file that cannot be read, or a look that fails | Counts nothing; the commit says what is wrong. The other files of a batch that it fails are asked one by one |
| A large commit that does not compress, on a nearly full claim | Tried once, then held until the claim gains the reserve or a wait of up to ten minutes passes |
| A listing that fails or is too large | Counts nothing, and the step says that only the reserve was asked for |
| A first fetch that the volume cut off | Taken back at once; the wait ends when the claim has room |
| Git's temporary room: the index beside the old one, packs and objects of a fetch, ref locks | The reserve. An index larger than it, of some 40,000 files, is too little, and is cut off and put back |
| A commit of part of the changes | Not made: all or none, as above |
| An update cut off in its files | Put back by the journal before the next pull (ADR 0028) |
| A resolution refused for room | Asked before its commit and its ref; its tree is written, and not again by a later try of the same sides |
| A quota of a user or a project, or a network file system that lies | Not seen: the write is refused and says `InsufficientSpace` |
| A directory checkout given the URL of another repository | Refused before its snapshot is made, so the URL that is set back reopens it |
| The repack | Its own measure (ADR 0043), not changed here |
