# 0079. The agent chooses from the measurements of its volume

- Status: accepted
- Date: 2026-12-18
- Issue: #102
- Extends: [ADR 0078](0078-the-agent-measures-what-its-volume-does-and-reports-it.md), which takes the measurements and left the
  choice to this record, [ADR 0017](0017-the-first-checkout-never-writes-over-data-it-did-not-put-there.md) and
  [ADR 0026](0026-the-agent-refuses-an-update-that-removes-many-files-and-keeps-the-commit-it-came-from.md), beside whose refusals
  the one of this record stands, [ADR 0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md), whose
  configuration gains a setting, and [ADR 0022](0022-the-agent-decides-what-it-syncs-with-gitignore-patterns-of-its-own.md), whose
  patterns can fold case

## Context

FR-23 asks that the agent chooses the scan interval, the use of events and the Git settings from what it measured of its volume,
and the issue asks that no choice trades safety for speed. Two answers are about safety.

**Case.** On a volume that holds one file for `README` and `Readme`, Git writes the second file of such a pair over the first and
only warns. The agent then sees the first as changed by the application and commits it. It was tried with the agent of the release
before this record on a volume mounted with `lowntfs-3g -o ignore_case`, with the Git directory on an ordinary disk, which that
file system needs because it does not keep the case of the names that it stores: at its first sync, with no edit by anybody, the
agent pushed a commit that deleted `README`, added `readme` with the content of `Readme`, and made `Readme` executable.

**The executable bit.** That last change is the second case: the volume gave every file the same mode with the bit set. Git finds
this out at `git init` from the file system of the Git directory and writes `core.filemode` in the config, which a volume that
differs there, or that was moved or remounted, no longer matches.

## Decision

The choice is one function of the measurements. An answer that is `unknown` is treated like the weaker one. With no measurement,
which happens only when the volume checks could not look at the volume, nothing is chosen.

| Measured | Chosen |
| :-- | :-- |
| `case` is not `keeps` | A commit that has two names, of files or of directories, that differ only in case is refused with the reason `CaseCollision`: at the first checkout, at the start of a checkout that is there, before a pull applies an update, and before a resolution writes its ref and its commit |
| `case` is `folds` | Every Git command runs with `core.ignorecase=true`, and the patterns of `spec.paths` match without regard to case |
| `executableBit` is not `yes` | Every Git command runs with `core.filemode=false`. It is never set to `true` |

- **The refusal writes nothing** and takes nothing away. A checkout that already holds such a pair, made by an earlier release or
  while the volume was taken to keep case, is refused at its start and kept, since it may hold commits that were not pushed. So
  is a first checkout that was cut off. The message says how to check out again, and what is lost by it.
- **A volume that could not be measured** is taken to fold case, and the message says that it could not be: nothing is to be
  removed for that, and a restart of the sync pod measures again.
- **An update that a release without the check left half applied**, and that brings in such a pair, is not undone: removing what
  it added would remove the file that the volume holds for both names, and the next scan would commit that. The journal stays,
  so that nothing is committed (ADR 0028).
- **`core.ignorecase`** is set by `git init` from the file system of the Git directory. Where that says nothing of the case and
  the volume folds it, a file that the volume gives back in another case would be a new file beside the tracked one, and a
  commit would hold both. It is forced only where the volume is known to fold.
- **The names are read as Git lists them** and only their hashes are held, so that a large tree is looked through too. A first
  checkout that is refused waits longer before each try, which fetches the branch again.
- **The names are compared as Unicode folds letters one by one.** It is what the file systems do for the letters that a repository
  is likely to have, and is not the table of any one of them: the dotless `ı`, which an SMB share takes for `I`, is not.
- **A volume that keeps case pays nothing:** no command is added for it.
- **The answers about links and events change nothing here.** A volume with no symbolic links fails a checkout that has one, with
  what Git said of it. The use of events, the scan interval and the fields of the status follow in the next change of #102.
- **The settle time stays the one of the Treebind.** No measurement justifies another: the agent opens each file again before it
  commits it (ADR 0052).

## Consequences

- A repository with such a pair cannot be synced to such a volume at all, where before this it was synced wrongly.
- A checkout made before this release on such a volume needs a person once.
- On a volume with no trustworthy executable bit, a file that the application makes executable is committed without the bit.
- **Not covered.** The case is measured in the state directory, so a volume that folds only in some folders, as ext4 can, is read
  by that directory. Two names that differ only in how a letter is composed (Unicode normalisation) are not found. A mount with
  `nocto` is not looked for. The measurement on a real volume is not part of CI: the unit tests give the agent the answers.
