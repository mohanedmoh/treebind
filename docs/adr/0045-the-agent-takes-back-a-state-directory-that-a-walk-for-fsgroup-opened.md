# 0045. The agent takes back a state directory that a walk for fsGroup opened

- Status: accepted
- Date: 2026-11-28
- Issue: #313
- Supersedes in part: [ADR 0044](0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md), where it says that
  there is no repair the agent could make on its own that is safe
- Extends: [ADR 0016](0016-the-git-directory-lives-on-the-claim-beside-the-synced-directory.md) and
  [ADR 0019](0019-the-agent-refuses-a-git-directory-that-holds-more-than-it-put-there.md)
- Extended by: [0053](0053-the-agent-pushes-only-commits-that-change-what-the-treebind-syncs.md), which refuses a push of a commit, planted through a ref or the
  index, that changes a path outside what the Treebind syncs
- Extended by: [0061](0061-the-operator-applies-spec-agent-fsgroup-and-every-sync-pod-says-onrootmismatch.md), which applies `spec.agent.fsGroup` with
  `fsGroupChangePolicy: OnRootMismatch`, so that the take-back follows the walk of the sync pod's own mount too

## Context

A pod that mounts the claim with an `fsGroup` makes the kubelet walk the claim, on the volume types to which Kubernetes
applies `fsGroup` (a `local` PersistentVolume and most block volumes; not `hostPath`, kind's `local-path` or most NFS). Every
file but a link gets the group, owner and group read and write, and a directory owner and group search and setgid as well
(`SetVolumeOwnership` in `pkg/volume/volume_linux.go`). The agent's `.treebind`, `.treebind/git` and `.treebind/lock`, made
0700, become 2770, and the agent refused them at its next start (`GitDirUnsafe`, `open to group or others`), which with the
default policy `Always` is every start of a sync pod after a start of the application's pod. ADR 0044 found this on a kind
cluster with a `local` volume and the released agent v0.0.1-alpha.5, and that `chmod -R g-rwxs` as the agent's user repairs
it. The owner of the files does not change, so the agent can do the same.

While the directory was open, a member of the group, usually the application, could do what the agent can in it. Closing it
again is not enough on its own:

- **A planted link** would make a `chmod -R` or a read follow it out of the state directory, to a file of the application or
  to the mounted SSH key.
- **A hard link** shares the file, and its mode, with a name elsewhere on the claim: one that the group made from a file of
  the state directory to a directory of its own, or one from a file of the agent in the synced directory into the state
  directory. Git makes hard links too: it writes an object as `tmp_obj_*` and links it to its name before it removes the
  temporary name, so a Git that is killed in between leaves two names for one file in the object store
  (`strace` of `git add` shows `link(".../tmp_obj_...", ".../<name>")` then `unlink`).
- **A handle** that was opened for writing while the directory was open keeps writing after any change of the mode. Git
  rewrites some files in place (`FETCH_HEAD`, the reflogs, `MERGE_MSG`), and the agent rewrites its markers `maintaining`
  and `cloning` in place, so a handle to them keeps working across the agent's own writes. A handle to the config would let
  its holder write a `core.sshCommand` between the content check and the start of Git, which runs code as the agent with its
  credentials.
- **What was changed** in that time is not undone by any of it.

## Decision

The agent takes the state directory back in two halves. The first closes it, in the volume check, before the GitDir check
(`layout.Layout.TakeBack`), which then runs the checks of ADRs 0016 and 0019 as always. The second copies its files, once the
agent holds the writer lock and before the checkout runs Git (`layout.Layout.FinishTakeBack`), behind the fence of the lock. The
message of the GitDir check, in the log and the status report, begins with what the first half did (the group of the walk, and
how many directories and files it closed), whether the check passes or not, and the message of the checkout ends with how many
files the second half copied.

**What is taken back.** The state directory, the Git directory and the directory of the lock are each a real directory of the
agent's user (looked at without following a link, and opened without following one, and the one opened is the one looked at),
each either private (0700, or 2700 under a setgid root) or exactly 2770, and at least one of them 2770; or the marker of a
take-back that has not ended, the directory `.treebind/taking-back`, is there. The group may be any: the agent cannot know the
`fsGroup` of another pod. Anything else is left as it is and refused as before: open to others, without setgid (0770), not
writable by the group (2750), sticky, or of another user. With the marker there, anything else is refused by the take-back
itself, because a take-back that began has to end before the state directory is used, and Prepare does not look at the marker.

**The first half**, in this order:

1. It closes the state directory to 0700, so that nobody in the group can open anything in it by its path from then on, and
   makes the marker, a directory of the agent with mode 0700, synced. What is under the name of the marker and is not such a
   directory, and what is in it and is not a file that a take-back makes there, is refused as unsafe.
2. It goes through the state directory top down with `openat` and `fstatat` and `O_NOFOLLOW`, closes each directory (`g-rwxs`)
   before it reads it, and refuses, with `GitDirUnsafe`, a link, a file that is not a regular file or a directory, an entry of
   another user, one on another file system, and a regular file with more than one name outside the object store, where
   neither Git nor the agent makes one, naming its other names in the state directory and how to find the ones outside it. In
   the object store a file with more than one name is accepted only when all its names are found there, and it is closed only
   then, so that the mode of a file of the application that was linked in is never changed.
3. It closes each file to the group, and writes `closed` into the marker. A check that finds the marker with `closed` in it and
   nothing opened again does not go through the state directory again.

It is waited for: it runs in the volume check but not under the timeout of the checks, which gives up on a check and leaves it
running, so that no take-back goes on while the agent goes on or while the next one runs. One runs at a time, and it stops at
the next file when the agent is told to stop.

**The second half** runs once the agent holds the writer lock, so that no other agent writes in the state directory, and calls
the fence first. It goes through the state directory as the first does, closes again what a walk opened since and refuses what
the first refuses, and copies each file outside the object store into a new file in the marker, under a short name of its own,
with the same content, the mode closed and the same times (the index compares its time with the times of the files), synced. It
exchanges the copy with the file (`renameat2` with `RENAME_EXCHANGE`, a plain rename where the file system has none), so that the
place is never empty, and removes the old file, which is in the marker by then. A handle that was opened before writes to that
file, which is no longer in the state directory. At the end it removes the marker. A copy holds what a handle wrote before it was made, so
the content check of ADR 0019 runs again before the checkout is tried, at every try, as it does before every Git command, and
refuses it with `GitDirUnsafe`. A take-back that is refused or cut off leaves
the marker, and the next one goes through everything again and removes the copies that the one before left there.

The objects are not copied: they are what the repository is and can be large, and a copy would need their size again in room.

## Consequences

- An application pod with an `fsGroup` and the default `fsGroupChangePolicy` no longer stops the sync at the next start of the
  agent. The repair by hand of ADR 0044 is still right when the take-back refuses.
- What the group could change while the directory was open is still accepted, as #313 chose, and the content check of ADR 0019
  is what stands between it and Git:
  - **config, hooks, info, alternates, the entries at the top**: refused by the content check, and with the config renewed no
    handle can change it after the check.
  - **refs and `HEAD`**: a member of the group could move the branch to any commit in the object store, among them one that it
    wrote while the directory was open, by writing a new pack and its index into the files of a pack of the agent (an object
    file of its own is refused by the owner). The agent would push such a commit as a fast-forward of its branch, with its
    credentials, and with it files outside `spec.paths` and outside `repository.path`. The remote checks every object against
    its name, so it takes only objects that are whole.
  - **index**: the next commit is made from the whole index, so an entry that was added, of any path or mode, with an object that
    is in the store, goes into it and is pushed.
  - **objects**: a changed object no longer matches its name; Git and the remote notice that on most reads and on a push,
    which then fails. A handle that was opened on a file of the object store keeps working after the take-back: it can make a
    pack say something else, which breaks a checkout or a push and cannot add a commit that a ref or the index points to,
    because those are renewed and closed.
  - **reflogs** (`logs`): Git reads them as data, and the agent does not use them.
  - **the slots of the lock**: a changed slot can make another agent think the lock is held or free; with one sync pod at a
    time, that stops the sync or lets a second writer in only when a node was lost.
  - **`updating`, `maintaining`, `cloning`, `repository-path`, the journal of the commit breaker**: an update put back to a
    commit that is in the store, a maintenance held, a checkout refused, the hourly cap of commits used up or reset. None of
    them gives more than the group already has through the synced files, but a rolled back update can be committed and pushed.
  - **`commit-paths` and the file of a tree** are made anew each time, and a handle to an old one writes nowhere.
- A commit that was planted in the branch, or an index entry, is the part that a later check should close: after a take-back
  the agent could fetch, and refuse to push, or reset the branch to the remote and commit the work tree again, when the branch
  is ahead of the remote. That is a change of the pull and the push and is left to a follow-up.
- A walk while an agent runs is not noticed until its next start: the Runner checks what is in the Git directory before each
  command and not the modes. Until the agent starts again, the group has what it had before this record. On a `local`
  volume the kubelet changes the ownership only at the first mount on the node, and a kind cluster showed that the start of
  an application's pod with an `fsGroup` while the agent ran left `.treebind` at 0700; a CSI volume can be walked at every
  mount of a pod. Taking the directory back while the agent runs would have to wait for its Git commands and its loops, and
  is left to a follow-up.
- The copies are made under the writer lock, so a Git of another agent, such as one that writes `index.lock`, is never copied
  over. The first half only changes modes, which no Git depends on, and may run while another agent holds the lock.
- A take-back of a large state directory on a slow volume takes as long as it takes, and the volume check waits for it; a
  volume that does not answer holds it, as it would hold the checks that follow.
- On a kind cluster with a `local` PersistentVolume, after an application's pod with `runAsUser: 1000` and `fsGroup: 65532`
  opened `.treebind` to 2770, the agent of this change took it back and passed `GitDir`. A handle that the application had
  opened for writing on the config before wrote `core.sshCommand` into the file that was no longer in the directory (then
  `config.taking-back (deleted)`, the name of the copy at the time), and the config stayed as it was. A link that the application planted, and then a hard
  link to the index, were refused one after the other, without a change to the mode of the application's file, and the
  agent went on once both were removed.
- `spec.agent.fsGroup` (#96) could now be applied to the sync pod: its own walk opens `.treebind` before the agent starts, and
  the agent takes it back at once. With `Always` that is a short window at every start of the sync pod, while the application
  is already running; with `OnRootMismatch` only the first start walks. The operator does not apply it yet: that, and the
  change policy it would set, are #96.
