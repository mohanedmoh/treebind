# 0075. The agent signs its commits with an SSH key of the Treebind

- Status: accepted
- Date: 2026-12-16
- Issue: #64
- Extends: [ADR 0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md), whose Runner switches every signing
  program off, [ADR 0031](0031-the-agent-commits-the-files-that-have-settled-as-literal-paths-in-one-commit-by-one-author.md),
  [ADR 0034](0034-the-agent-resolves-a-conflict-by-the-policy-of-the-treebind-one-file-at-a-time-in-the-update-of-a-pull.md) and
  [ADR 0036](0036-the-agent-syncs-one-directory-of-the-repository-as-the-root-of-the-synced-directory-through-snapshots-of-it.md),
  which make the commits that are pushed

## Context

Every commit of the agent has one author (ADR 0031), and nothing shows that the agent made it: a repository that takes only
signed commits refuses the push, and a reader of the history cannot tell a commit of the agent from one that someone else
wrote with its name (FR-14). The image of the agent has `ssh-keygen` and `gpg`. The Runner switches signing off on every
command (ADR 0013), so that a config that the application plants cannot run a program, and the sync pod has a read-only root
filesystem with no place to write a temporary file, which signing needs: Git writes the commit to a file, has it signed and
reads the signature back.

## Decision

**`spec.commit.signing.sshKeySecretRef` names a Secret key with an SSH private key with no passphrase, and the agent signs
every commit that it pushes with it, with an SSH signature.** The commits of the files that settled, the commits that resolve
a conflict and the commits that carry a directory of the repository (ADR 0036) are signed. The snapshot commits of such a
directory in the checkout are never pushed and are not. Only a Treebind that syncs in both directions gets the key.

**Only the Runner signs, and only `commit` and `commit-tree`.** It adds `gpg.format=ssh`, `ssh-keygen` as the program and the
key on the command line, after its fixed settings, and `-S`, which callers may still not pass. `commit.gpgSign` stays false:
`git commit-tree` does not follow it, and a `merge` then never signs.

**Nothing is committed unsigned.** Before a command that signs, the Runner asks `ssh-keygen` for the public key of the file
with an empty passphrase. A key that is missing, is not a private key or has a passphrase fails the step with a new reason,
`SigningFailed`, and nothing is written: Git words these failures differently for each, and none of them well. `Synced` is
`False` and, since a person has to put the key right, so is `Ready`. The key is read at every commit, so a rotated Secret
needs no restart.

**The file that is signed is written to an `emptyDir` of the sync pod alone, at `/tmp`, of 16 MiB.** On the claim, the
application could swap the file between Git writing it and `ssh-keygen` reading it, and get a signature over what it chose.
The pod of a Treebind without `signing` is the one that it was.

Not chosen:

- **GPG.** It needs a key ring in a home directory and an answer for a passphrase. A `gpgKeySecretRef` can be added to
  `signing` later without breaking it.
- **The key of `auth.sshKeySecretRef`.** It is a deploy key, which no host verifies signatures with, and a Treebind with a
  token has none.
- **A key that the operator makes.** It would need the operator to write Secrets, which it may not (RBAC), and a person would
  still register it at the host.
- **A passphrase.** It would be a second value in the same Secret, which protects nothing from whoever can read the Secret.
- **Signing the commits that wait when the key is set.** The agent rewrites nothing.

## Consequences

- A repository that takes only signed commits takes the pushes of a Treebind with a key that its host knows.
- A host shows a commit as verified only when the key is registered to the account of the committer's email, which the
  default author does not have.
- A commit that waited unsigned when the key was set is pushed unsigned, and such a repository refuses that push. With a repository
  path the commits that wait are made again for the repository, and are signed.
- The sync pod has an `emptyDir`, so `kubectl drain` of its node needs `--delete-emptydir-data`; the pod lists it for the cluster
  autoscaler, with the passwd volume of ADR 0042 when it has one, so that the node can be taken down.
- `ssh-keygen` refuses a user that has no entry in `/etc/passwd`, which the image has for 65532 only. A platform that gives the pod a
  user ID needs the passwd file of ADR 0042 for signing too, also for a repository over https, and `SigningFailed` says so in its
  message and not that the key is wrong.
- Verifying the signatures of pulled commits is [ADR 0076](0076-the-agent-applies-a-pulled-update-only-when-its-commit-is-signed-by-a-key-that-the-treebind-lists.md) (#88). It has a field of its own, `spec.repository.verification`, with the public keys that may sign, and shares the `/tmp` volume of this decision.
- A signature says that the agent made the commit, not who wrote the files in it: the application decides what they hold.
