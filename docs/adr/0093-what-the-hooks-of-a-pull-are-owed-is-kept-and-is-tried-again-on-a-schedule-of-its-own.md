# 0093. What the hooks of a pull are owed is kept, and is tried again on a schedule of its own

- Status: accepted
- Date: 2026-12-22
- Issue: #479
- Extends: [0086](0086-the-loop-of-the-agent-has-two-named-points-for-code-that-is-not-its-own.md), whose runs of `AfterPull`
  were kept in memory, came again only after a pull, and were told no files
- Extends: [0024](0024-the-agent-pulls-on-a-schedule-that-spreads-the-load-and-waits-longer-while-the-repository-fails.md),
  whose loop has one more kind of turn
- Extended by: [0094](0094-the-agent-calls-a-service-of-the-namespace-after-a-pull.md), which adds the first hook and a field of the report for it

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

**What is owed is one small file, `hooks-owed`, in the state directory.** It is there while a run is owed, and says the commit that the checkout
was at when the hooks were last up to date, and the commit that they were last tried for. A pull writes it immediately before it moves the
checkout, behind the fence of the writer lock and before the journal of the update, unless it is there already: the hooks missed what came
after the first commit, however many pulls followed. The first checkout of a volume writes it with no commit, before the branch is made, also
over one that a checkout before it left: a person who starts again empties the Git directory, and this file is not in it. It is
removed once every hook of the point ran well. It is written aside, synced and renamed, as the journal is.

**What changed is the difference between the files of that commit and of the checkout,** asked when the hooks run. When there is none and the hooks were
not tried yet, no hook runs and the file goes. That one comparison is the answer for a squashed pull request, for a change that was taken
back before the hooks ran, and for a stop between the file and the update. After a conflict it has only the files that changed on the volume, with either policy.
The names are in the event as `Changed`.

**A run that was tried for another commit is about every file.** An application that answers with an error may have read the files all the same, and
files that are bad are a good reason for the error. When the change is then taken back, nothing differs from the start of the run, and the
application still has the bad files. So the agent writes the commit into the file before the first hook runs. Once the checkout has moved on
after a try, the run is not forgotten without a hook that ran well, and `Changed` is nil, which says that every file may have changed. It is nil
too when there are too many files to list, or nothing says where the run began.

**An update that was cut off counts as tried.** Its files, or some of them, are on the volume for as long as no agent runs. An application that
starts in that time, as after the loss of a node, reads them by itself, and when the change is taken back before the agent is there again,
nothing differs from the start of the run.

**The loop looks at the file and not at how the pull went.** It does so at the start, and after every pull while nothing is due. A Git that is killed after it moved
the branch fails the pull, and the files are on the volume. While the journal of an update that was cut off is there, its files may be half
written, and the hooks wait until a pull has put them right.

**A run that failed is tried again after 10 seconds, and the wait doubles to 5 minutes.** It is a third kind of turn of the loop, beside the pull
and the scan, and not a goroutine: a hook never runs while a pull writes files, and never without the writer lock. A pull that changed a file
runs the hooks at once. Neither a pull that found nothing nor one that failed brings a run closer. The wait goes back to 10 seconds only after a
run that went well.

**A hook never holds back a sync.** When the file cannot be written, the update is applied, and the message of the Pull check says that the hooks are not
told of it. A file that is there and cannot be understood, as after a machine that lost its power, is a run about every file: an application that
reads its files once too often is better than one that keeps an old version.

An agent with no hook of `AfterPull`, which is every agent today, writes no file, has no third turn and runs no Git command more.

## Consequences

- A hook can be run twice for the same files: when the agent is stopped between the run and the removal of the file, and when a hook after it at the same
  point failed. ADR 0086 asked every hook to be written for that already.
- While a run is owed, what the application itself changes and the agent commits counts as changed too. It costs at most one run.
- After a run that failed, the next change is told as one of every file, also when the application was only down.
- A hook that takes its whole minute at each try holds the loop for a minute in every six. Pulls, scans and commits go on in between.
- A run that failed is in the report until one goes well, also when no pull comes between. It was in the message of the Pull check before there
  was a hook, and is a field of its own since [0094](0094-the-agent-calls-a-service-of-the-namespace-after-a-pull.md).

## Alternatives considered

- **A ref in the agent's own Git directory,** at the commit where the run begins. Git writes a ref without syncing it, so a machine that loses its power can leave the
  file of the ref empty, and Git then refuses to fetch and to pack for that one ref, tried with 2.34 and 2.98. What is owed to an application would
  stop the whole sync until a person removed the file. A ref would keep the commit from being removed, but this agent removes none (ADR 0043), and
  a commit that is gone is a run about every file.
- **The files that were changed, as a list in the file.** It would have to be joined at every pull and every commit, and can be as long as the repository.
- **Every commit that the hooks were tried for,** so that the files that the application may have read can be told one by one. The list grows while the application
  is down, for the sake of a few names.
- **The commit of the last run that went well, kept always.** It would tell the application of the commits of its own files, unless every commit moved
  it too.
- **Running the hooks beside the loop.** A slow application would not hold up a sync, but it could read files that a pull is writing, which is what the
  hooks are there to avoid.
