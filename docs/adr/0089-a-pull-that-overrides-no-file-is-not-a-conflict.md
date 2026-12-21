# 0089. A pull that overrides no file is not a conflict

- Status: accepted
- Date: 2026-12-21
- Issue: #459
- Supersedes in part: [ADR 0034](0034-the-agent-resolves-a-conflict-by-the-policy-of-the-treebind-one-file-at-a-time-in-the-update-of-a-pull.md),
  where every resolution makes the `Conflict` check `Passed` with `ConflictResolved`
- Extends: [0037](0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md),
  whose `Conflict` condition follows the check as it did, with no change to the operator

## Context

ADR 0034 calls any divergence a conflict: when the checkout and the branch each have commits that the other lacks, the pull applies
`spec.sync.conflictPolicy`, and the `Conflict` check says `ConflictResolved` with the counts. A push that loses a race to another
writer comes to that, and the next pull brings the two sides together.

The soak of #294 ran v0.0.1-alpha.8 for 9.3 days: a `bidirectional` Treebind on github.com, with the application writing under
`app/` and a second writer under `remote/`, so that no file was ever changed by both. The `Conflict` check passed 728 times with
`ConflictResolved`, and 728 of 728 said `for 0 file(s) that both changed`; none said that a file could not be put on the winner's
version. From the first of them, on the first day, the `Conflict` condition said `ConflictResolved` for the rest of the run.

Its message is written for a person who finds a file of theirs gone and looks for the version that lost (#292): with `followRemote`
it says that the repository's version of a file that both sides changed was taken and that the commits of the volume are kept only
on the volume. For these 728 there was no version that lost. The application's changes were in the commit that the agent put on the
repository's tip and pushed, and the parked commit held the same change on another parent. A reader who opens the condition to see
whether data was lost is sent to a ref, and finds nothing there that is not on the branch. And a Treebind whose two writers never
touch the same file showed `ConflictResolved` for its whole life, so the condition could not tell a run in which a file was
overwritten from one in which none was.

## Decision

**A resolution is a conflict only when it overrode a file or dropped one**: when the winner's version of a file that both sides
changed to different things was taken (`Resolution.Overridden > 0`), or a file of the side that lost could not be put on the
winner's version (`Resolution.Dropped` is not empty). `Resolution.Conflicted` in `internal/agent/pull` says it. Only such a
resolution makes the `Conflict` check `Passed` with `ConflictResolved`, and only it has a line `msg=conflict` in the log.

A resolution that overrode nothing and dropped nothing is a **reconciliation**. The pull runs as before: it makes the same commit,
keeps the commits of the checkout when it moves to the tip, runs the hooks of `AfterPull`, makes the agent ready and asks for a push
at the next scan when it made a commit. Only the ref that keeps the commits of the checkout is in another place, below. The `Conflict` check is left as it was, so the `Conflict`
condition is too: `NoConflict`, or the last resolution of a conflict. A reconciliation that follows a failed check puts back what
the check said before the failure, as every pull that passes without a conflict does. The `Pull` check says what was done without
saying that a conflict was resolved: `brought the checkout and the repository together by <policy>, with no conflict`, how many
commits each side had, that no file was changed on both sides in different ways, where the checkout moved, the commit that was
made or that none was, and the ref that keeps the commits of the checkout when there is one. A resolution of a conflict keeps
its message.

A resolution that cannot be made is not changed: it fails the `Pull` check and the `Conflict` check with the reason of the update,
whether or not a file was changed on both sides, because local work waits for it either way.

**The commits of the checkout are kept in a namespace for each kind.** When the checkout moves to the tip, which is always with
`followRemote` and with `followLocal` when both sides hold the same files, a conflict keeps them under `refs/treebind/local/<number>`,
as ADR 0034 has it, and a reconciliation under `refs/treebind/reconciled/<number>`, numbered, loose and never pushed in the same way.
A merge of `followLocal` keeps them in the history of the branch and makes no ref, as before.
Each namespace keeps its own last 20 (`Options.LocalRefs`), and the tidy after a resolution counts only the refs of its own kind.
The `Conflict` check names the ref of the last conflict, and the reconciliations stopped replacing that check: in one shared
namespace two writers of different files, which make a reconciliation at each push that loses a race (728 in 9.3 days in the
soak, one every 18 minutes), would remove the ref that the check names after 20 of them, about 6 hours, while the check and the
message of the condition still sent a reader to it. Before this record each of those pulls put its own ref in the check, so the
ref that it named was always the newest. Which namespace is known before the ref is written: the files that both sides changed
are counted when the two sides are compared, and the ones that cannot be carried are found when the tree of the resolution is
made, both before the ref.

Two other ways were looked at. A reconciliation could keep no ref at all, since every change of the checkout is in the commit that
it makes; the journal, the repair after a kill and the hooks of `AfterPull` do not read the ref, and the objects stay, because the
agent never prunes. But the commits of the checkout as the agent made them, with their messages, authors and signatures, would be
kept by no ref, ADR 0034 promises that they are kept with `followRemote`, and the two sides that hold the same
files, which a host that rewrites what it is sent makes at every push, would lose the ref that the pages on echo loops and
recovering name. A namespace shared with a tidy that spares the ref of the last conflict would need to know which ref that is
across restarts of the agent, which the name of the ref says for nothing and a file in the state directory would have to.

The operator is not changed, and no reason is new.

## Options not taken

- **As it was, with a sentence in the docs and the message** that `ConflictResolved` says that the two sides diverged, and not that
  anything was overridden. The condition would still say `ConflictResolved` for the life of a Treebind with two writers, and its
  message would still send a reader to a ref for a version that does not exist.
- **A new reason of the check that the operator maps to `NoConflict`.** The agent has the counts and decides; a new reason is API
  (ADR 0004) and has to be spelled in the agent, the operator, the reasons test and the docs, to say the same thing as a check that
  is left as it was.
- **The counts in the report**, so that the operator could say "for 0 files that both changed, nothing was overridden" in the message
  of the condition. A field of the report for a message that should not be there at all; and the condition would still say
  `ConflictResolved` for the whole run.

## Consequences

- For two writers that change different files, the `Conflict` condition is rarely anything but `NoConflict`. It says
  `ConflictResolved` when a file was overwritten or left out, which is when the message of the condition and the ref are of use.
  The event `ConflictResolved` and the metric `treebind_sync_outcome_changes_total{condition="Conflict", reason="ConflictResolved"}`
  follow the condition ([ADR 0038](0038-the-operator-records-an-event-and-a-metric-where-it-writes-a-condition-of-the-sync.md)), so
  they count only the changes to a conflict that was resolved, as they were meant to.
- A reconciliation is in the `Pull` check and its log line, and nowhere else. A person who wants to know how often the push lost a
  race reads the log (`brought the checkout and the repository together`), or the `NonFastForward` of the `Push` check.
- The ref that the `Conflict` check names stays until 20 more conflicts have been resolved, as before, however many reconciliations
  come between. The Git directory holds at most 20 refs of each kind besides the 20 recovery refs; its check does not look at the
  refs (ADR 0019), and the repack keeps what every ref reaches (ADR 0043), so `refs/treebind/reconciled` needs neither.
- The commits of two sides that hold the same files, which a host that rewrites what it is sent makes, are under
  `refs/treebind/reconciled/<number>` now, and not under `refs/treebind/local/<number>` as before. A person who looked there for the
  commits of a reconciliation looks in the new namespace; the `Pull` check names the ref.
- The commit that a reconciliation makes keeps the message of ADR 0034, with `for the 0 file(s) that both changed`, which is true.
- A Treebind that was `ConflictResolved` only from reconciliations becomes `NoConflict` when its agent is replaced by one of this
  release, as after any restart.
