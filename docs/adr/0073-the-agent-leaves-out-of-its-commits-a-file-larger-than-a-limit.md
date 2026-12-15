# 0073. The agent leaves out of its commits a file larger than a limit

- Status: accepted
- Date: 2026-12-15
- Issue: #49
- Extends: [ADR 0052](0052-the-agent-commits-only-what-had-settled-and-leaves-out-a-sqlite-database-in-use.md), whose read of
  each file is now preceded by a look at its size, [ADR 0054](0054-the-treebind-says-that-changed-files-are-left-out-in-a-condition-that-names-none.md),
  with a reason of `FilesLeftOut`, and [ADR 0055](0055-the-agent-leaves-out-of-its-commits-a-file-that-holds-a-new-secret-by-the-rules-of-gitleaks.md),
  whose setting, line of the message and condition it follows

## Context

An application that writes logs or exports into the synced directory will sooner or later write a file that the Git host
refuses: GitHub blocks a push that holds a file above 100 MiB. The agent committed such a file, the push ended as
`PushRejected`, and the sync stayed stuck: a host reads every commit of a push, so a later commit that removes the file does
not help, and the commit has to come off the branch by hand ([the recovery page](../recovering-from-a-conflict-or-a-rejected-push.md)).
Nothing said so before the host did (R-13, R-21). The agent already leaves out a file for a reason that it can name, and keeps
the others syncing, for a secret, a file that it may not read, a name that clashes and a database in use.

## Decision

**`spec.commit.largeFiles` has a `mode`, `leaveOut` by default or `disabled`, and `maxMiB`, 100 by default, from 1 to 1024.**
A changed file whose size is above `maxMiB` MiB is left out of the commits, and the others are committed and pushed. A file of
exactly the limit is committed. The size is the one that the scan saw, which the commit holds the file against, so a file that
grew since is not committed: it is not what it was judged settled as, and the next scan sees it large. The file is not read.
A removal is committed whatever the size of the file was, and a file that the repository holds already and that grew past the
limit is left out, and the repository keeps the version that it has.

It is a reason of `FilesLeftOut`, `FileTooLarge`, in a fixed sentence that names no file (ADR 0037), second among the reasons
after `SecretFound`, because it stops a sync for good as a secret does. The `Commit` check and the log name the file and its
size, and each commit made meanwhile ends with `Treebind-Left-Out: "<path>" (larger than <N> MiB)`.

The setting reaches the agent as `TREEBIND_COMMIT_LARGE_FILES` and `TREEBIND_COMMIT_MAX_FILE_MIB`, which the operator sets only
when they are not the defaults, so that the pod template of a Treebind that does not use the field does not change. The agent
carries the defaults, and a test holds them to those of the CRD.

Not chosen:

- **Warning and committing anyway.** The push still fails and the sync still sticks. `mode: disabled` keeps today's behaviour for
  a host that takes large files.
- **One limit in the Helm chart.** Hosts differ from one Treebind to the next.
- **Dropping the commit after a rejected push.** It rewrites history, which the agent never does.
- **A quantity such as `100Mi`.** It needs parsing and bounds in CEL, and the limit of a host is said in whole MiB.

## Consequences

- A Treebind that syncs a file above 100 MiB to a host that takes it has to say so with `maxMiB` or `mode: disabled`, or the
  file is no longer committed: the limit is on for every Treebind from the release that brings it, so the change is marked as
  breaking. The condition says why.
- A file above the limit that the application renames or rotates is removed under its old name in the repository and left out
  under the new one, so the repository holds it under neither name. The volume keeps it, and the condition says so.
- A file that is left out keeps an edit that is not committed, so a pull that changes it is refused until it is committed or
  put back, as for a secret.
- A commit that was made before and holds a large file is not rewritten.
- Nothing limits what a pull brings in, the size of the repository, or Git LFS: those are separate.
