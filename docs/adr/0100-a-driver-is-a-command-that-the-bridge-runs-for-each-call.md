# 0100. A driver is a command that the bridge runs for each call

- Status: accepted
- Date: 2026-12-24
- Issue: #70
- Builds on: [0097](0097-the-bridge-compares-an-application-and-a-directory-with-what-both-last-agreed-on.md), the bridge

## Context

The bridge knows no application. A driver lists the objects of one, puts some and removes some, and ADR 0097 has the rules that it has to keep.

Applications differ in how that is done. n8n has a REST API, and a command of its own image for what the API cannot do. Grafana has another API.
Whoever writes a driver knows the application, and seldom Go.

## Decision

**A driver is a command, in any language.** The person who installs the bridge names it in the settings. The repository and the application have
no way to name one. It is run once for each call, in the container of the bridge and with its environment. Its last argument is the verb.

| Verb | It reads | It writes |
| :-- | :-- | :-- |
| `list` | Nothing | `{"objects": [{"id", "revision", "edited", "body"}]}` |
| `put` | `{"objects": [{"id", "revision", "body"}]}` | `{"results": [{"id", "now": {"revision", "edited", "body"}, "error"}]}` |
| `remove` | `{"objects": [{"id", "revision"}]}` | `{"results": [{"id", "now", "error"}]}` |

- `body` is the object as JSON. `revision` is a text, and is empty for an object that is to be made.
- `edited` is true when the application holds an edit that is not published.
- `now` is the object as the call left it, also when it failed halfway, and is left out when nothing was written.
- `error` says why the application does not have the change.

**An output counts as a whole or not at all.** When the command ends with an error, when its output is cut off, or when there is something in it
that is not in the table, nothing in it is used. A list with a part missing would look as if a person had removed the rest. A field that is not
known is refused as well: with `edit` for `edited` the edit of a person would be written over without a word. An object that was put and has no
result is looked at again in the next pass.

**What it writes to its error output goes to the log, and the last line is the reason of a failure.** That reason also goes to the hook of the
agent, so a driver writes no secret there.

**The bridge does not end a driver that takes long.** One that is cut off leaves an object of which nobody knows the state. The driver has to
have a time limit for each of its own calls. Two things end it all the same: more than 256 MiB of output, and the end of the bridge.

**A driver leaves no process behind.** What is left can write to the application later. The bridge notices one that holds on to the
input, the output or the error output of the driver, and the call has then failed. One that let go of all three is not noticed, so this is a rule for whoever
writes a driver.

## Consequences

- A command that starts Node or Python for each call costs some tenths of a second to some seconds for each pass. A pass has one list and mostly
  nothing else, and all imports of it are one call.
- A driver is a file of a ConfigMap when the image has what it needs. No image has to be built for it.
- A new field in the output needs a new version of the bridge first. One in the input is ignored by a driver that does not know it.
- The whole list is held in memory.

## Alternatives considered

- **A driver in Go for each application, in the bridge.** Each one would be in the release of Treebind, and a fix for a new version of an
  application would wait for that.
- **A driver that keeps running, and is asked over a socket.** It saves the start of a process, and needs a protocol for its own failures and
  restarts.
- **One JSON document for each line.** It can be read bit by bit, but a list that was cut off after a line looks like a whole one.
- **Settings that say which URL to call for each verb.** No two APIs page, report or publish alike, and the settings would become a language.
