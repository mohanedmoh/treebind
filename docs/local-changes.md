# What the agent does with your application's edits: finding them, committing them and pushing them

For a Treebind whose `spec.sync.direction` is `bidirectional`, the agent looks at your directory for what the
application changed since the commit the checkout is at, waits until the changes are done, commits them, and pushes
the commits to the branch that it follows, or, when the Treebind asks for [pull requests](pull-requests.md), to a branch of its
own. It never forces the branch that it follows. A Treebind that only pulls (`direction: pull`) never
looks, never commits and never pushes. The decisions behind it are in
[ADR 0029](adr/0029-the-agent-looks-for-local-changes-with-a-scan-and-events-only-make-it-scan-sooner.md) for
finding the changes and in
[ADR 0031](adr/0031-the-agent-commits-the-files-that-have-settled-as-literal-paths-in-one-commit-by-one-author.md)
for the commit and
[ADR 0033](adr/0033-the-agent-pushes-the-commits-as-a-fast-forward-and-is-ready-after-its-first-push.md)
for the push.

The result is three checks in the agent's report, `Changes`, `Commit` and `Push`, and a line in its log when what one says
changes:

```
kubectl logs <name>-sync-0
kubectl describe treebind <name>
```

## What it does

- **It scans.** A scan is one read of your directory by Git, which lists the files that differ from the commit.
  The first scan is as soon as the checkout is made, and the next is 30 seconds after the end of the one before, or later on a
  volume where the events do not cover every writer and a scan is slow ([what the answers change](storage-support.md#what-the-answers-change)).
  A scan changes nothing: it does not touch the index or take a lock, so a scan cannot leave a stale lock behind.
- **It listens, to scan sooner.** The agent watches your directories for events of the file system and scans a
  second after one. An event never says what changed, and a missed event costs up to the wait of the scans, 30 seconds
  and never a change. On network file systems such as NFS and CephFS, writes by another client make no event at all, and
  the scan is the only thing that finds them, every 30 seconds, or less often when a scan is slow there.
- **It waits until a file is done.** A file settles when it has been the same for `spec.sync.settleTime`, 5 seconds
  when it is not set. A file that is still being written, or that is removed and written again as an editor
  saves, is not done. Each file settles on its own, so a log that is written all the time does not hold back the
  other files.
- **It leaves some files out, whatever the spec says.** The files of `.git`, a repository inside yours, the
  agent's own `.treebind` directory and, when the whole claim is synced, the hidden `.treebind-preflight-*` files at
  the top of it that [the check of the volume](pod-security.md#what-the-agent-checks-of-the-volume) writes, the files that
  editors and other programs make for a moment, by their names: `*.tmp`, `*.swp`, `*.swo`, `*.swx`, `*~`, `.#*`, `#*#` and
  `.~lock.*#`, and files that are secrets by their names:
  `.env` (not `.env.example`, `.env.sample` or `.env.template`), `.netrc`, `.pgpass`, `.git-credentials`, private
  ssh keys, and names that end with `.key`, `.p12`, `.pfx`, `.jks` or `.keystore`. At the top of your directory it
  also leaves out what tells the Git host or a clone what to run or to fetch (`RepositoryControl`): `.gitmodules`,
  `.github/`, `.gitlab/`, `.gitlab-ci.yml`, `.gitea/` and `.forgejo/`. A Treebind that is meant to write in such a
  directory names it in `spec.repository.path`. Then `spec.paths.include`
  and `spec.paths.exclude`, and the `.gitignore` files of your directory, which hide the files that are not in
  the repository. See [ADR 0022](adr/0022-the-agent-decides-what-it-syncs-with-gitignore-patterns-of-its-own.md).
  It also leaves out [a SQLite database while it is in use](#sqlite-databases), and the files beside it, and
  [a file that is larger than a limit](#it-leaves-out-a-file-that-is-larger-than-a-limit), 100 MiB unless you say otherwise.
- **It follows what the volume can do** ([what the answers change](storage-support.md#what-the-answers-change)). On a volume that
  folds case the patterns of `spec.paths` match without regard to case. On one that does not keep the executable bit, or where
  the agent could not tell, no executable bit is committed from the volume.

## It commits only what had settled

A file can be written between the scan that finds it settled and the commit. The agent therefore reads each file
before it stages it, and holds what Git staged against what it read, by the id of the content. A file that was
written, removed or replaced in between is not committed now. It is seen again at the next scan, waits for the whole
settle time once more, the other files are committed, and the `Commit` check names it for as long as the file is a
change. A removal waits in the same way when the file comes back, and so does a new file that is gone by then. A file
that the agent may not read, for example one that your application wrote with the mode `0600` as another user, is left
out and named in the check, the condition [`FilesLeftOut`](agent-status.md#filesleftout) says so, and the others are
committed. See
[ADR 0052](adr/0052-the-agent-commits-only-what-had-settled-and-leaves-out-a-sqlite-database-in-use.md).

## It leaves out a file that holds a new secret

Before it commits a file, the agent scans it for what looks like a secret, with the rules of
[gitleaks](https://github.com/gitleaks/gitleaks) for tokens of a known form, such as those of GitHub, AWS, Slack or Stripe,
and for private keys. It scans what it reads for the commit, so what it commits is what it scanned. A file in which it finds a
secret that the version of the file in the repository does not hold is left out, and the other files are committed and pushed:
the secret is never in a commit. When that file is the only change, no commit is made. See
[ADR 0055](adr/0055-the-agent-leaves-out-of-its-commits-a-file-that-holds-a-new-secret-by-the-rules-of-gitleaks.md).

- **What tells you.** The `Commit` check and the log of the sync pod name the file and the rule, the condition
  [`FilesLeftOut`](agent-status.md#filesleftout) is `True` with the reason `SecretFound`, and every commit made while the
  file is left out ends with a line for it. None of them shows what was found:

  ```
  treebind: sync 3 files

  Treebind-Left-Out: "config/app.yaml" (secret: github-pat)
  ```

- **What to do.** Take the secret out of the file, for example into a Kubernetes Secret that the application reads, and the
  next scan commits the file. If it is not a secret, such as a key of a test, name the file in `exclude`. A comment in the
  file, such as `gitleaks:allow`, is not honoured: only the Treebind decides, never the repository.
- **A secret that the repository already holds** does not stop the file: only a new one does. A file whose repository version
  has a token keeps syncing while its other lines change.
- **A file larger than 10 MiB** is committed without a scan, and the commit ends with a line for it:
  `Treebind-Not-Scanned: "exports/dump.json" (larger than 10 MiB)`.
- **What is not caught.** A password or a key that has no known form, such as `db_password = "..."`: the rule of gitleaks
  for those, `generic-api-key`, finds too much that is not a secret and is off. A secret that is encoded, such as a token in
  base64, or cut over lines. A file of an `exclude` pattern or larger than 10 MiB. Commits that were made before the scan was
  turned on and wait for a push.

```yaml
spec:
  commit:
    secretScan:
      mode: leaveOut      # the default; disabled commits every file without a scan
      exclude:
        - "testdata/**"   # patterns as those of spec.paths
```

A file that is left out keeps an edit that is not committed, so a pull that changes it is refused until it is committed or put
back, as for any [local edit](pull.md).

## It leaves out a file that is larger than a limit

A Git host refuses a push that holds a file above its limit, GitHub above 100 MiB. A commit that holds such a file cannot be
pushed, and a later commit that removes the file does not help, because the host reads every commit of the push
([the recovery page](recovering-from-a-conflict-or-a-rejected-push.md)). So the agent does not commit a changed file that is
larger than `spec.commit.largeFiles.maxMiB`, 100 by default, and commits and pushes the others. It looks at the size that the
scan saw and does not read the file. A file of exactly the limit is committed.
See [ADR 0073](adr/0073-the-agent-leaves-out-of-its-commits-a-file-larger-than-a-limit.md).

- **What tells you.** The `Commit` check and the log of the sync pod name the file and its size, the condition
  [`FilesLeftOut`](agent-status.md#filesleftout) is `True` with the reason `FileTooLarge`, and every commit made while the
  file is left out ends with a line for it. None of them is read from the file:

  ```
  treebind: sync 3 files

  Treebind-Left-Out: "exports/dump.json" (larger than 100 MiB)
  ```

- **What to do.** Make the file smaller, or move it out of the synced directory, or name it in `spec.paths.exclude` when
  it is not meant to be in the repository, such as a log or an export. The next scan commits what is left. When your Git
  host takes larger files, give its limit in `maxMiB` (up to 1024), or set `mode: disabled` to commit every file whatever its size.
  To find the limit of a host, read what it says when it refuses a push: the message of `PushRejected` has its words.
- **A file that the repository holds already**, and that grew past the limit, is left out too, and the repository keeps the
  version that it has. A file that is removed is committed as a removal, whatever its size was. So a file above the limit that
  your application **renames or rotates** is removed under its old name in the repository and left out under the new one:
  the repository, and every Treebind that pulls from it, no longer has the file, and your volume still does.
- **From the release that brings it**, every Treebind has the limit, 100 MiB, whether it says so or not. If yours syncs files
  above that to a host that takes them, set `maxMiB` or `mode: disabled` before you update.
- **A commit that was made before** and holds a file that the host refuses is not rewritten: the setting keeps the file out
  of the commits to come. See [the recovery page](recovering-from-a-conflict-or-a-rejected-push.md) for the commits that wait.
- **What it does not do.** It does not limit what a pull brings in, it does not count the size of the repository, and it
  does not use Git LFS.

```yaml
spec:
  commit:
    largeFiles:
      mode: leaveOut   # the default; disabled commits every file, whatever its size
      maxMiB: 100      # the default; from 1 to 1024
```

A file that is left out keeps an edit that is not committed, so a pull that changes it is refused until it is committed or put
back, as for any [local edit](pull.md).

## Write your files in one step

The agent cannot know that your application is done with a file. It only sees that the file has not changed for the
settle time, so an application that pauses longer than that in the middle of a file gets half of it committed.
Write the new content to another file in the same directory, and rename it over the old one. A rename is one step:
the agent, and every other reader, sees the old content or the new and never a part. A name that ends in `.tmp` is
never synced, so the file in the making is not committed either.

```sh
generate-report > report.json.tmp && mv report.json.tmp report.json
```

In a program that is `os.replace` in Python, `os.Rename` in Go, and `Files.move` with `ATOMIC_MOVE` in Java. The new
file has the owner and the permissions of the temporary one. To keep the content through a crash of the node as
well, flush the file to disk before the rename. Where an application cannot be changed, set `spec.sync.settleTime`
longer than its longest pause. Files that belong together can still be committed one after the other.

## SQLite databases

What your application has written to a SQLite database can be in a file beside it, and the database file alone can be
old or broken. So the agent does not commit a database while it is in use. It tells a SQLite database by the first
bytes of the file, not by its name, so a file that is only called `*.db` is synced like any other.

| The file | What the agent does |
| :-- | :-- |
| `app.db-journal`, `app.db-wal`, `app.db-shm` beside the database `app.db` | Never commits them. They are counted as `left out: DatabaseSidecar` |
| `app.db`, while `app.db-wal` is not empty | Does not commit it, and counts it as `left out: LiveDatabase` |
| `app.db`, while `app.db-journal` holds the header of a transaction | The same. The empty journal of `journal_mode=TRUNCATE` and the zeroed one of `PERSIST` do not count |
| `app.db` otherwise | Commits it like any other file |
| The removal of any of these | Commits it |

The `Changes` check and the log of the sync pod name the databases that are in use:

```
1 file changed on the volume: 1 settled, 0 waiting for their quiet period; left out: DatabaseSidecar 2, LiveDatabase 1; the changes of a database that is in use are not committed: data/app.db (data/app.db-wal is not empty)
```

**In WAL mode, an application that keeps the database open usually keeps `-wal` for as long as it runs, so the
database is not committed while it runs.** `Synced` stays `True`. Once the database has been in use for five minutes,
the condition [`FilesLeftOut`](agent-status.md#filesleftout) says that something is left out, and the log of the sync
pod names it. To get the data into the repository, do one of these:

- Write a copy from the application, or with the `sqlite3` tool, and rename it into place:
  `sqlite3 app.db "VACUUM INTO 'app-copy.tmp'" && mv app-copy.tmp app-copy.db`. The copy has nothing beside it, so
  it is committed.
- Run `PRAGMA wal_checkpoint(TRUNCATE)` when you have written what you want committed, and leave the database alone
  for the settle time.
- Close the database. SQLite then removes `-wal`.

What the agent does not tell, and commits as it would any file, so leave it out with `spec.paths.exclude` or write
copies:

- other databases, such as the data directory of PostgreSQL or MySQL, LevelDB, RocksDB or LMDB;
- an encrypted SQLite database, whose first bytes are not those of SQLite;
- a SQLite database with `journal_mode=OFF` or `MEMORY`, which has no journal to show a transaction.

**Do not let the repository change a database that your application has open.** A [pull](pull.md) does not look at
whether a database is in use: it can write a new database file while the application's `-wal` still holds changes of
the old one, which can corrupt it.

## It commits, as one author, with the message you choose

When a file has settled, the agent commits it. Every commit is by one author, who is also the committer, so that a
commit of the agent is easy to tell from one by a person. A scan that finds several settled files makes one commit
of them, and a file that settles at another scan is in another commit.

### How much one commit takes

One commit takes at most 10000 files and 1 GiB, or one file that is larger. A first sync or a restored directory is
therefore several commits, made one after the other: the `Commit` check says how many files are for the next ones. The
files come first and the removals last, so the limit never takes the old name of a renamed file out before its new name
is in. A new name that is left out for another reason, as the `Commit` check says, does not keep the removal of the old
one back. Each commit counts for `spec.commit.maxPerHour`.

```yaml
spec:
  commit:
    authorName: treebind-bot
    authorEmail: bot@example.org
    messageTemplate: "treebind: sync {{.Count}} file(s)"
```

- **The author** is `treebind-bot <treebind-bot@treebind.invalid>` when the spec says none. A name and an email
  are set together, or not at all. Git drops a newline, `<` and `>` from a name, and a space, a control character
  and any of `. , : ; " ' \` from its ends, so a name that has one of them is refused when you write the
  Treebind: the commits would say another name than yours.
- **The message** is the template, which is a Go `text/template`, and `treebind: sync {{.Files}}` when the spec says none.
  `{{.Count}}` is the number of files in the commit. `{{.Files}}`, which comes with the release after `v0.1.0-beta.2`, is
  the path of the file when the commit holds one, and else how many there are, as in `3 files`. Whoever uses the
  application chooses the names, and a Git host acts on words such as `[skip ci]` and `fixes #12` in a message. So a path
  is named only when it has at most 100 characters, all of them letters, numbers, spaces or `. _ - / + = , ( ) ~ '`, and
  does not close an issue as `Closes PROJECT-1` does. Any other is `1 file`. Only the built-in functions of the package
  are there, so a template cannot run a program or read a file. The blank lines inside the message are kept, and the
  first line is the subject. A template can be at most 4096 characters, and what it renders at most 64 KiB.
- **The most commits in an hour** is `spec.commit.maxPerHour`, from 1 to 10000, and 60 when the spec says none. It counts the
  commits of the commit step, of the resolutions of [conflicts](conflicts.md) and of the pulls that bring the two sides together
  with no conflict, and is what ends a loop that the agent cannot tell from your application's own writes
  ([echo loops](echo-loops.md)).
- **Lines at the end.** A commit made while a file is left out for a secret, or that holds a file that was not scanned,
  ends with a line for each after the message of the template, such as `Treebind-Left-Out: "config/app.yaml" (secret:
  github-pat)`: see [the secret scan](#it-leaves-out-a-file-that-holds-a-new-secret). There are at most 20 such lines, the
  others are counted in a line, and the message stays within its 64 KiB.
- **A `$` in a name or a template** is what you wrote. The operator takes care of the way the kubelet rewrites
  `$(NAME)` and `$$` in an environment variable.
- **A name or a template that is wrong** and that the API server could not tell, such as a template that names a
  field that is not there, is a failed check `Commit` with the reason `CommitFailed` and what is wrong, and the
  agent goes on pulling and scanning. Put it right in the spec and the pod is replaced.

## It signs what it commits

With `spec.commit.signing`, the agent signs every commit that it pushes with an SSH key that is its own, so that a Git host
can show its commits as verified, and a branch that takes only signed commits takes them.

```yaml
spec:
  commit:
    authorName: treebind-bot
    authorEmail: bot@example.org      # a verified email of the account that has the signing key
    signing:
      sshKeySecretRef:
        name: dashboards-signing-key
        key: id_ed25519
```

Make a key with no passphrase, and put it in a Secret in the namespace of the Treebind:

```sh
ssh-keygen -t ed25519 -N "" -C treebind-signing -f ./signing
kubectl -n apps create secret generic dashboards-signing-key --from-file=id_ed25519=./signing
cat ./signing.pub    # register this at the Git host
rm ./signing         # the Secret holds the key now
```

The value of the Secret is the file as `ssh-keygen` wrote it, with its final newline: `--from-file` keeps it, and
`--from-literal=id_ed25519="$(cat signing)"` drops it, which makes a key that cannot be used. Do not use the deploy key of
`spec.repository.auth.sshKeySecretRef`: a host verifies no signature with a deploy key.

### At the Git host

Register the public key as a **signing** key of the account that has `spec.commit.authorEmail` as a verified email. The agent
commits with that address, and a host looks up by it whose signature it is. The default,
`treebind-bot@treebind.invalid`, belongs to no account, so those commits are signed and shown as *Unverified*. An account of
its own for the agent keeps its key and its email apart from a person's.

- **GitHub:** Settings, SSH and GPG keys, *New SSH key*, with the key type *Signing Key*. A repository that requires signed
  commits then takes the pushes of the agent.
- **GitLab:** the user settings, SSH keys, with the usage type *Signing*, or *Authentication & Signing*. A key that you revoke
  there makes the commits that it signed *Unverified*; one that you remove does not.

To check a commit yourself, Git wants a file with one line for each signer:

```sh
echo "bot@example.org $(cut -d' ' -f1,2 signing.pub)" > allowed_signers
git -c gpg.ssh.allowedSignersFile="$PWD/allowed_signers" verify-commit <commit>
```

### What is signed, and when it cannot be

- The agent signs the commits of the files that settled, the commits that [resolving a conflict](conflicts.md) makes, and, with
  [`spec.repository.path`](repository-path.md), the commits that carry the directory to the repository. The commits that such
  a Treebind keeps of the directory in its checkout are never pushed, and the snapshots among them are not signed.
- **Nothing is committed unsigned in place of a signed commit.** A key that is not there, is not an SSH private key, or has a
  passphrase is `SigningFailed`: `Synced` is `False`, `Ready` is `False` with `NotSynced`, and nothing new is committed.
  The files stay on the volume. Put the key right in the Secret, and the next try reads it, with no restart. The log of the
  sync pod says why it cannot be used.
- **Rotating the key:** register the new public key at the host, then replace the value in the Secret. The commits that are
  made after the kubelet has updated the file in the pod are signed with the new key, with no restart
  ([rotating a key](credentials.md#rotating-a-token-or-a-key)). The log of the sync pod says the fingerprint of the key when it
  starts.
- **A commit that was made before stays as it is.** The agent rewrites nothing, so a commit that waited to be pushed when you
  set the key is pushed unsigned, and a branch that takes only signed commits refuses the push: `PushRejected`
  ([what to do](recovering-from-a-conflict-or-a-rejected-push.md#a-push-that-the-host-refused)). With `spec.repository.path`
  the commits that wait are made again for the repository, and those are signed.
- **`ssh-keygen` needs the user of the sync pod to have an entry in `/etc/passwd`**, and the image has one for 65532 only. On a
  platform that gives the pod a user ID of its own, such as OpenShift's `restricted-v2`, every signature fails until the operator
  gives the sync pods a passwd file ([any user ID](pod-security.md#any-user-id)). The message of `SigningFailed` says so then,
  and not that the key is wrong.
- **The sync pod gets an `emptyDir` for the file that is signed**, so `kubectl drain` of its node needs `--delete-emptydir-data`.
  The pod says that the cluster autoscaler may lose it, with the annotation
  `cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes`, so that its node can still be taken down.
- A Treebind that only pulls commits nothing, and `signing` does nothing for it, as the rest of `spec.commit`.
- **The key stays in the sync pod.** It is mounted there only, read-only, and the file that is signed is written to a volume of
  the pod alone, of 16 MiB, at `/tmp`: your application can reach neither. A signature says that the agent made the commit,
  and not who wrote the files in it, which is your application.

## What the checks say

| Outcome | Reason | What it means and what to do |
| :-- | :-- | :-- |
| `Passed` | | The scan worked. The message says `no local changes`, or how many files changed and how many of them have settled, for example `2 files changed on the volume: 1 settled, 1 waiting for their quiet period`. It names what was left out by rule, for example `left out: Secret 1`, and the [databases that are in use](#sqlite-databases). It says that the agent does not commit them yet, until it does |
| `Failed` | `ScanFailed` | Git could not list the changes, and the message says why: a merge that was not finished (finish or abort it in the Git directory), so many changes that their names do not fit in the agent's limit ([many files at once](checkout.md#many-files-at-once)), or a file that cannot be looked at. The next scan is at the interval |
| `Failed` | `GitDirUnsafe` | The Git directory holds something that the agent did not put there. See [the Git directory](git-directory.md) |
| `Skipped` | `NotChecked` | The checkout is not made yet, a volume check failed, or the first scan is running |

### The check `Commit`

It is after `Changes`, and it says what came of the last commit, until the next one.

| Outcome | Reason | What it means and what to do |
| :-- | :-- | :-- |
| `Passed` | | The files that had settled are committed. The message says how many and the short id of the commit, for example `committed 2 files as 1a2b3c4d5e6f`. It also says when files that had settled were gone before the commit or [changed before it](#it-commits-only-what-had-settled), and which lock files of a stopped Git were removed first |
| `Passed` | | `the files that had settled came to nothing to commit`: they were changed back, or are gone. Nothing was committed, and nothing is wrong |
| `Passed` | | `nothing was committed; 1 file that had settled changed before it could be committed and waits to settle again: app.log`. Nothing is wrong. If it says so again and again for a file, your application writes it again and again: [rename it into place](#write-your-files-in-one-step), set a longer `settleTime`, or exclude it |
| `Passed` | | `1 file that had settled was left out because of a SQLite database that is in use: app.db`. The file did not change: a database came into use after the scan. See [SQLite databases](#sqlite-databases) |
| `Passed` | | `1 file that had settled holds what looks like a secret and is not committed: config/app.yaml (github-pat)`. Take the secret out of the file, or name the file in `spec.commit.secretScan.exclude` when it is not one. See [the secret scan](#it-leaves-out-a-file-that-holds-a-new-secret) |
| `Passed` | | `1 file that had settled is larger than 100 MiB and is not committed: exports/dump.json (150.0 MiB)`. Make the file smaller, move it out of the directory, or name it in `spec.paths.exclude`; or raise `spec.commit.largeFiles.maxMiB` when your host takes it. See [the limit on a file](#it-leaves-out-a-file-that-is-larger-than-a-limit) |
| `Passed` | | `committed 1 file as 1a2b3c4d5e6f; 1 file is committed without a scan for secrets, because it is larger than 10 MiB: exports/dump.json`. Nothing is wrong, and the commit says so too |
| `Passed` | | `1 file that had settled cannot be read by the agent and is not committed: secret.dat`. Give the user of the sync pod read access to it, or leave it out with `spec.paths.exclude` ([pod security](pod-security.md)) |
| `Passed` | | `not committed while the repository holds a file under the same name that the Treebind does not sync: dir (dir/private.txt)`. A file has taken the name of a directory in which the repository still holds a file that you left out, and its commit would remove that file, which the push refuses. Give your file another name, or sync the other file, for example by taking its pattern out of `spec.paths.exclude`. Removing it from the repository alone does not help: the pull is then refused, because the volume has removed it too |
| `Passed` | | `1 file that had settled was not committed with the others and is tried again at the next scan: lib/.gitmodules`. Nothing is wrong when a later scan does not say it any more. When each does, Git takes no file of that name, as no link that is called `.gitmodules`: give it another name, or name it in `spec.paths.exclude` |
| `Passed` | | `committed 10000 files as 1a2b3c4d5e6f; 52000 more files that had settled are for the next commits`. Nothing is wrong. See [how much one commit takes](#how-much-one-commit-takes) |
| `Failed` | `CommitFailed` | The commit could not be made, and the message says why: what Git said, that the writer lock could not be checked, that the volume refused a write, or that the author or the template of the spec cannot be used. The files are still there, and the agent tries again at the next scan. A failure of the first kinds goes away from the report when the scans find no change at all; a wrong author or template stays until you put it right in the spec, and the files that settle are not committed until then |
| `Failed` | `InsufficientSpace` | The claim has too little [room](git-directory.md#room-on-the-claim): nothing was committed, or a full volume or a quota refused a write. The files are still there, and the agent commits them at the first scan that finds room. Room is asked for all the settled files at once, so one file that does not fit holds back the others. Changes that a full volume refused while Git wrote them are tried again once the claim has 4 MiB more free, or after a wait of up to ten minutes |
| `Failed` | `SigningFailed` | The commit was to be signed and the key of `spec.commit.signing` cannot be used ([signed commits](#it-signs-what-it-commits)). Nothing was committed, the files are still there, and the agent tries again at the next scan |
| `Failed` | `TooManyDeletions` | The directory has lost nearly every file, so that less than a tenth is left, or more than half of its files and more than `spec.sync.maxDeletions` of them, 100 by default. Nothing was committed, and the branch stays as it is. Put the files back, or say that it is meant: see [when your directory is emptied](deletion-guard.md#when-your-directory-is-emptied) |
| `Failed` | `TooManyCommits` | The agent made as many commits in the last hour as `spec.commit.maxPerHour` allows, 60 by default, so it makes none until one of them is an hour old. The changes stay on the volume, and the next scan tries again. See [echo loops](echo-loops.md) |
| `Failed` | `GitDirUnsafe` | The Git directory holds something that the agent did not put there. See [the Git directory](git-directory.md) |
| `Skipped` | `NotChecked` | No file has settled yet, or the checkout is not made, or the scan cannot be set up |
| `Skipped` | `NotChecked` | `not tried, because an update of the checkout was cut off and a pull has not put it right yet`: a Git that was killed in the middle of an update left files that look like changes, some of them half written, and they are the agent's and not yours. Nothing is committed until the pull has put them back, and the files that are still changes after it, yours, are committed then. The `Pull` check says how that goes. See [the Git directory](git-directory.md#when-an-update-was-cut-off-in-the-middle-of-its-files) |

## It pushes, as a fast-forward, and never forces

The agent pushes right after a commit, in the same turn, and never beside a pull. It pushes only the branch that it
follows, to the branch of the same name, and only as a fast-forward: when the repository has commits that the checkout
lacks, or when the host refuses the push, the agent reports it and does not work around it. It does not force, delete,
push tags or write the Git config, and the Runner refuses a push that tries ([ADR 0033](adr/0033-the-agent-pushes-the-commits-as-a-fast-forward-and-is-ready-after-its-first-push.md)).
A Treebind with `spec.sync.pullRequest` pushes to a branch of its own instead, and may replace that one branch with a lease when
the commits are made again, which is the one time that the agent forces ([pull requests](pull-requests.md)).
It tries when commits may wait: at the start, for commits that an earlier run left, after a commit, and again after a try
that did not work.

Before it sends anything it checks every commit that the push would send, from where the repository says its branch is, and
sends nothing when one adds, changes or removes a path that it would never commit: one that `spec.paths` leaves out, one
outside `spec.repository.path`, or one of the names above that it leaves out whatever the spec says. What it pushes is then
only ever the files that it syncs, whatever its Git directory on the claim holds
([ADR 0053](adr/0053-the-agent-pushes-only-commits-that-change-what-the-treebind-syncs.md)). This asks the host where the
branch is once before each push.

The first push that works makes the Treebind ready, like the first pull that passes does, whichever comes first, so a
Treebind on an empty repository is ready once its first commit is pushed.

### The check `Push`

It is after `Commit`, and it says what came of the last push, until the next one.

| Outcome | Reason | What it means and what to do |
| :-- | :-- | :-- |
| `Passed` | | The commits are in the repository. The message says how many and the two ids, for example `pushed 2 commits to the branch main: 1a2b3c4d5e6f..9f8e7d6c5b4a`, or that the branch is new |
| `Passed` | | `nothing to push`: the repository has every commit of the checkout. Nothing is wrong |
| `Failed` | `NonFastForward` | The repository has commits on the branch that the checkout lacks, so the push is not a fast-forward and is not forced. A pull brings them, and when the checkout has commits of its own it brings the two together by `spec.sync.conflictPolicy`, which is a conflict only when a file was changed on both sides in different ways or one could not be carried ([conflicts](conflicts.md)); after that the push is a fast-forward and the agent tries it at the next scan. It stays `NonFastForward` only while the pull cannot bring them together, and the `Pull` check says why |
| `Failed` | `PushRejected` | The repository refused the push: a protected branch, a hook, a rule, a file that is too large, a secret that the host found. The message has what Git said and then the words of the host. Put right what it says, for example allow the deploy key to push to the branch; the agent tries again after the interval and does not force or push to another branch. For a file or a secret that the host will not take, see [recovering from a conflict or a rejected push](recovering-from-a-conflict-or-a-rejected-push.md#a-push-that-the-host-refused) |
| `Failed` | `PushOutOfScope` | The agent did not push, because a commit that the push would send changes a path that the Treebind does not sync. The message names the first such commit and its paths, with the rule that leaves each out. Such a commit was not made by the agent from your files: it was made before `spec.paths` or `spec.repository.path` changed, or the state directory on the claim was changed while it was open to a group. Look at the commits that wait and take them off the branch, as [recovering from a conflict or a rejected push](recovering-from-a-conflict-or-a-rejected-push.md#a-push-that-the-agent-refused-a-commit-outside-what-the-treebind-syncs) says; the agent tries again after the interval. `Ready` is `False` until then |
| `Failed` | `PushFailed` | The push could not be made: the repository did not answer, the volume refused, or the writer lock could not be checked. The message says why. The agent tries again after a wait that grows to ten minutes |
| `Failed` | `SigningFailed` | Only with `spec.repository.path`: the commits that carry the directory to the repository could not be signed, so nothing was sent ([signed commits](#it-signs-what-it-commits)). The agent tries again after a wait that grows to ten minutes |
| `Failed` | `VerificationFailed` | Only with `spec.repository.path`, [`spec.repository.verification`](pull.md#it-verifies-what-it-pulls) and [signing](#it-signs-what-it-commits): the tip of the repository that the checkout holds is not signed by a listed key or by the agent itself, so a commit of the agent would stand on it and vouch for it, and nothing was sent. A listed key signs a newer tip, or the key is listed, and the next try goes on |
| `Failed` | `InsufficientSpace` | A full volume or a quota refused a write of the push, or of the writer lock before it. A push is not held back for [room](git-directory.md#room-on-the-claim) beforehand. The agent tries again after a wait that grows to ten minutes |
| `Failed` | `AuthenticationFailed` | The host refused the token or the key, or a push with one that has no access to write: a `403` over https, or a GitHub deploy key marked read only ([credentials](credentials.md#when-the-host-does-not-let-the-agent-in)). The agent tries again after a wait that grows to ten minutes, and reads the Secret again at every try |
| `Failed` | `HostKeyMismatch`, `HostKeyUnknown` | The known hosts do not have the key that the Git host offered, so nothing was sent. [Host keys](host-keys.md) says how to verify the key and put it in the ConfigMap. The agent tries again after a wait that grows to ten minutes |
| `Failed` | `CertificateNotTrusted` | The certificate of the `https://` host does not verify or does not name it, or the CA bundle holds no certificate, so nothing was sent ([reaching a Git host](restricted-networks.md#a-certificate-of-your-own-authority)). The agent tries again after a wait that grows to ten minutes |
| `Failed` | `GitDirUnsafe` | The Git directory holds something that the agent did not put there. See [the Git directory](git-directory.md) |
| `Skipped` | `NotChecked` | The checkout is not made yet, or the first scan is running |

A `NonFastForward` is put right by the pull that follows ([conflicts](conflicts.md)), and the push is tried again at the scan after a resolution that made a commit, without waiting for the interval.

The message of a scan that worked also says when the events cannot do all of their work:

- `no events of the file system`: the agent could not set up its watcher, for example because the node has used
  all of its inotify instances (`fs.inotify.max_user_instances`), and the scan, every 30 seconds or less often where
  scans are slow, finds the changes. `the volume delivers no file events` says the same of a volume that gave no event
  in the measurement of the agent.
- `N directories cannot be watched`: usually the node's limit on watches (`fs.inotify.max_user_watches`) is reached,
  which a large tree can do. The scan finds the changes in those directories, up to the wait of the scans late. The limit is a
  setting of the node and not of the pod: raise it where the node is configured.
- `events were lost, and a scan followed`: the kernel's queue of events overflowed. Nothing is lost: a scan
  followed.

## What it does not do yet

It pushes to no other branch than the one that it follows and the one of its own that [pull requests](pull-requests.md) use, and
it opens a pull request only when the Treebind asks for one. It does not sync what is in the directory of a submodule: the submodule
stays in the branch as it is, and a file that the application writes there is not committed, and no check names it. A scan interval that follows what the volume can do, and a way to set
it, come with the volume probe.
