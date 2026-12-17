# 0076. The agent applies a pulled update only when its commit is signed by a key that the Treebind lists

- Status: accepted
- Date: 2026-12-17
- Issue: #88
- Extends: [ADR 0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md), whose Runner switches every signing and
  verifying program off, [ADR 0020](0020-the-agent-pulls-by-fast-forward-and-never-writes-over-a-local-edit.md) and
  [ADR 0034](0034-the-agent-resolves-a-conflict-by-the-policy-of-the-treebind-one-file-at-a-time-in-the-update-of-a-pull.md), which
  apply a pulled update, [ADR 0036](0036-the-agent-syncs-one-directory-of-the-repository-as-the-root-of-the-synced-directory-through-snapshots-of-it.md),
  whose snapshots are not signed, and [ADR 0075](0075-the-agent-signs-its-commits-with-an-ssh-key-of-the-treebind.md), whose volume
  for temporary files it shares

## Context

Whoever can write to the branch changes the directory of the application: a pull applies what the branch holds (R-40, FR-22).
The rules of a Git host for protected branches trust every key of every account that may push, and say nothing for a mirror. The
agent signs its own commits since ADR 0075; this is the other direction, with the same kind of key. Two places write the files of
the repository into the directory, the first checkout and a pull, and both have fetched and named the tip before they write a
file. With `spec.repository.path` (ADR 0036) the pull compares snapshot commits that the agent makes, which are not signed: the
commit that a person signed is the tip of the repository that the snapshot is of. The Runner allows a fixed list of Git
subcommands, which has no `verify-commit`, and switches every program that signs or verifies off. Measured with plain Git
and `ssh-keygen`: an unsigned commit, a commit that a key signed that the file does not list, a key whose `valid-before` is past
and a commit signed with OpenPGP are all refused, and a commit of a listed key passes and names the key.

## Decision

**`spec.repository.verification.allowedSignersConfigMapRef` names a ConfigMap key with the file that Git's
`gpg.ssh.allowedSignersFile` reads, and the agent applies an update only when its tip commit has an SSH signature of a key in it.**
The file holds public keys, so it is a ConfigMap, mounted read-only in the sync pod of a Treebind in either direction and read
at every pull, with nothing cached: a key that is added or taken off is used at the next one, with no restart. Git's format brings
`valid-after` and `valid-before`, which Git judges at the time that the commit says it was made, and the signer chooses that
time: they are for the rotation of a key that is still trusted, and a person who leaves is taken off the file. There is no file of
revoked keys.

**Only the tip is verified, with `git verify-commit` that the Runner runs.** It adds the SSH settings and the file for that
subcommand only, as it adds the key for `commit` and `commit-tree`, and no caller can run `verify-commit` itself. A signature
covers the tree and the parents of the commit, so the signer vouches for the state of the branch at the tip, and a signed merge
of someone's unsigned commits is the signer's word for them. For `spec.repository.path` the tip is that of the repository,
which the pull knows as the source of the snapshot, and not the snapshot. A change of the repository outside the directory leaves
the snapshot as it was, so the pull is up to date, applies nothing and verifies nothing.

**The gate is before the first write.** The first checkout verifies before it writes a file, adopts a directory or goes on with
one that was cut off, and a pull verifies before the fast-forward and before the resolution of a conflict, so `followRemote`,
`followLocal` and an adapter that reads the checkout are all behind it. Only an update that would be applied is verified: a pull
that is up to date, ahead, or diverged for a Treebind with no policy asks nothing of the file, so taking a key off it does not
undo what is in the directory.

**A Treebind of a directory that verifies and signs does not push on a tip that no one it trusts signed.** A change of the
repository outside the directory is no update, and the checkout holds its tip all the same. The commit of the agent that carries
the directory stands on that tip and its signature vouches for what is below it, so another Treebind that lists the key of this
agent would apply what a writer with no listed key put there. The push therefore verifies the tip that it stands on, and accepts
one that a listed key signed or that the agent signed itself, by the fingerprint of its key, since its own last commit is that tip
after a push and the file need not list the key. Anything else is `VerificationFailed` and nothing is sent. A Treebind that does
not sign says nothing for what is below its commits and is not held. An unfinished first checkout that is refused keeps its
marker and its Git directory, so that the next start finishes it once the key is listed again.

**An update that is not verified is not applied, and it fails closed.** The reason is `VerificationFailed`: `Synced` is `False`,
`Ready` is `False` with `NotSynced`, and the message names the short commit and why: no signature, a key that the file does not
list or lists for another time (with its fingerprint, as a host shows it), a signature that does not match the commit, a signature
that is not an SSH one, or a file that is missing, empty or unreadable. It is not a conflict and no policy resolves it. It is
asked again at every interval with no longer wait: the host answered, and a person puts it right by signing a newer commit or
listing the key. The pull keeps the tip that it fetched, so a refused tip costs one question for each interval, as an idle
Treebind does.

**`ssh-keygen` needs the user in the passwd file and Git needs a place to write, as for a signature.** The `emptyDir` of 16 MiB
at `/tmp` of ADR 0075 is made once for a pod that signs, verifies or does both, and the passwd hint and file of ADR 0042 apply.

Not chosen:

- **Every new commit, as `git merge --verify-signatures` does.** It is stricter, and it refuses the first pull of any repository
  that has an old unsigned commit. A setting can ask for it later without breaking this one.
- **The rule of the host for signed commits alone.** It stays the first line, but it trusts every key of every account that may
  push.
- **A Secret.** The keys are public.
- **OpenPGP.** It needs a key ring that the agent builds from the public keys at each pull. It is #419, which
  [ADR 0077](0077-the-agent-verifies-an-openpgp-signature-with-a-key-ring-of-the-keys-that-the-treebind-lists.md) decides.

## Consequences

- A Treebind with the field applies only what a listed key signed, for the first checkout and every pull. A branch whose tip is
  not signed, or is signed by anyone else, is not applied, and the application keeps what it has.
- **A commit that GitHub signs with its own OpenPGP key is refused**, as one that its merge or squash button makes is, until #419.
  Merge locally and push a signed commit.
- Not checked: what is in the directory when the field is set, tags, the commits below the tip, and whether the name on a line of
  the file is the author, which Git does not compare either.
- A Treebind that commits and starts on an empty volume finds its own last commit as the tip, so its signing key is listed too.
- The sync pod has an `emptyDir` when it verifies, so `kubectl drain` of its node needs `--delete-emptydir-data`; the pod lists
  it for the cluster autoscaler.
- A platform that gives the pod a user ID needs the passwd file for verification too, and `VerificationFailed` says so in its
  message and not that the key is not listed.
