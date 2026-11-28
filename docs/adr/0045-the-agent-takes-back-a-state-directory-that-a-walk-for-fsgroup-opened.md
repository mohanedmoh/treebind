# 0045. The agent takes back a state directory that a walk for fsGroup opened

- Status: accepted
- Date: 2026-11-28
- Issue: #313
- Supersedes in part: [ADR 0044](0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md), where it says that
  there is no repair the agent could make on its own that is safe
- Extends: [ADR 0016](0016-the-git-directory-lives-on-the-claim-beside-the-synced-directory.md) and
  [ADR 0019](0019-the-agent-refuses-a-git-directory-that-holds-more-than-it-put-there.md)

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

The GitDir check takes the state directory back before it checks it (`layout.Layout.TakeBack`), and then runs the checks of
ADRs 0016 and 0019 as always. The message of the check, in the log and the status report, begins with what the take-back did
(the group of the walk, how many directories and files it closed and how many files it renewed), whether the check passes or
not.

**What is taken back.** The state directory, the Git directory and the directory of the lock are each a real directory of the
agent's user (looked at without following a link, and opened without following one, and the one opened is the one looked at),
each either private (0700, or 2700 under a setgid root) or exactly 2770, and at least one of them 2770; or the marker of a
take-back that was cut off, `.treebind/taking-back`, is there. The group may be any: the agent cannot know the `fsGroup` of
another pod. Anything else is left as it is and refused as before: open to others, without setgid (0770), not writable by the
group (2750), sticky, or of another user.

**What it does**, in this order:

1. It closes the state directory to 0700, so that nobody in the group can open anything in it by its path from then on, and
   writes the marker, synced.
2. It goes through the state directory top down with `openat` and `fstatat` and `O_NOFOLLOW`, closes each directory (`g-rwxs`)
   before it reads it, and refuses, with `GitDirUnsafe`, a link, a file that is not a regular file or a directory, an entry of
   another user, one on another file system, and a regular file with more than one name outside the object store, where
   neither Git nor the agent makes one. In the object store a file with more than one name is accepted only when all its
   names are found in the state directory, and it is closed only then, so that the mode of a file of the application that was
   linked in is never changed.
3. It closes each file to the group, and copies each file outside the object store into a new file beside it with the same
   content, the mode closed and the same times (the index compares its time with the times of the files), synced, and
   exchanges the two (`renameat2` with `RENAME_EXCHANGE`, a plain rename where the file system has none). When the file that it
   took the place of is not the one it copied, another writer replaced it in between, and its file is put back. A handle that
   was opened before writes to the old file, which is no longer in the state directory.
4. It removes the marker. A take-back that is refused or cut off leaves it, and the next one goes through everything again and
   removes the copies that the one before left.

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
- A copy of a file by the take-back and a write of the same file by a second agent at the same moment can lose that write. With
  one sync pod at a time it does not happen, and the writer lock is only taken after the check.
- On a kind cluster with a `local` PersistentVolume, after an application's pod with `runAsUser: 1000` and `fsGroup: 65532`
  opened `.treebind` to 2770, the agent of this change took it back and passed `GitDir`. A handle that the application had
  opened for writing on the config before wrote `core.sshCommand` into the copy that was no longer in the directory
  (`config.taking-back (deleted)`), and the config stayed as it was. A link that the application planted, and then a hard
  link to the index, were refused one after the other, without a change to the mode of the application's file, and the
  agent went on once both were removed.
- `spec.agent.fsGroup` (#96) now works for the sync pod too: its own walk opens `.treebind` before the agent starts, and the
  agent takes it back at once. With `Always` that is a short window at every start of the sync pod, while the application is
  already running; with `OnRootMismatch` only the first start walks. The operator still does not apply it.
