# 0055. The agent leaves out of its commits a file that holds a new secret, by the rules of gitleaks

- Status: accepted
- Date: 2026-11-30
- Issue: #65
- Extends: [ADR 0052](0052-the-agent-commits-only-what-had-settled-and-leaves-out-a-sqlite-database-in-use.md), whose
  read of each file now scans it, [ADR 0054](0054-the-treebind-says-that-changed-files-are-left-out-in-a-condition-that-names-none.md),
  with a reason of `FilesLeftOut`, and [ADR 0031](0031-the-agent-commits-the-files-that-have-settled-as-literal-paths-in-one-commit-by-one-author.md),
  with lines at the end of a message
- Extended by: [ADR 0073](0073-the-agent-leaves-out-of-its-commits-a-file-larger-than-a-limit.md), which leaves out a file for its size by the same means, with a line of the message and a reason of `FilesLeftOut` of its own

## Context

An application writes tokens and keys into its files, and the agent commits and pushes what it writes (FR-19, R-1). The
names that the agent never commits (ADR 0022) catch `.env` and `id_rsa`, and not a token in `config/app.yaml`. A secret
that is pushed is in the history of the repository for good: the agent never rewrites it.

gitleaks has the rules that most hosts and teams know, under the MIT licence, and its README says that it is feature complete
and gets only security fixes. Linked as a library, it brings about 60 modules and 7 MB into the agent, which holds the deploy
key and the token. A matcher of our own over its rule file brings none.

## Decision

**The rules of gitleaks, matched by code of our own.** `third_party/gitleaks` holds the rule file of gitleaks v8.30.1 and its
licence, and `hack/secretrules`, a module of its own, generates Go code of the rules from it (`make secret-rules`). The agent
links no new module. `internal/agent/secretscan` matches them as the public documentation of gitleaks describes: keywords,
the secret group, entropy, and allowlists of paths, regular expressions and stopwords, with the conditions OR and AND. Where
the documentation says nothing, a test decides: it compares the findings of the matcher with those of gitleaks itself, used
as a library in the module of `hack/secretrules`, on a corpus that is made when the test runs, from the regular expressions of
the rules and cases written by hand (`make secret-golden`). The two agree on every finding of every rule. The golden file holds
no secret: a file, a rule, a line and a fingerprint.

**Rules with a recognisable format, and private keys.** `generic-api-key` is off: it finds a value that looks random beside
a name such as `password`, which is often not a secret, and alone it takes most of the time of a scan. What only it would
find, such as `db_password = "..."`, goes through. There is no setting to turn it on yet.

**In the commit step, in the same read.** The commit step reads every file that it commits for the name of its blob, and
holds what Git staged against that name (ADR 0052). It writes the same bytes to the scan, so that what is committed is what
was scanned: a file written between the read and the staging is staged as something else, and taken out. The commit step is
the only place where content of the volume enters a commit: a resolution of a conflict builds its commits from commits
(ADR 0034), and the projection for `spec.repository.path` makes commits of commits (ADR 0036), and keeps their messages.

**A file with a new finding is left out, and the rest is committed and pushed.** A finding is a rule and the secret that it
matched. It is new when the version of the file at `HEAD` does not have the same rule with the same secret, wherever it
is: a file whose repository version already holds a secret keeps syncing. The version at `HEAD` is read and scanned only
when the new content has a finding. When the file is the only change, no commit is made. The agent looks at the file again
at every commit, and while the scan sees it as it was, it is left out again without a read.

**A file larger than 10 MiB is committed without a scan**, and the commit says so. The patterns of the spec take files out
of the scan, and the commit says nothing of those.

**The commit says so.** Every commit made while a file is left out, or that holds a file that was not scanned, ends with a
line for each, after the message of the template:

```
treebind: sync 3 file(s)

Treebind-Left-Out: "config/app.yaml" (secret: github-pat)
Treebind-Not-Scanned: "exports/dump.json" (larger than 10 MiB)
```

The lines are trailers, as Git reads them. The path is quoted as Go quotes a string, so that a name cannot add a line or a
trailer of its own. There are at most 20 such lines, the others are counted in a line of their key, and the message never
gets longer than the 64 KiB of a message.

**The settings come from the spec only:** `spec.commit.secretScan.mode`, `leaveOut` by default or `disabled`, and
`spec.commit.secretScan.exclude`, the patterns of the files that are not scanned, as those of `spec.paths`. A comment in a
file, such as `gitleaks:allow`, is not honoured, and nothing in the repository changes what is scanned: anyone who can push
could. The mode is an enum and not a boolean, so that a mode that reports without leaving out can come later, and it is not
`off`, which YAML 1.1 reads as `false`. The operator sets the variables of the agent only when they are not the defaults, so
that the pod template of a Treebind without the setting does not change.

**The matched text is never written.** The scan keeps a rule and a SHA-256 of each secret. The log, the `Commit` check of the
report and the message of a commit name the file and the rule. The condition `FilesLeftOut` names no file (ADR 0037,
ADR 0054): it counts the files with the reason `SecretFound`, the first of its reasons, because it is the one to act on first.
A file counts until a scan no longer lists it as a change, or a commit that looked at it takes it.

**Bounded time and memory.** The scan reads a file in windows of 1 MiB that overlap by 64 KiB, so a match of up to 64 KiB is
found wherever the windows are cut, a private key among them. A rule whose every match holds one of its keywords and is of
a bounded length, which the parse of its expression shows, is matched only in regions around the places of its keywords,
which a test holds to find what the whole window finds. On one core of an 8-core x86-64 machine the default rules scan 6 to
30 MB a second, the rules take about 5 MiB of memory, and a whole process that scans a file of 10 MiB peaks at 16 to 19 MB.
The default memory limit of 128 Mi stays. The read of a file is given 1 second more for every 256 KiB, 40 seconds for 10 MiB,
which the watch of the agent is promised as the read is (ADR 0030).

## Consequences

- An upgrade turns the scan on for every Treebind that syncs both ways. A file that was committed before can stop being
  committed, while it holds a secret that its repository version does not.
- A file that is left out has an edit that is not committed, so a pull that changes it is refused until a person deals with
  it, as for any local edit (ADR 0020).
- Commits that were made before the upgrade and wait for a push are not scanned.
- Anyone who can read the repository reads the path and the rule in the message of a commit.
- What is not caught: a value that only `generic-api-key` finds, a secret that no rule has a format for, one that is
  encoded (base64 of a token) or cut over lines, one in a file larger than 10 MiB or of an excluded pattern, one that the
  version of the file in the repository already holds, and one longer than 64 KiB. A rule's keyword that is written with a
  letter outside ASCII that folds to an ASCII one, such as the Kelvin sign, is not looked for.
- A new release of the rules is `make secret-rules secret-golden`, after the version in `hack/secretrules/go.mod` moves.

## Alternatives

- **gitleaks or Betterleaks as a library.** No matcher to own, and 50 to 60 modules and 7 to 15 MB more in the binary that
  holds the credentials, with known vulnerabilities reachable in their dependencies. Neither is faster.
- **Block at the push.** The commit with the secret would be on the branch of the checkout, and every later push would be
  blocked by it, because the agent never rewrites history.
- **Honour `gitleaks:allow` and a `.gitleaks.toml` of the repository.** Anyone who can push could allow a secret.
- **`generic-api-key` on.** Many more findings, most not secrets, and twice the time.
