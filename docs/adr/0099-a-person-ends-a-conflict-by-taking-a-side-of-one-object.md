# 0099. A person ends a conflict by taking a side of one object

- Status: accepted
- Date: 2026-12-24
- Issue: #70
- Builds on: [0097](0097-the-bridge-compares-an-application-and-a-directory-with-what-both-last-agreed-on.md), the bridge

## Context

When an object changed on both sides the bridge writes neither, and reports the conflict until both sides are the same. A person then had two
ways out. They could make both sides the same by hand, which for a workflow means to edit its JSON. Or they could set a side that wins, and that
one wins for every object from then on.

A removal that is held back, because it is one of everything or of many, had no way out but to bring the object back or to remove it on both
sides.

## Decision

**A person takes one side of an object that they name: Git, or the application.** What the other side has at that moment then counts as the
version that both last had. So only the side that was taken has changed, and the bridge does with it what it does with any change.

This is all that a choice is. It ends each of these in the same way:

| What is reported | Git is taken | The application is taken |
| :-- | :-- | :-- |
| Both sides changed | The file is imported | The object is written to its file |
| An edit that is not published | The file is imported over it | The published version is written to the file. The edit stays |
| What a call that was cut off left | The file is imported over it | It is written to the file: a person has looked at it |
| Removed in the application | The file is imported | The file is removed |
| Removed in Git | With the opt-in to removals the object is removed. Without it, it stays, is reported as before, and nothing of the choice is kept | The object is written to a file |
| A removal that is held back | As above, and it is no longer held back | As above |
| A file that is no object, as one with the marks of a merge in it | The import fails until Git has a better one | The object is written over it |

**A choice is for what is there now.** Whoever goes on from the other side afterwards is in conflict again. When the import fails, it is tried
again and needs no second choice, as long as nobody was at the object in the application since. When the pass itself fails, as with a full disk, the choice is not kept.

**A choice says nothing of the other objects.** Whether a side lost everything, or more than the limit, is told from what the ledger had before
it. Otherwise an application with a new database, in which a person takes one new object, would look like one that still has something.

**A person is not the agent.** While the agent waits for its answer it writes no file. When a person asks, a pull may be under way. So a pass for
a person is one like those of the timer: it begins some seconds after the one before, and a file that differs from that one is waited for. The
choice is then not used, and is made again. Only when the file has the version that both last had, and Git is taken, the choice is kept until the file has
rested. The next pass would write the version of the application to that file otherwise.

An agent that asks meanwhile goes first, since it has only some seconds. So a person would wait for as long as something asks in its place more often than
every 5 seconds. The agent waits longer than that before it asks again.

**A removal in Git that a person took is carried out in a pass that the agent did not ask for.** The person named the object, and the file was
gone in two passes. All other removals in the application wait for the agent, as before.

**A person who gives up before the pass began has taken nothing.** A pass that has begun is not cut off.

## Consequences

- A person can ask for the first pass, which nothing else starts for a repository that has no commit or whose hook matches no path (ADR 0097).
- To take the application's side of an object that only Git has removes its file. The history of the repository has it still.
- The choice is made for what the sides have when the pass looks, which can be some seconds after the person looked. A change of the other side
  in that time is given up too. The history of the repository has the versions of Git. Those of the application are lost there, unless it keeps
  versions of its own.
- Two people who take different sides get a pass each, one after the other. The second one finds both sides the same, and changes nothing.
  Where the application keeps the object in a form of its own, whoever takes the application then gets that form into the file.

## Alternatives considered

- **A winner for one object, in one pass.** An import that fails would need the choice again, or the bridge would have to remember it, and then
  it would also win over what a person makes in the meantime. A new rule would be needed for each of the reasons in the table.
- **A field in the file, or a label in the application.** The repository and the application would then choose what is written over, and the
  choice would stay there after it was used.
- **To remove the entry of the object from the ledger.** Both sides are new then, and that is a conflict too.
