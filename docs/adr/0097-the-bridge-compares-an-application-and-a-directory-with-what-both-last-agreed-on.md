# 0097. The bridge compares an application and a directory with what both last agreed on

- Status: accepted
- Date: 2026-12-23
- Issue: #70
- Builds on: [0093](0093-what-the-hooks-of-a-pull-are-owed-is-kept-and-is-tried-again-on-a-schedule-of-its-own.md) and
  [0094](0094-the-agent-calls-a-service-of-the-namespace-after-a-pull.md), the call that the agent makes after a pull

## Context

A Treebind syncs files. Many applications keep what people make in them in a database: the workflows of n8n, the alert rules of Grafana. For
them something has to write each object to a file, and to bring a file that came from Git into the application.

Two jobs that do that by themselves, an export on a timer and an import after a pull, lose changes. A pull writes version 2 of a workflow.
The timer of the export fires before the import has run, writes version 1 from the database over the file, and the agent commits it. The
change from Git is undone, and nothing reports a conflict.

## Decision

**One program, the bridge, does both, and never two things at once.** It runs beside the application and answers the call that the agent
makes after a pull. It holds no Git credential and no Kubernetes credential, and the agent and the operator do not change for it.

**It compares three states of each object:** the one in the application, the one in the file, and the **ledger**, which has the version that
each side had when both were last in step. Two states say that something differs, and only the third says which side changed.

| In the application, against the ledger | In the file, against the ledger | What is done |
| :-- | :-- | :-- |
| The same | The same | Nothing |
| Changed or new | The same, or never there | The object is written to its file |
| The same, or never there | Changed or new | The file is imported |
| Changed or new | The same change | The ledger learns it |
| Changed or new | Another change | Conflict |
| Removed | The same | The file is removed |
| The same | Removed | The object stays, and is reported. With an opt-in it is removed |
| Removed | Removed | The ledger forgets it |
| Removed | Changed | Conflict |
| Changed | Removed | Conflict |

The ledger has one version for each side, because an application can keep an object in a form of its own. That form is no change, and nothing
is exported for it.

**In a conflict neither side is written, and it is reported.** A person can choose that Git wins or that the application wins. The object is
then handled as if the other side had not changed, and the report says that a change was written over.

**An edit that is not published counts.** Some applications hold a draft beside the published version. The file has the published one, since
that is what runs, and because a draft that saves itself while somebody works on it would be one commit after another. When Git changes the
object, an import would write over the draft, so that is a conflict too, also where the application wins, until somebody publishes the draft
or drops it.

**The ledger has what is about to be written, and what was there, before a side is written.** A process can be killed between a write and the
ledger, and a call that takes seconds can be cut off. The next look finds one of three things:

- What was to be written. Both sides are in step.
- What was there before. Nothing was written, and it is planned again. In the application this is told by the revision and not by the content,
  because a person can bring the old content back.
- Something else. Somebody was at it who may not have seen the other side, or the call left a part of the object. Both sides then count as
  changed until they are the same, also when one of them goes back to a version from before.

A file that was written counts only once a later pass has found it there, because a pull that was under way can have written over it. What a
call that was cut off left in the application never goes to Git, also where the application wins.

A call that failed halfway and says so is no such case, as when n8n saves a workflow and then refuses to publish it. The ledger has the
revision at which the call left the object, so that this is not taken for the work of a person, and the call is made again. That is so also when Git
has taken the change back meanwhile and both sides are the same: the edit that the call left still has to go.

**A file is used only when no pull can be writing it.** Git writes files in place, so a file can be there in part or be gone for a moment.
While the agent waits for the answer to its call, its loop stands still, and what the bridge reads then is whole. In a pass that the bridge
starts itself, on its timer, a file that differs from the ledger counts only when the pass before saw the same. An object is removed only in
a pass that the agent asked for.

**A removal looks like a mistake when it is one of everything, or of many.** An application that was installed anew, a key that may not see
the objects and a volume that is not the right one all look as if everything had been removed. When a side has none of the objects that it
had, nothing is removed on the other, and when more than a limit of them are missing, none of these is. The ledger holds each of them
back until both sides have it or neither, because an empty application has an object again as soon as somebody makes one. The rest of the pass
goes on. A list that failed or was cut off is not planned from.

**With no ledger nothing is done until the bridge is asked for the first time.** The agent calls after its first checkout. Until then the
directory is not the one of the repository, and a file that the bridge put there would make the agent refuse the directory, or be written
over. Whoever removes the ledger to start over asks for a pass too.

**The ledger holds hashes and never content.** It is on the claim, in a directory of the bridge beside the synced one, so that it is in no
commit. One that is lost or torn is an empty one: what is equal on both sides agrees, what differs is a conflict, and what is on one side only
goes to the other.

**What is in the directory comes from the repository, and is not trusted.** A link in the place of a file, or on the way to the directory, is
refused. It could bring another file of the volume into the application, or lead the bridge into the directory of the sync agent. The ID of
an object has to be a plain file name, and an object has 5 MiB at most.

**The bridge knows no application.** What it needs of one is three verbs: list the objects, put some, remove some. A **driver** for each
application gives them. The person who installs the bridge names the driver, and nothing in the repository or in the application can. A driver
owes the bridge that

- a list has every object, or is an error,
- every write gives an object another revision, also one that brings back what was there before, and one that saves an edit which is not published,
- what a call wrote is in every list after it, and once a call has ended, also with an error, nothing of it is written any more,
- an object that is no longer at the revision of the list is not written,
- one that is written keeps its ID and is there all the time, because an object that is gone counts as removed by a person,
- one that is written keeps what the canonical form leaves out, which the bridge does not see,
- each object that it was given has a reply, with what the call left of it and not what somebody made of it since. Where the driver cannot tell, it
  leaves the reply out, and the next look decides,
- each call ends by itself, since the bridge cuts none off.

The decision is one pure function, `bridge.Plan`. It is tested with every combination of the states and the settings. What carries it out
looks at a side again immediately before it writes it. Both together are tested with random histories of people, pulls, failures and stops, in
which no change of a person may get lost without a report, but for the limits below.

## Consequences

- A conflict ends when both sides are the same. A person makes them the same, or chooses who wins. To remove the ledger ends none in which both sides
  have the object. What a call left of a new object can also be removed in the application, and the file is then imported again.
- A removal that is held back ends when both sides have the object, or neither. A higher limit does not release it.
- The last object of an application cannot be removed from the application's side: the list is then empty, and the file stays. Removing the
  file in Git settles it.
- After an application was installed anew with an empty database, its objects do not come back by themselves. A person who wants them back
  removes the ledger. A new database that has some of the objects before the first look has not lost everything, and the others count as
  removed, up to the limit.
- An application that was restored from an older backup looks as if somebody had changed its objects back, and the old versions go to Git.
  Whoever restores one removes the ledger first. The same comes of one whose database loses its last writes with the power. The commit shows it.
- An object whose file was removed in Git and that stayed in the application is reported at every pass. When somebody changes it there, it is
  a conflict. The opt-in to removal takes effect at the next call of the agent. When more such objects than the limit are there by then, they are
  held back.
- An object is never removed in the application when its list takes longer than the agent waits for the answer. That is reported at every pass.
- When one side wins, the report of a change that was written over is the one of that pass. A bridge that is killed before it reports does not do so
  later.
- On the bridge's own timer a change of a file takes two passes.
- When Git changes a file that was exported and not committed yet, the agent decides, by its own conflict policy
  ([0034](0034-the-agent-resolves-a-conflict-by-the-policy-of-the-treebind-one-file-at-a-time-in-the-update-of-a-pull.md)).
- The agent makes no call for a repository that has no commit, nor for a hook that is added to a Treebind in sync until a pull changes a file,
  nor for one whose `paths` match nothing. Somebody else has to ask for the first pass then.
- One bridge works on a directory. A lock in its own directory keeps a second one on the same node out.

Some things look the same to the bridge, and it takes them for the second:

- An object that was never in step, as after the ledger was lost, and that somebody removed on one side, and one that is new on the other. It comes
  back.
- A new object that was written when the bridge was stopped and that somebody removed before the next look, and one that was never written. It
  is written again. So is a file that Git took back in that time to exactly what was there before.
- A file that a pull writes for longer than the time between two passes, and one that rests. Only a pass that the agent waits for is safe
  from that.
- An edit that a call left in the application when the bridge was killed, the ledger was lost or the driver gave no reply, and one that a person
  has not published. The next change from Git is in conflict with it. A request that the application still carries out after the bridge was
  killed is taken for the work of a person in the same way.

## Alternatives considered

- **The time of the last change instead of a ledger.** Clocks differ, a checkout gives every file the time of the pull, and an import gives
  the object a new time.
- **Asking Git which side is newer.** The bridge would need the Git directory, which the application's pod must not see (R-17), and Git does
  not know what the application had.
- **A ledger that is only written after a side was.** It is simpler, and after a stop it takes what the bridge wrote for the work of a person.
  In the random histories a version that Git had taken back was exported over again, and an import that had been cut off undid the next change
  of Git.
- **Content in the ledger, to merge both changes.** Two halves of a workflow that merge as text can be a workflow that nobody made.
- **Removing in the application by default, as Git says.** A mistake in Git would remove objects that have a history of their own in the
  application, such as the runs of a workflow.
- **Part of the sync agent.** Its container holds the credential of the Git host, and needs neither the credential nor the image of an
  application.
