# 0086. The loop of the agent has two named points for code that is not its own

- Status: accepted
- Date: 2026-12-20
- Issue: #46
- Extends: [0020](0020-the-agent-pulls-by-fast-forward-and-never-writes-over-a-local-edit.md), whose pull is the one that the first point follows
- Extends: [0031](0031-the-agent-commits-the-files-that-have-settled-as-literal-paths-in-one-commit-by-one-author.md), whose commit is the one that the second point precedes
- Extended by: [0093](0093-what-the-hooks-of-a-pull-are-owed-is-kept-and-is-tried-again-on-a-schedule-of-its-own.md), which keeps what the hooks of
  `AfterPull` are owed across a restart, tries a run that failed again without waiting for a pull, and tells the files that changed
- Extended by: [0094](0094-the-agent-calls-a-service-of-the-namespace-after-a-pull.md), in which a Treebind may name an HTTP request, and still no
  code

## Context

NFR-13 asks that the loop of the agent expose named extension points, before a commit and after a pull, before any adapter exists. The adapters
of FR-15 (a database that is exported to files before they are committed, and imported from them after a pull) come later. If they are made
first and the points after, each adapter finds its own place in the loop and the loop changes under all of them. The points have to be there, with
what they promise, while nothing uses them.

The loop runs in the container that holds the credential of the Git host, and the application shares a volume with it and may plant files in it
(R-17). Whatever runs at a point runs there.

## Decision

**There are two points, `AfterPull` and `BeforeCommit`, in the package `internal/agent/hook`.** Code that wants to run at one adds a named hook to
a `hook.Set` that it puts in `app.Options.Hooks`. A hook is a function of a context and an event: the point, the work tree, the commits that the
pull moved from and to, and the paths that are about to be committed. A hook is given a copy of the paths, so it cannot change what the hook after
it is told. The `Set` refuses a point that does not exist, a name that is empty or used already at that point, and no code. No `Set`, or one with no
hook, makes both points do nothing: the agent as it is today commits and pulls as it did.

**`AfterPull` runs after a pull that moved the checkout to another commit or resolved a conflict, and after the first checkout of a volume that cloned
or adopted its files,** and not after a pull that found nothing to move. The first checkout is owed a run with no start of the range, which is made after
the first pull that goes well, whatever that finds: the files that a volume starts with are files that the hooks have not been told of. The files are in
the work tree and the Pull check has been published. A hook that fails does not undo the pull, which is Git and has happened. The failure is a note at the
end of the message of the Pull check, which stays passed, and in the log once for as long as it stays the same, and the event is kept: the hooks run again
after the next pull that goes well, whatever it finds, with the commit that they missed as the start of the range, and the hooks that ran well before it
run again too. A pull that failed runs none. What is owed is in the memory of the agent and no more: a restart or a stop forgets it, and the first pull of
a volume that was opened again is UpToDate and runs nothing. So a hook is written to be run again for what it did, and to be able to read the whole of the
work tree, and the range that it is told is a hint of where to look.

**`BeforeCommit` runs after the lock files are cleared and before the commit step commits the files that have settled,** with their paths, which are the
files that the commit may take: it still leaves out a file that holds a secret, one that is too large, and a database that is in use. A hook that fails
stops the commit, which is a failed Commit check with the reason `CommitFailed` and the failure of the hook as its message. The files are not lost: they
are still settled, and the next scan hands them over again. A hook that writes into the work tree is seen by the next scan. A file that was settled and
that the hook writes is left out of the commit that follows as one that changed, and waits for its quiet period again, so a hook that writes its output
at every run, with the same bytes too, keeps it out of every commit: a hook writes a file when its bytes differ.

**A hook has a minute, all the hooks of a point together,** by the context that it is given, and a panic is a failure like any other. A hook that is left
with no time is not started, and is named as the failure. A minute is
far below the 5 minutes that the heartbeat of the agent allows the code between two waits (`heartbeat.Work`), so that a hook that does not end
is ended by its context, and not by the restart that a liveness probe would bring. A hook that does not obey its context holds the loop until that
restart, as any code of the agent would.

**What a hook is given is `Event`, a struct that may gain fields.** `Dir`, the directory that the Treebind syncs; for `AfterPull` the commits that the
checkout moved between; for `BeforeCommit` a copy of the paths. The commits are those of the Git directory of the agent: for a Treebind that syncs a
directory of the repository (`repository.path`, ADR 0036) they are the snapshot commits that the agent made, which the Git host does not have. No list of
the paths that a pull changed and no Git runner is handed out yet, because an adapter that runs Git by itself in a directory that the application shares
runs it without the fixed configuration of ADR 0013; which of the two the first adapter needs is for FR-15 to decide, and it adds it here. What is in `Dir`
is what the application wrote, so a hook opens a path in it without following a link that the application put there. A hook has no fence of the writer
lock: it writes only while its context lives, and a write can still land in the moments after the lock was lost, as the application's can.

**No status or API field changes.** A failed hook is a failed or noted check that exists already, so that nothing that reads the status
(`docs/agent-status.md`) learns a new word. The text of the failure of a hook is in the message of that check, and so in the status of the Treebind:
a hook puts nothing in its error that must not be seen there. The hint that goes with `CommitFailed` speaks of Git, which is not what failed when a
hook did, and the message says what did. The names of the points are in the log line that says a hook failed.

**An adapter is code of the agent, and a Treebind cannot name one.** `spec` has no field that makes a hook, there is no command that is run at a
point, and no plugin that is loaded: a hook is added to the `Set` where the agent starts, in a build of the agent. What the loop does for the code
at a point is give it the work tree and the paths, with the rights that the agent has. The reason is R-17: an application that shares the volume
must never be able to choose what runs in the container that holds the credential.

## Consequences

An adapter can be written against two names and one function type, and the loop is not changed for it. Which adapters there are, what they
write, and how a Treebind asks for one is for FR-15, in the milestone of the adapters, and may need an API field and its own decision.

A `BeforeCommit` hook that always fails stops every commit of the Treebind, which is what it is for: an export that failed must not be followed by
a commit of the files that it did not export. The Commit check says why, in the words of the hook. An `AfterPull` hook that always fails is said at
every pull and never undoes one, and the checkout is as the pull left it.

The cost is a nil check of the `Set` and two calls that do nothing at every pull and commit of an agent without adapters. Tests pin that such an
agent pulls and commits as before (`TestAnAgentWithNoHooksPullsAsBefore`, `TestAnAgentWithNoHooksCommitsAsBefore`). A `BeforeCommit` hook runs at every scan
that hands files over while the commit is refused or waits, and costs what it costs each time, up to a minute, during which the pull waits: a hook is quick
and does nothing when there is nothing to do.
