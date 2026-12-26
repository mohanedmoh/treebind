# 0104. Many files at once fit the default memory of the sync container

- Status: accepted
- Date: 2026-12-24
- Issue: #50
- Supersedes: the staging of [ADR 0031](0031-the-agent-commits-the-files-that-have-settled-as-literal-paths-in-one-commit-by-one-author.md),
  `git add --all` with literal pathspecs from a file
- Extends: [ADR 0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md): one command of the Runner reads its
  standard input
- Extended by: [0106](0106-the-agent-keeps-pages-that-the-kernel-may-take-beside-a-git-that-looks-at-many-files.md), which is about the files
  that a directory has, changed or not
- Extended by: #50, on 2026-12-25, which has the agent keep less of each file that changed. The tracker of the quiet period kept the
  names and what the scan had seen once more, until the next scan, and the commit step kept the names of the files that waited for a
  later commit, and copies of the list while it made one. With 60,000 changed files the agent held 52 MiB, which is more than the
  quarter of the limit that it keeps to, so the runtime collected garbage all the time: 68 seconds of a processor in 47 seconds. The
  tracker keeps two hashes and a time for each file now, and the commit step one hash for each file that waits. The list of the scan
  is copied only when a part of the files has settled and another has not. The agent holds 21 MiB for the same files

## Context

An application that unpacks an archive, or a person who restores a directory, changes tens of thousands of files at once. The sync
container has 128 MiB for the agent and the Git that it runs. With 40,000 new files whose paths have 100 characters it was
killed for memory, and killed again after each restart, because the files were still there. The first checkout does not have
this problem: its memory was measured and bounded before ([memory](../checkout.md#memory)).

What held the memory, measured with Git 2.98.0:

| Who | How much | Why |
| :-- | :-- | :-- |
| `git add` of 10,000 of the 40,000 files | 68 MiB, and up to 11 seconds | It takes patterns, holds about 7 KB for each, and compares each with every file |
| The agent | 73 MiB | It held what `git status` wrote, a copy of that as text, and the names, and left its garbage until the heap had doubled |
| `git status`, when 60,000 files were edited | 54 MiB | Git's own |

## Decision

1. **Files are staged by name**, with `git update-index --add --remove --replace -z --stdin`. The same files take it 4 MiB and a
   tenth of the time. The names are the ones of the scan, so nothing has to be escaped, and `git add` is not a command that the agent
   may run any more. It takes a name as it is given, where `git add` looked at the index and at the name first. So the agent does
   that:
   - On a volume that folds case, the scan gives a new file the name of its directory as the branch has it, `Dir/new.txt` for
     `dir/new.txt`, and asks the patterns of the spec about that name. Two directories in the branch would not fit on that volume
     ([ADR 0079](0079-the-agent-chooses-from-the-measurements-of-its-volume.md)). For that reason a file is left out, and counted as
     `CaseCollision`, when the volume holds it beside the one that it is taken for: Unicode folds more letters than any one file system,
     as `µ` (U+00B5) and `μ` (U+03BC).
   - Git passes over a name that it refuses, where `git add` failed for all the files. The filter leaves out the names that are refused
     for every file, a part after a `\` among them (`project\.git\config`), and the `Commit` check names any other, which is a link
     called `.gitmodules`.
   - A pipe or a socket in the place of a file of the branch is the removal of that file. Git fails for all the files when it is given
     the name of one, as `git add` did.
2. **A list of files is read as it comes**, and only the names are kept, in the scan and in the pull. The checks of a push keep
   nothing of it, so a push of any number of files is checked.
3. **The agent's own process keeps to a quarter of the memory limit of its container**, as a limit at which the runtime collects
   its garbage sooner. It goes above it rather than fail. Without a limit of the container there is none.
4. **The length of a list that the agent takes grows with the memory limit**: 16 MiB of names, or an eighth of the limit when that is
   more. So `spec.agent.resources.limits.memory` is the one setting for a directory with many files, and the message of a list that is
   too long names it.

## Consequences

- The 40,000 files take 43 MiB at most in place of 134, and half of the time. The default limit takes a directory of about 60,000
  files, even when all of them change at once, and [the sizes that were measured](../checkout.md#many-files-at-once) are in the docs.
- What Git needs by itself stays: `git status` for the files that were edited, and `git diff-tree` for the files that one update
  changes. Above that the container is killed, and `Ready` says `SyncPodOOMKilled` and what to do.
- A file that goes away between the scan and the staging no longer makes the staging fail. It is not in the commit, and the others
  are, by the first try. A second try is left for a file that became a directory, or that is behind a link now.
- A `.gitignore` that is written after the scan counts from the next one, and what the scan found is committed. `git add` refused the
  whole commit then.
- A limit that the agent goes above costs CPU, because it collects its garbage all the time: 100,000 files that were edited at once
  were committed in 128 MiB, in 193 seconds, with 203 seconds of a processor. A larger part of the limit is no way out, because Git
  needs the rest. With a third of it the container was killed 13 times in 400 seconds, and 14 times with no limit for the agent and
  a runtime that collects at half the usual growth of the heap (`GOGC=50`).
