# What the agent does after the checkout: pulling

Once the checkout is made (see [the checkout](checkout.md)), the agent pulls: every `spec.sync.interval`, 30
seconds when it is not set, it asks the repository for the tip of the branch, and if there is a newer
commit it brings it into your directory. The decisions behind it are in
[ADR 0020](adr/0020-the-agent-pulls-by-fast-forward-and-never-writes-over-a-local-edit.md) and
[ADR 0024](adr/0024-the-agent-pulls-on-a-schedule-that-spreads-the-load-and-waits-longer-while-the-repository-fails.md),
and what it does before it removes files is in [ADR 0026](adr/0026-the-agent-refuses-an-update-that-removes-many-files-and-keeps-the-commit-it-came-from.md).

The result is the check `Pull` in the agent's report, and a line in its log when what it says changes:

```
kubectl logs <name>-sync-0
kubectl describe treebind <name>
```

## What it does

- **It never writes over your application's edits.** An update that would change a file that has a local edit
  or that the application removed, or that would put a file where the application made one of its own, is not applied at
  all. A file that the application replaced by a link, in the place of its directory, is a removal of the files below it. A file that a
  `.gitignore` hides is the application's too. Every other local edit stays as it is.
- **It applies a fast-forward, and resolves a conflict by the policy.** When the repository and your directory each have
  commits that the other lacks, a `bidirectional` Treebind brings them together with `spec.sync.conflictPolicy` (see
  [conflicts](conflicts.md)): `followRemote`, the default, makes the repository win, and `followLocal` makes your directory
  win. That is a conflict only when a file was changed on both sides in different ways or one could not be carried; otherwise
  the `Pull` check says that the two were brought together with no conflict. A `pull` Treebind has no commits of its own, and
  says `Diverged` and writes nothing.
- **It applies the deletions of the branch, up to a cap.** A file that the branch removed is removed from your
  directory. An update that would remove more than 100 files from it, or every file of the branch, is not
  applied, and the check says `TooManyDeletions`. See [the deletion guard](deletion-guard.md).
- **It keeps where your directory was before an update.** The commit it was at is kept under
  `refs/treebind/recovery/<n>`, so that removed files can be got back. The same page says how.
- **It undoes an update that was cut off.** A Git that is killed in the middle of the files of an update leaves some of
  them written. The pull that follows puts back the ones that are the agent's own, says so in the check, and applies the
  update again. A file that is yours is left, and the pull is `Blocked` by it. Until then nothing is committed, and the
  first pull after a start that finds such an update comes at once. It makes the index again when it cannot be read.
  See [the Git directory](git-directory.md).
- **It does not cut off an update that is writing files.** When the agent is told to stop, the update that is
  being applied has up to 10 seconds to finish. Git that is stopped is told to end first, so that it removes its
  own lock files, and the agent removes the ones that a Git that was killed left before each pull and says so in
  the check. See [the Git directory](git-directory.md).
- **It asks cheaply.** Most pulls are one question to the repository, "what is the tip?", and fetch nothing.
- **It can pull at once when the Git host says so.** With `spec.repository.webhook` and the receiver of the operator, a signed push
  makes the next pull come within seconds and not at the end of the interval, and the poll goes on as the fallback
  ([the webhook](webhook.md)).
- **It spreads its questions.** Each wait is the interval give or take a fifth, and the first pull of a Treebind
  comes after a point in the interval that comes from its name, so that many Treebinds on one Git host do not
  ask it together. After a failure of the repository the wait grows, up to ten minutes, and goes back to the
  interval at the first pull that works. When the Treebinds of a host together ask it more often than its budget,
  they wait longer than their interval ([a budget for each Git host](#a-budget-for-each-git-host)).
- **It applies only what a listed key signed, when you ask for that.** With
  [`spec.repository.verification`](#it-verifies-what-it-pulls), an update whose tip is not signed by a key that you list is not
  applied, and the check says `VerificationFailed`.
- **Both directions pull.** `bidirectional` also looks for what the application changed, commits it and pushes the
  commits, which is [its own page](local-changes.md); a `pull` Treebind does none of that.

## It verifies what it pulls

With `spec.repository.verification`, the agent applies an update only when a key that you list signed its commit. Without it,
the commits that are pulled are not checked. The first checkout is an update too, and is checked before it writes a file. You
list [SSH keys](#ssh-keys), [OpenPGP keys](#openpgp-keys) or both, and a commit is checked against the file of its own format:

```yaml
spec:
  repository:
    url: ssh://git@github.com/acme/dashboards.git
    verification:
      allowedSignersConfigMapRef:   # public SSH keys
        name: allowed-signers
        key: allowed_signers
      openPGPKeysConfigMapRef:      # public OpenPGP keys
        name: openpgp-keys
        key: keys.asc
```

At least one of the two is set. A commit that is signed in a format whose file you do not name is not applied. Both ConfigMaps
hold public keys and nothing secret.

### SSH keys

The file of `allowedSignersConfigMapRef` is in the format of the `gpg.ssh.allowedSignersFile` of Git (`ALLOWED SIGNERS` in
`ssh-keygen(1)`): a line for each key, with a name, optional options and the key. The name is required, so a line that is only
the content of a `.pub` file does not list the key:

```
alice@example.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA...
bob@example.org valid-before="20270101" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA...
```

**Take the key of a person who leaves off the file.** Only an update is checked, so taking a key off costs nothing to a Treebind
that is up to date. `valid-before` is for the rotation of a key that you still trust: Git judges it at the time that the commit
says it was made, which whoever holds the key chooses, so a commit that is dated before the day does not stop verifying. There is
no file of revoked keys.

```sh
kubectl create configmap allowed-signers --from-file=allowed_signers
```

**Sign what is pushed with an SSH key**, as Git does it for a person (`git config gpg.format ssh`, `git config user.signingkey
~/.ssh/id_ed25519.pub`, `git commit -S`), and list the public key.

### OpenPGP keys

The file of `openPGPKeysConfigMapRef` holds public keys as `gpg --armor --export` writes them. For more than one key, name them
all in one export, or put one block after the other:

```sh
gpg --armor --export <fingerprint> <fingerprint> > keys.asc
kubectl create configmap openpgp-keys --from-file=keys.asc
```

**Each key is in the file once, as `gpg --armor --export` writes it now.** The agent hands the file to `gpg` as it is, and `gpg`
reads the first copy of a key and nothing of a later one, so a key that is there twice, once as it was and once with its
revocation, would stay trusted. Such a file is refused, and so is one with a block that is no key, such as the certificate that
revokes a key. To revoke a key, or to change its expiry, import the certificate or the change into the key on your machine
(`gpg --import`), export the key again and put the new file in the ConfigMap in place of the old one.

- **A key is trusted because it is in the file.** Nothing is fetched from a key server, and there is no web of trust: take the
  key of a person who leaves off the file. A key that signs with a subkey is listed with its subkeys, as an export has them.
- **A key that has expired or is revoked refuses every commit that it signed**, also one that was signed before. To keep using
  a key, extend its expiry and export it again. A signature that has expired is refused too.
- **A signature made with SHA-1 is refused**, as one of a key that has expired is: the hash is broken, and the signature of a
  commit covers what the whole branch holds. `gpg` signs with SHA-256 or better for RSA and ECC keys and for DSA keys of more
  than 1024 bits, and a DSA key of 1024 bits, the old default, signs with SHA-1 unless it is told another hash
  (`personal-digest-preferences SHA512` in `gpg.conf`). The hash of the signatures on the key does not matter: a key that an
  old `gpg` made, or a revocation that it made, is read as it always was.
- **A signature of a text is refused.** `gpg` makes one when `textmode` is in its `gpg.conf`, and the message says so with the
  others that do not match. Take `textmode` out and sign again.
- **A key that is in the file and that `gpg` cannot use is said so**: one with no user ID, or none of whose keys may sign. It
  is not reported as a key that is not listed, because it is.
- **A file that holds anything but public keys is not used**: a private key, a certificate of revocation, a key twice, a key of
  a version other than 4, or a packet that is not part of a public key. Every commit that is signed with OpenPGP is refused,
  with `VerificationFailed` and a message that says which, until the file is put right. Keys of version 6, which the tools of
  RFC 9580 make, are not read by the `gpg` of the agent image, so one of them is refused and does not hide the others.
- The name and email address in a key are not compared with the author or the committer of the commit.

### A commit that GitHub made

GitHub signs the commits that it makes on the web, such as a merge or a squash with its button, with an OpenPGP key of its own
([about commit signature verification](https://docs.github.com/en/authentication/managing-commit-signature-verification/about-commit-signature-verification)).
To apply them, list its public keys:

```sh
curl -sSfo keys.asc https://github.com/web-flow.gpg
gpg --show-keys keys.asc
kubectl create configmap openpgp-keys --from-file=keys.asc
```

The file has two keys. One expired on 2024-01-16, so the commits that it signed are refused. The other has the fingerprint
`968479A1AFF927E37D1A566BB5690EEEBB952194` and signs today: `gpg --show-keys` prints what you downloaded, so compare it
before you list it. GitHub can change its key again, as it did in 2024, and then the ConfigMap needs the new file.

**Listing this key trusts GitHub, and everyone whom GitHub lets make a commit on the branch.** The signature says that GitHub
made the commit, not who pressed the button. Add it only when the rules of the branch say who may merge into it.

### What is checked

- **Only the tip is checked.** The commit that the update would make the tip of your directory has to be signed by a listed key.
  A signature covers the commit, which holds the ids of its files and of its parents, so what the listed key vouches for is the
  whole state of the branch at the tip, and that is what the agent writes. It does not say that the commits below the tip were
  signed, or by whom. A merge that a person made and signed vouches for the branch as it is merged.
- **An update that fails the check is not applied, and nothing is written for it.** `Synced` is `False` with
  `VerificationFailed`, `Ready` is `False` with `NotSynced`, and the log of the sync pod says why: the tip has no signature;
  it is signed with a key that the file of its format does not list, or an SSH key that the file lists for a time that the
  commit is not in (the message gives the fingerprint of the key, as `ssh-keygen -lf` or
  `gpg --list-keys --with-subkey-fingerprint` prints it, or, for an OpenPGP signature that names its key by the ID alone,
  as GitHub's does, the last 16 characters of it); it is signed in a format for which you name no file; the OpenPGP key
  has expired or is revoked, or cannot be used by `gpg`, or the signature has expired or was made with SHA-1; the signature
  does not match the commit; or it is neither an SSH nor an OpenPGP signature, as one of X.509. It is not a conflict, and no `conflictPolicy` resolves it. The agent asks
  again at every interval, without a longer wait, and each try reads the files again, so the update is applied at the
  first pull after a listed key signed a new tip or the key was listed.
- **A key that you add is used at the next pull.** Edit the ConfigMap and wait for the kubelet to update the file in the pod,
  which takes a few minutes ([rotating a key](credentials.md#rotating-a-token-or-a-key)); there is no restart.
- **A file that is missing, empty or cannot be read refuses every update that is signed in its format**, with
  `VerificationFailed`: the agent never applies an update that it cannot check.
- **A Treebind that is at the tip is not affected.** Only an update that would be applied is checked. Taking a key off a file
  does not undo what is in your directory and does not make `Synced` `False`, and the next update is checked against the files
  as they are then. An update that has nothing new for your directory, as with `spec.repository.path` a commit that changes
  nothing of the directory, is not checked either, because nothing is applied.
- **With [`spec.repository.path`](repository-path.md)** the signature that counts is that of the tip of the branch of the
  repository, and not that of the commit that the agent makes of the directory in its checkout. A commit outside the directory
  is no update, so it is not checked and nothing is applied. A Treebind of a directory that verifies **and signs** does not push
  on top of such a commit unless a listed key signed it, or the agent itself did with its own key, which the files need not
  list: the push says `VerificationFailed`, nothing is sent, and the next pull or push goes on once a listed key signs a newer
  tip. Its signature would otherwise vouch for the commit, and a Treebind that lists the key of this one would apply it.
- **A Treebind that only pulls verifies too**, and so does a `bidirectional` one: the files are mounted in both.
- **The commits of an agent are SSH-signed.** The agent signs its own commits with
  [`spec.commit.signing`](local-changes.md#it-signs-what-it-commits), and a Treebind never pulls back a commit that it pushed.
  List that key in the allowed signers of another Treebind that follows what this one pushes, and of this one too when it may
  start on an empty volume: the tip that its first checkout finds may be its own last commit. List the key of an agent only when
  that agent verifies too: a signature vouches for everything below the commit, and an agent that does not verify signs on top
  of whatever the branch holds.

**What it does not check:**

- What is in your directory when you set the field. It is not looked at: only an update is checked from then on.
- Who the commit says it is by. A name in a file of keys is not compared with the author or the committer.
- Tags, and every commit below the tip.

**The sync pod needs two things for it.** `ssh-keygen` refuses a user with no entry in `/etc/passwd`, and the image has one for
65532 only, so a platform that gives the pod a user ID needs [the passwd file](pod-security.md#any-user-id)
(`VerificationFailed` says so in its message and not that the key is not listed). And the pod gets an `emptyDir` of 16 MiB at
`/tmp` for the files that are written for a check, so `kubectl drain` of its node needs `--delete-emptydir-data`
([node loss and drain](node-loss-and-drain.md)). The decisions are in
[ADR 0076](adr/0076-the-agent-applies-a-pulled-update-only-when-its-commit-is-signed-by-a-key-that-the-treebind-lists.md) and
[ADR 0077](adr/0077-the-agent-verifies-an-openpgp-signature-with-a-key-ring-of-the-keys-that-the-treebind-lists.md).

## What the check says

| Result | What it means | What to do |
| :-- | :-- | :-- |
| `Passed`, at the tip | Your directory has what the branch has | Nothing |
| `Passed`, advanced | The agent brought in new commits. The message names the recovery ref that keeps the commit your directory was at | Nothing |
| `Passed`, ahead | Your directory has commits that the repository does not have yet | Nothing: a `bidirectional` Treebind pushes them ([local changes](local-changes.md)) |
| `Passed`, resolved | Your directory and the repository had each gained commits, and a file was changed on both sides in different ways or could not be carried, so the policy decided. The message says which, and the check `Conflict` says how | Nothing, or read [conflicts](conflicts.md) to get back a file that lost |
| `Passed`, brought together | Your directory and the repository had each gained commits, with no file changed on both sides in different ways and none that could not be carried: the agent brought them together with the policy, and that is no conflict ([ADR 0089](adr/0089-a-pull-that-overrides-no-file-is-not-a-conflict.md)). The message says how many commits each side had, the commit that was made, or that none was, and the ref under `refs/treebind/reconciled/` that keeps your commits when there is one: always with `followRemote`, and with `followLocal` only when both sides hold the same files, since its merge keeps them in the history of the branch. The check `Conflict` is left as it was | Nothing |
| `Skipped` `NotChecked` | The volume, the lock or the checkout has not passed, or the first pull is not due yet | Read the check that failed |

## When it does not work

The agent stays up, says why in the `Pull` check, and tries again. It carries on once the cause is put right,
with no restart. [Recovering from a conflict or a rejected push](recovering-from-a-conflict-or-a-rejected-push.md) starts
from the conditions of the Treebind and says what to do.

| Reason | What it means | What to do | The next pull |
| :-- | :-- | :-- | :-- |
| `Blocked` | A file that the update changes has a local edit or was removed, or an untracked file is in its way. The message names some of them. Nothing was written | Commit, revert or remove the files; put back a file that you removed, or let a `bidirectional` Treebind commit the removal. The next pull goes on | At the interval |
| `Diverged` | Your directory and the branch each have commits that the other lacks, and the Treebind only pulls, so it has no policy to say which side wins. The message says how many. Nothing was written. A branch that was force-pushed looks like this | Nothing is lost. Decide which side is right: [recovering from a conflict or a rejected push](recovering-from-a-conflict-or-a-rejected-push.md#a-branch-that-was-rewritten-under-a-treebind-that-only-pulls) says how to make the volume follow the branch | At the interval |
| `RepositoryMismatch` | The checkout has no history in common with the branch: it is of another repository. Only the first pull that fetches after a start that had [no room](git-directory.md#room-on-the-claim) to fetch says this; a start with room says it in the `Checkout` check. Nothing was applied | Set the URL back, or empty `.treebind/git` to start again ([the checkout](checkout.md)) | At the interval |
| `BranchGone` | The repository has no such branch any more | Put the branch back, or set `spec.repository.branch` to one it has | At the interval |
| `PathNotFound` | The branch has something at `spec.repository.path` that is not a directory. A directory that the repository removed is an update that removes its files, which [the deletion guard](deletion-guard.md) judges. Nothing was written | Put the directory back, or check `spec.repository.path` | Longer, up to ten minutes |
| `PathMismatch` | The checkout was made for another directory, or for the whole repository: see [the directory of the repository](repository-path.md). Nothing was written | Remove or set back `spec.repository.path`, or start again | Longer, up to ten minutes |
| `ReservedPath` | The update brings a file named `.treebind` into a directory that holds the agent's state | Use a `subPath`, or rename the file | At the interval |
| `CaseCollision` | The update, or what a resolution would make, has two names that differ only in case, on a volume that holds one file for both. Nothing was written | Rename or remove one of each pair in the repository ([names that differ only in case](checkout.md#names-that-differ-only-in-case)) | At the interval |
| `GitDirUnsafe` | The Git directory holds something the agent did not put there | See [the Git directory](git-directory.md) | At the interval |
| `TooManyDeletions` | The update would remove more than 100 files from your directory, or every file of the branch. The message says how many and names some. Nothing was written | Check the branch. If the update is meant, raise `spec.sync.maxDeletions` or remove the files yourself, as [the deletion guard](deletion-guard.md) says, and the next pull goes on | At the interval |
| `TooManyCommits` | A conflict would need a commit, and the agent made as many commits in the last hour as `spec.commit.maxPerHour` allows. The conflict was not resolved and nothing was written | See [echo loops](echo-loops.md). The next pull goes on once one of the commits of the hour is an hour old | At the interval |
| `FetchFailed` | The repository cannot be reached, or the known hosts revoke the key of the host. The message has what Git said | Check the address and the known hosts. `Could not resolve hostname` and `Connection timed out` can be a network policy that blocks the sync pod ([network policies](network-policies.md#the-sync-agents-egress)). The agent recovers by itself | Longer, up to ten minutes |
| `HostKeyMismatch`, `HostKeyUnknown` | The known hosts do not have the key that the Git host offered: they list other keys for it, or none. Nothing was fetched | Verify the key before you change the known hosts, as [host keys](host-keys.md) says. The next try reads them, with no restart | Longer, up to ten minutes |
| `CertificateNotTrusted` | The certificate of the `https://` host does not verify or does not name it, or the CA bundle holds no certificate. Nothing was fetched | Name the authority that signed it in `spec.agent.network.caBundleConfigMapRef` ([reaching a Git host](restricted-networks.md#a-certificate-of-your-own-authority)). The next try reads a changed ConfigMap, with no restart | Longer, up to ten minutes |
| `AuthenticationFailed` | The host refused the token, the key or the GitHub App, as for one that expired or was revoked, or asked for a credential that the Treebind does not give | Put a token or a key that the host takes in the Secret, or put right what the message says of the [GitHub App](credentials.md#when-github-does-not-give-a-token) ([credentials](credentials.md#when-the-host-does-not-let-the-agent-in)). The next try reads it, with no restart | Longer, up to ten minutes |
| `SigningFailed` | A conflict needs a commit, and the key of `spec.commit.signing` cannot be used. The checkout was not changed | Put the key right in the Secret ([signed commits](local-changes.md#it-signs-what-it-commits)). The next try reads it, with no restart | Longer, up to ten minutes |
| `VerificationFailed` | `spec.repository.verification` is set, and the tip of the update has no signature, is signed by a key that is not listed, has expired or is revoked, or the file of its format cannot be used. The message says which, with the fingerprint of the key. Nothing was written, and it is no conflict | Sign the tip with a listed key, or list its key ([it verifies what it pulls](#it-verifies-what-it-pulls)). The next try reads the files again, with no restart | At the interval |
| `InsufficientSpace` | The claim has too little [room](git-directory.md#room-on-the-claim): nothing was fetched, applied or resolved, or the volume refused a write, one of the writer lock included, because it was full or over its quota. The agent removes the temporary object files that Git left, and the message names them | Make the claim larger, or free room on it ([room on the claim](git-directory.md#room-on-the-claim)) | At the interval when nothing was written; longer, up to ten minutes, after a write that the volume refused |
| `PullFailed` | The agent could not read or write the volume, as for one that turned read-only, or the checkout is not what a pull expects, or it could not set up what pulls, or it could not remove a lock file that a killed Git left | The message says which | Longer, up to ten minutes |
| `Refused` | The update was not applied, or lock files were not removed, because the agent could not check that it still holds the writer lock | The agent stops with the exit code 3 if the lock is lost, and its pod's restart waits for the lock again | Longer, up to ten minutes |

## A budget for each Git host

Every sync pod asks its Git host about the repository once every `spec.sync.interval`, so a thousand Treebinds at 30
seconds ask one host 2,000 times a minute, and a host that is asked too often refuses every one of them. The operator
counts the Treebinds by the host of `spec.repository.url` and keeps the polls that they make of one host within a budget,
**600 polls a minute** unless the installation says another. While they ask for no more than that, nothing changes. When
they ask for more, the operator gives those that ask for more than their share a floor, the least time between two pulls,
and the agent waits the longer of `spec.sync.interval` and the floor. The operator writes the floor into the ConfigMap
`<name>-sync-keys`, which the agent reads, so it reaches the agent in a minute or two, with no restart
([ADR 0091](adr/0091-the-operator-gives-the-agents-of-a-git-host-a-floor-under-their-pull-interval.md)):

```
kubectl get configmap <name>-sync-keys -o jsonpath='{.data.pull-floor}'
```

It says `0s` for a Treebind that is not slowed. The condition [`PullsDelayed`](agent-status.md#pullsdelayed) of the Treebind
is `True` while its agent holds a floor above its interval, and the metric
[`treebind_sync_effective_interval_seconds`](metrics-and-events.md#metrics) has the interval that the agent pulls at.

The budget of a host is shared between the namespaces that pull from it first, and then between the Treebinds of each. A
Treebind that asks for less than its share keeps its interval, and what it does not use goes to those that ask for more,
so a namespace with many Treebinds does not take the share of the others. With the budget of 600:

| On one host | What happens |
| :-- | :-- |
| 200 Treebinds at 30s (400 polls a minute) | Nothing changes |
| 1,000 Treebinds at 30s (2,000 polls a minute) | Each pulls every 100s |
| 900 Treebinds at 30s in one namespace and 10 at 30s in another | The 10 keep 30s, and the 900 pull every 94s |
| 100 Treebinds at 30s and 20 at 1s, in one namespace | The 100 keep 30s, and the 20 pull every 3s |

So that a Treebind that comes or goes does not rewrite the floor of every other, a floor that rises is written a tenth
higher than it is counted, and one that falls is written again only when it has fallen by a fifth. A host that had floors
and is within its budget again keeps floors while it is asked more than nine tenths of it, counted against those nine
tenths and never longer than before. A restart of the operator counts anew.

Set the budget with the values of the chart. `0` is no budget, and a host is named as it is in the address of the
repository, without a port:

```yaml
gitHostBudget:
  pollsPerMinute: 600
  hosts:
    github.com: 900
    git.example.com: 0
```

With `install.yaml` or kustomize, set `GIT_HOST_POLLS_PER_MINUTE` and `GIT_HOST_POLLS_PER_MINUTE_BY_HOST`
(`github.com=900,git.example.com=0`) on the Deployment of the operator.

What the budget counts, and what it does not:

- It counts polls. A poll is one question for the tip of the branch, and a fetch only when the branch moved, so a branch
  that moves at every poll costs the host twice the budget.
- It does not count pushes, which follow what the application writes, and which `spec.commit.maxPerHour` bounds through the
  commits of each Treebind. Nor the calls of a start, which asks the host at once, so that a restart of the whole cluster is
  still a burst, nor the calls of the host's REST API for pull requests and GitHub App tokens.
- The first pull after a start comes within `spec.sync.interval`, and until a pull has not failed the tries grow from the
  interval too, so a new Treebind is not ready later because of the budget.
- A [suspended](agent-status.md#a-suspended-treebind) Treebind is not counted, so its share goes to the others.
- A [webhook](webhook.md) still makes an agent pull at once, but not sooner after its last pull than the floor. Many
  Treebinds that hear one push pull at the same moment.
- A host is told apart by its name alone, so another name or an address of the same host has a budget of its own.
- The budget is of one operator, which counts the Treebinds of the namespaces that it serves. Two clusters that use one host
  each have their own.
- A sync pod of an earlier release, or a sidecar whose application's pod was not made again since the upgrade, reads no
  floor. It is counted, and is not held back.

The budget is a courtesy to the Git host and not a limit that a tenant cannot pass. Whoever may write ConfigMaps in a
namespace can lower the floor of its Treebinds: the operator writes its own again within 10 minutes, but a ConfigMap
that they delete and make again as their own is never written by the operator, which only logs that. They can also ask the
host from a pod of their own.

## Things to know

- **The first pull is up to one interval after the checkout.** It is not a delay of the checkout: the checkout
  has just fetched the branch. After a start that finds an update that was cut off, it comes at once.
- **Commits on the branch that remove files remove them from your directory**, up to 100 files in one update.
  The commit your directory was at is kept, and [the deletion guard](deletion-guard.md) says how to get files
  back from it.
- **A conflict is resolved by an update, so it is refused for what an update is refused for.** A file that has a local edit or was removed and
  that the resolution would change, an untracked file in its way, too many deletions and a lost lock are `Blocked`,
  `TooManyDeletions` and `Refused` for a resolution as they are for an update, and nothing is written.
- **A pull that is `Blocked`, `Diverged` or `TooManyDeletions` is tried again at every interval**, and is logged
  once. It costs one question to the repository while the tip does not change.
- **Changing `spec.sync.interval` replaces the sync pod.** The new pod uses the new interval.
- **The agent is ready once a pull has passed, and stays ready.** The sync pod, and so the `Ready` condition of the
  Treebind, turns ready after the first pull that is `Passed`, whether the checkout was at the tip, advanced or
  ahead. A pull that fails later does not make the pod not ready: the files are as they were, and the check says what the
  pull found. The condition `Synced` says it in the Treebind, at once for a reason that a person puts right and once it has lasted
  four intervals for one that the sync puts right by itself, such as `FetchFailed`, and turns `Ready` `False` only for a reason
  that a person puts right, as [the conditions](agent-status.md#ready) say. A repository with no commit yet, and a branch that is
  gone, say `BranchGone`, so the Treebind is not ready until the branch has a commit. See [the probes](agent-status.md#the-probes).
