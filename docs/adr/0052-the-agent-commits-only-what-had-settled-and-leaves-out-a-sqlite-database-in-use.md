# 0052. The agent commits only what had settled, and leaves out a SQLite database that is in use

- Status: accepted
- Date: 2026-11-29
- Issue: #94

## Context

R-10 is that the application writes a file while the agent commits it, so that half a file is committed. The settle
time (ADR 0029) says when a file is done, from what a scan saw of it: its mode, size, modification and change times
and inode. The commit (ADR 0031) stages the paths afterwards, and `git add` reads whatever is there by then.

A database is a harder case. What an application has written to a SQLite database can be in a file beside it, and the
database file can hold a part of a transaction, however long that file has been still. Tried with SQLite 3.37.2: a
database that is open in WAL mode, with one table and one row, is a file of 4096 bytes that holds none of it, and all
of it is in the `-wal` file.

## Decision

### The staged blob is the content that had settled

For each file that it is given, the commit step:

1. looks at the file as a scan does, and leaves it out unless that is what the scan saw;
2. hashes the content as Git does, `blob <size>`, a NUL and the bytes, or the target for a link, and looks at the
   file again. The reading is a stream and stops with the stop of the agent. Each file is given the timeout of a command
   and a second more for each 2 MiB, which is promised to the liveness probe as a command's is, and `git add` is given
   the same for the bytes of all that it stages;
3. stages the paths. Git stages none of a list that has a path it cannot take, so when it fails the files that are
   not as they were, a new file that is gone for one, are dropped and the rest is tried again, up to three times;
4. takes out of the index every path that was not given, as the commit step has done since #328: a literal path stages
   everything below a directory of its name, and the files of a directory when a file takes its place, and only the
   removal of a file below a given file that took the name of its directory is kept, because a tree cannot hold both,
   and only of a file that the filter syncs (below);
5. reads what the index differs from `HEAD` by, with the blobs (`git diff-index --cached --raw`), as Git writes it
   (`Runner.Each`), and not as a whole, and takes out of the index (`git reset` with literal paths) every entry that is
   not the blob and the type that it expected. It commits the rest.

A directory that is a link now is not followed, neither by the scan nor by the commit step: a path behind a link is
seen absent. Git refuses to stage it ("beyond a symbolic link"), so the removal of the files that were in the
directory is taken out of the index by name (`git update-index --force-remove`), and the link is committed as a link.
A file that became a repository of its own is left out as an untracked one is.

The comparison of the blobs is what tells a file that was written between the look and the add, also when its size
and times are the same. It holds only because a staged blob is the bytes of the file: `core.autocrlf` is off and the
attributes are read from an empty tree (ADR 0013), and `info/` of the Git directory is empty (ADR 0019), so no line
ending, filter or encoding changes a file on its way in. The agent computes the name of the blob itself, so no
command is added to the Runner. A file is read as a stream.

A removal is committed only while there is still no file and no link at the path. A file that a directory has taken the
place of is a removal too, and what is in the directory is not given. It is taken out of the index by name as well,
because `git add` of that name reads everything in the directory, which the commit was not given and was not allowed time
for.

The check of the blobs runs after the paths that were not given are out, so what it reads is what was given and the
removals that a given file forces. It keeps those removals by the same rule: a listed file with content, that is itself
committed, is a part of the path. A given path that taking out the others took with it is `Result.Left`, which the
`Commit` check names; so is a removal that went with a file that was written again, since the two cannot be apart. What is
left is listed again and committed.

A file that the agent may not read, as one that another user wrote for itself alone, is left out and named in the `Commit`
check, and the others are committed. A read that fails because the path is not what the scan saw any more, a directory on
the way having become a link among it, is a file that settles again.

### A forced removal only of a file that is synced

The push refuses a commit that changes a path that the Treebind does not sync, a removal too (ADR 0053), and a commit
that is refused stays on the branch and keeps every later one from the repository. So the removal that a given file forces
is committed only when the filter keeps its path. Otherwise the given file is not committed, and neither is what went with
it; the `Commit` check says which file of the repository keeps it out, and the other files are committed. This narrows
what #328 did, which committed the removal of an excluded file. The directory of `spec.repository.path` needs no rule of
its own: the checkout holds only that directory. A person gets the file committed by giving it another name, or by having
the Treebind sync the other one. Removing the other from the repository alone does not help (tried): the pull is refused,
because the volume has removed it too and an update does not write over that (ADR 0020). A name that is never synced, as
`.env`, leaves only the other name.

### One commit takes a bounded part

Reading every settled file for its hash and again for `git add` has no end that a timeout could be set for: a first sync,
or a directory that was restored, can be tens of GiB. So one commit takes at most 10000 files and 1 GiB, or one file that
is larger. The rest has settled all the same: it is not made to settle again, the `Commit` check counts it, and a scan
follows as soon as the gap allows for as long as commits are made.

- The files come before the removals, and the removals wait until every file has a place, so that the budget never
  commits the removal of the old name of a renamed file before its new name. A removal that a file of the commit forces
  is in that commit. A new name that is left out for another reason, because it cannot be read, has not settled or is
  blocked, does not hold the removals back: the repository then has neither name until the new one is committed, and its
  history keeps the old one. Holding every removal back for such a file would keep them out for as long as it is.
- What a commit had no place for comes first in the next, so that nothing waits for ever behind newer files. A file that
  is not committed, unsettled or unreadable, takes no part of the budget.
- Room on the claim (ADR 0051) is still asked for all the changes that have settled, before the budget: when there is not
  room for all of them, nothing is committed. This replaces what ADR 0051 says of one commit: with room for all, the
  changes can be several commits, and a later one can be refused after earlier ones were made, with the removals still to
  come.
- Each commit counts for `spec.commit.maxPerHour`: with the default of 60, a backlog is at most 600000 files or about
  60 GiB an hour.

A file that is left out this way starts its quiet period again, even if the next scan sees of it what the last one
saw, and a scan is made as soon as the gap since the last one allows, so that it does not wait for the interval. The
`Commit` check says how many there were and names the first three, for as long as they are changes. It is not a
failure. When nothing is left, no commit is made.

This replaces what ADR 0031 says of a file that is removed between the scan and the add: it is not committed as
removed at once, it settles as removed first. The first half of a save that removes a file and writes it again is no
longer committed.

### SQLite, told by what the files hold

A database is a regular file that begins with the 16 bytes `SQLite format 3` and a NUL. A name or an extension says
nothing.

| The file | Left out as | When |
| :-- | :-- | :-- |
| `X-journal`, `X-wal`, `X-shm`, beside a database `X` | `DatabaseSidecar` | Always |
| A database `X` | `LiveDatabase` | While `X-wal` is not empty, or `X-journal` is not empty and its first 28 bytes are not all zeroes |

`journal_mode=TRUNCATE` leaves an empty journal after a commit and `PERSIST` leaves one whose header of 28 bytes is
zeroes, so neither holds the database back. A transaction that has not written to the database yet has a journal
without its magic and with the rest of the header, which is why the test is for any byte that is not zero. A journal
that the agent may not read counts as in use. These headers, and each journal mode, were tried with SQLite 3.37.2.

A removal is never left out, of a database or of a sidecar: a sidecar that a repository holds has to be removable
there, or SQLite would replay it over a newer database. The rules of ADR 0022 are asked first, so a sidecar of a
database that a pattern excludes is left out as a sidecar.

The scan applies the rules, and the commit step asks again after it has staged, because a database can come into use
without its own bytes changing. Such a file did not change, so the `Commit` check says in other words that it was left
out because of a database that is in use, for as long as the database is. The `Changes` check counts the two reasons and
names the databases in use, also when only a sidecar of one is listed and the database file has not changed.

Nothing in the API turns this off, and no other database is told.

## Consequences

- A database that an application keeps open in WAL mode usually has a log that is not empty for as long as it runs,
  and is not committed in that time. The report names it. The application gets it committed by closing it, by
  `PRAGMA wal_checkpoint(TRUNCATE)` when nothing writes for the settle time, or by writing a copy
  ([local changes](../local-changes.md#sqlite-databases)).
- Other databases (PostgreSQL, MySQL, LevelDB, RocksDB, LMDB and more), an encrypted SQLite file, whose first bytes
  are not those, and a database with `journal_mode=OFF` or `MEMORY`, which leaves no journal, are committed as any
  other file: `spec.paths.exclude` is for them. A new database whose first transaction is still open is an empty
  file, and is not told yet.
- A pull does not look at whether a database is in use. An update that changes a database file whose log holds changes
  is not refused, because the file itself has no local edit, and SQLite can then replay the log over the new file.
  This record does not change that.
- A sidecar that a repository already holds and that the application changes is now a local edit that stays, and so
  blocks the pulls that change it (ADR 0020), until it is removed from the volume.
- Every file is read twice for a commit, once for its hash and once by Git.
- The raw list that the check reads, with the ids of the content, is read as Git writes it and is not held. The list of
  names that taking out the paths that were not given reads is still held, to the limit of 16 MiB on the output of a
  command (a known limit, from #328): a directory that becomes a file while it holds very many files can pass it, and
  the commit then fails.
- A volume that is short of room has Git hash the files to see which contents it has (ADR 0051), in commands that have
  the usual timeout and are not bounded by the budget.
- What is left of R-10: a writer that pauses for longer than the settle time in the middle of a file has a file that
  settles, and half of it is committed. A file that is written after the add is in the commit as it had settled, and
  files that belong together can be in different commits. An atomic rename is what an application does about it.
- `LiveDatabase` and `DatabaseSidecar` are reported, so they are API in the sense of ADR 0004.
