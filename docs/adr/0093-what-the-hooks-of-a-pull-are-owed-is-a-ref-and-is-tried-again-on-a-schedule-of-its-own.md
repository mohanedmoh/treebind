# 0093. What the hooks of a pull are owed is a ref, and is tried again on a schedule of its own

- Status: accepted
- Date: 2026-12-22
- Issue: #479
- Extends: [0086](0086-the-loop-of-the-agent-has-two-named-points-for-code-that-is-not-its-own.md), whose runs of `AfterPull`
  were kept in memory, came again only after a pull, and were told no files
- Extends: [0024](0024-the-agent-pulls-on-a-schedule-that-spreads-the-load-and-waits-longer-while-the-repository-fails.md),
  whose loop has one more kind of turn

## Context

The first use of `AfterPull` is to tell an application that its files changed (#479), so that it reads them again. ADR 0086 leaves
three gaps for that.

- A run that failed is kept in the memory of the agent. A restart forgets it, and the application then keeps its old version until the
  next change, with nothing that says so. Pods are replaced at every upgrade.
- A run that failed is tried again after the next pull. With a webhook of the Git host and a long `spec.sync.interval` that can be an hour,
  for an application that was starting and is up ten seconds later.
- A hook is told two commits and no files. A pull that moves the checkout does not always change a file: when the pull request of a
  Treebind is squashed, the branch gets the files that the volume has already, as another commit. The application is not to be made
  to reload for it.

## Decision

**What is owed is one ref, `refs/treebind/hook-from`, in the agent's own Git directory.** It is there while a run is owed, and it is at the
commit that the checkout was at when the hooks were last up to date. A pull sets it immediately before it moves the checkout, behind the
fence of the writer lock and before the journal of the update, unless it is there already: the hooks missed what came after the first
commit, however many pulls followed. The first checkout of a volume sets it to the empty tree. It is deleted once every hook of the point
ran well. An agent that starts looks at it before its first pull.

A ref, and not a file of the state directory, because Git then keeps the commit that it is at from being removed.

**What changed is the difference between the files of the ref and of the checkout,** asked when the hooks run. When there is none, no hook runs and
the ref goes. That one comparison is the answer for a squashed pull request, for an update that was cut off and put back, and for a stop between
the ref and the update. After a conflict it has only the files that changed on the volume, with either policy. The names are in the event as
`Changed`. It is nil, for every file, when there are too many to list or nothing says where the run began.

**A run that failed is tried again after 10 seconds, and the wait doubles to 5 minutes.** It is a third kind of turn of the loop, beside the pull
and the scan, and not a goroutine: a hook never runs while a pull writes files, and never without the writer lock. A pull that changed a file
runs the hooks at once. Neither a pull that found nothing nor one that failed brings a run closer. The wait goes back to 10 seconds only after a
run that went well.

**A hook never holds back a sync.** When the ref cannot be written, the update is applied, and the message of the Pull check says that the hooks are not
told of it. While the journal of an update that was cut off is there, its files may be half written, and the hooks wait until a pull has
put them right.

**A ref that cannot be read is a run that is owed from nowhere.** A machine that loses its power can leave the file of a ref empty. Git then neither
moves nor deletes that ref, tried with 2.34, 2.56 and 2.98, so the agent reads and removes the file by itself. The hooks are told that every file may
have changed: an application that reads its files once too often is better than one that keeps an old version.

An agent with no hook of `AfterPull`, which is every agent today, writes no ref, has no third turn and runs no Git command more.

## Consequences

- A hook can be run twice for the same files: when the agent is stopped between the run and the deletion of the ref, and when a hook after it at the same
  point failed. ADR 0086 asked every hook to be written for that already.
- While a run is owed, what the application itself changes and the agent commits counts as changed too. It costs at most one run.
- A hook that takes its whole minute at each try holds the loop for a minute in every six. Pulls, scans and commits go on in between.
- What is owed is not in the status by itself. The message of the Pull check says a run that failed until one goes well, also when no pull comes
  between.

## Alternatives considered

- **A file in the state directory with the two commits.** Nothing would keep the first commit from being removed, so that the files could not be
  listed any more, and a torn file is one more thing to put right.
- **The commit of the last run that went well, kept always.** It would tell the application of the commits of its own files, unless every commit moved
  it too.
- **Running the hooks beside the loop.** A slow application would not hold up a sync, but it could read files that a pull is writing, which is what the
  hooks are there to avoid.
