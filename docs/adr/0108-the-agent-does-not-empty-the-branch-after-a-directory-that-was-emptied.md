# 0108. The agent does not empty the branch after a directory that was emptied

- Status: accepted
- Date: 2026-12-25
- Issue: #40

## Context

ADR 0026 keeps a mistake in the repository from the volume: an update that would remove more than 100 files, or leave the branch with no
file, is not applied. Nothing did that in the other direction. With the real agent, a directory of 150 files that the application side
emptied while `.treebind` stayed gave one commit that removed 150 files, and it was pushed. It was the same when the directory was emptied
while no agent ran.

That is not a rare mistake: an application that is set up anew, a script or an init container that cleans up, or a restore that stopped
half way. The files stay in the history of the repository, so they can be got back. But everything that reads the branch has lost them,
and nobody is told. Other tools that sync in two directions, as Mutagen and rclone's bisync, stop there.

## Decision

A commit is not made, with the reason `TooManyDeletions` in the check `Commit`, when the changes that have settled would leave the branch

1. with **less than a tenth** of its files that are synced, or
2. with **less than half** of them, and with **more than `spec.sync.maxDeletions` fewer** than it has, 100 by default.

What is compared is how many files the branch has and how many it would have, so a removal and an addition even out. An addition that is
left out of the commit, as a file that is too large or holds a secret, takes the place of none. A removal counts from when it is seen,
also before it has settled, so that a directory that is being emptied is not taken for one that lost a few files. A submodule, and a file
that the Treebind does not sync, are not files here.

It is looked at for the whole of a change, before the first of the commits that a large one is divided into (ADR 0051). The later parts
of a change that was let through are looked at for the first rule only: the new files are in the branch by then, and what is left to
remove would look like a loss. It only reads.

The way out is the one of ADR 0026 the other way round. Who means it removes the files in the repository as well, and the next pull goes on,
because they are gone from the volume already; or raises the number, which the first rule does not have. Who does not mean it puts the files
back, with the commands of [the page](../deletion-guard.md#when-your-directory-is-emptied).

### Why not the limit of 100 alone

ADR 0026 has no share of the files as a second number, and says why: the rule about an empty branch is the case that a share is for. Here an
application is at work, and to remove 150 files out of 10,000 is what applications do. To stop the sync for it until a person comes would be
worse than what it guards against, because the files are in the history. Half is what rclone's bisync has.

### Why a tenth, and not the empty directory alone

A directory is hardly ever emptied to the last file. `rm -rf *` leaves the files whose names begin with a dot, and with them `.treebind`,
which is how the agent comes to see it. An application that starts in an empty directory writes its defaults in the same second, and a pull
brings a file. In a directory of 60 files no number of 100 stops that. A tenth is held for a directory of 11 files and more, and for a
smaller one it is the empty directory.

### Why files that have new names even out

A directory that is renamed is one removal and one addition for each file, and so is an export that is written again under names with a
date. Both are ordinary, and leave as many files as before.

## Consequences

- The agent lists the files of the branch for a commit that makes them fewer. It stops as soon as the answer is clear, which is
  after twice as many files as were removed, so an application that removes a few files of a large directory costs next to nothing.
- While a commit is held, nothing of the volume is committed, an edit of another file neither. The pulls go on, but one that changes a
  file that is gone from the volume is `Blocked`, as by any edit that is not committed.
- It keeps nothing of what it held. A directory that was emptied and then gets new files, a tenth of what it had, is committed.
- A removal that takes longer than the quiet period is seen in steps, and each step is compared with what the last commit left. The
  step that would leave less than a tenth is held in any case.
- An application that removes its only file has that removal held. It is the rule that an update has for the branch as well.
