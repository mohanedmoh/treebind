# 0098. An object of an application has one form in Git

- Status: accepted
- Date: 2026-12-23
- Issue: #71
- Builds on: [0097](0097-the-bridge-compares-an-application-and-a-directory-with-what-both-last-agreed-on.md), the bridge

## Context

The bridge writes each object of an application to a file, and tells by a hash whether an object changed.

An application promises nothing about how it writes an object. The order of the fields and the spaces can be others in the next version. Beside
what a person made, an export has times, counters and the state of the last run. One of n8n also has the name and the e-mail address of the
owner. Written as they come, these would be commits that nobody made, a diff in which the real change is hard to find, and personal data in the
history of a repository.

## Decision

**An object is compared and written in one form.** It is JSON in UTF-8. The fields of each object are in the order of their names, each
value is on a line of its own, moved in by two spaces for each level, and the file ends with a line end. A list keeps its order, since that can mean
something. A number stays as it was written, because to read it can change it: `12345678901234567891` is not a number that every program can hold.

**The fields that are kept are named, and not those that are left out.** A new version of an application adds fields, and one of them can be
the name of a person. The names are those of the outermost object.

**What two programs would not read alike is refused.** That is a field that is there twice in one object, which a merge in Git can leave behind: most
programs take the last one and say nothing. So is what could not be written again as it was read, as text that is not UTF-8. The object is then
reported, and neither side changes.

**A file says the ID of its object, and it is the name of the file.** Whoever copies a file and forgets the ID would otherwise replace another
object, or make one that no file has.

**The bytes are a promise.** They are in the repositories of people, and the ledger of the bridge has their hash. A test holds them, so that a new
version of Go cannot change them unnoticed. To change the form is a breaking change.

## Consequences

- The diff of a change has only the lines that changed. A text of many lines, as the code in a node of n8n, is one line in JSON, and so in the diff.
- A file that a person wrote with other spaces or in another order is the same object. It stays as it is until the object changes in the
  application.
- `1` and `1.0` are two versions. An application that is given one and writes the other keeps the object in a form of its own, which the ledger
  allows for.
- An object in which much is nested very deeply is refused, because the spaces would make a file of some KiB one of hundreds of MiB.

## Alternatives considered

- **The canonical JSON of RFC 8785.** It is made for signatures. It is one line, which no one can review, and it writes every number as a double,
  which changes large ones.
- **`jq --sort-keys`.** Every image that runs a bridge would need it, and it takes the last of two fields with the same name without a word.
- **A list of fields to leave out.** It is shorter, and the next version of the application adds one that nobody has listed.
- **YAML.** Code would be easier to read in a diff. The applications neither read nor write it, and it reads some texts as something else, such as
  `no` as a boolean.
