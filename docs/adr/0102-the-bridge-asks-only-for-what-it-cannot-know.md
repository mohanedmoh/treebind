# 0102. The bridge asks only for what it cannot know

- Status: accepted
- Date: 2026-12-24
- Issue: #70
- Supersedes in part: [0101](0101-the-bridge-is-a-program-beside-the-application-with-one-endpoint.md), that every field of the settings has to be there

## Context

ADR 0101 wants all twelve fields of the settings, because a default would decide about somebody's data. Nine of them have the same value in nearly every
installation. Whoever sets up a bridge has to read about all of them before anything runs, and copies them from a page without a choice having been made.

## Decision

**Only the driver and the object have to be there:** the command, the field with the ID, and the fields that go into the file. The bridge cannot know them.

**Every other field has a default, and where it decides about data it is the careful one.** Nobody wins a conflict (`report`), no object is removed
in the application (`removeObjects: false`), and one pass removes at most 10 on a side (`maxRemovals: 10`). With these, a change that a person made is
written over only when that person or another one asks for it. The other fields are the paths, the port and the time between two passes.

**The line that the bridge logs at its start has what decides about data,** so that a default is seen without the settings being read.

A field that is not known stays an error. A word that is misspelt would otherwise count as one that was left out.

## Consequences

- A setting that somebody forgot is not noticed at the start. With the careful values, what happens then is a report and not a loss.
- These defaults are part of what users rely on. To change one that decides about data is a breaking change.

## Alternatives considered

- **All fields, as before.** It protects from a default that does harm, and none of these does.
- **Defaults for the paths and the port alone.** It would ask for the three choices about data in every installation, when the first answer is nearly always the
  careful one.
