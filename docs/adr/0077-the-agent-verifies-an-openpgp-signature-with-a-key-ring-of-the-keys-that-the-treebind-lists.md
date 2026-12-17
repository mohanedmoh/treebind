# 0077. The agent verifies an OpenPGP signature with a key ring of the keys that the Treebind lists

- Status: accepted
- Date: 2026-12-17
- Issue: #419
- Extends: [ADR 0076](0076-the-agent-applies-a-pulled-update-only-when-its-commit-is-signed-by-a-key-that-the-treebind-lists.md), whose gate,
  reason, fail-closed rule and push gate stay as they are, and [ADR 0013](0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md),
  whose Runner switches `gpg` off for every other command

## Context

ADR 0076 verifies SSH signatures only. A Git host signs the commits that it makes itself, such as a merge or a squash with its
button, with an OpenPGP key of its own, so a branch whose tip such a button made was refused. The agent image has Git and `gpg`,
and no `gpg-agent`, `dirmngr` or `gpgv`. Measured in it: `gpg` does not read an armored file as a key ring, and reads a binary
one; a home that holds a `gpg.conf` alone is enough to verify, and nothing is written to it; and the exit status of
`git verify-commit` does not say what the signature is, because Git 2.56 ends with 0 for a signature of a key that has expired.

## Decision

**A second field, `spec.repository.verification.openPGPKeysConfigMapRef`, names a ConfigMap key with armored public keys.** One
of the two fields is set, or both, and a commit is checked against the file of its own format only. The two files have nothing in
common to tell them apart by, and a field for each says what a Treebind trusts. The file is mounted and read as that of the
allowed signers is: at every check, with nothing cached, and a file that is missing, holds no public key or holds any other block
refuses every update of the format.

**Each check builds a key ring and a home for `gpg`, and removes them.** The agent decodes the armor itself, puts the packets of
every public key block into one file, and refuses a file whose packets `gpg` would read otherwise than its owner means: `gpg`
reads such a ring as it is, takes the first copy of a key and nothing of a later one, so a key that is there twice, with its
revocation in the second copy, or a certificate of revocation that is a block of its own, would leave a key trusted that was
taken back; and it ends the ring at a packet that it cannot read, as a key of version 6, so that none of the other keys is
found and the refusal says that a key which is listed is not. The agent therefore asks of each block that it begins with a key,
holds only the parts of a public key (keys, subkeys, user IDs, attributes, signatures), has only keys of version 4, and that no
key is there twice. It writes beside the ring a `gpg.conf` with `no-default-keyring`, that file as the only key
ring and `trust-model always`, which take the web of trust and the trust database away: a key is trusted because it is listed.
`auto-key-import`, `auto-key-retrieve` and `auto-key-locate` are off, `dirmngr` is disabled and no agent is started, so that no
key comes from the signature or the network. The home is made in the temporary directory of ADR 0075, and Git is given it as
`GNUPGHOME` for that one `verify-commit`, with `gpg.format`, the path of `gpg` and `gpg.minTrustLevel=undefined`, so that a
setting of the repository cannot raise or lower what is asked.

**`gpg` is given only a signature that is one detached signature.** The agent reads the block of the commit before `gpg` does:
one armored block of type `SIGNATURE`, holding one packet, a version 4 to 6 signature of a binary document (type 0x00), and
nothing before or after it. The `gpg` of the image refuses a signed message in that place and a standalone signature signs no
document, and a signature of a text (type 0x01) is made over the text with its line ends changed, which is not the object that
Git hands to `gpg`, but the agent does not depend on how a version of `gpg` answers them: what is not one detached signature of
a binary document never reaches it, and two packets are two signers whose verdicts are not one answer. Anything else is a
signature that does not match the commit.

**The verdict is read from the status lines of `gpg`, and not from the exit status alone.** A commit is verified when Git ends
with 0 and `gpg` reports one `NEWSIG`, one `GOODSIG` and one `VALIDSIG`, and no line that says the key is revoked or expired or
the signature expired or bad. The fingerprint that the message and the push gate use is that of the primary key, which
`VALIDSIG` gives also when a subkey signed.

**A signature made with SHA-1 is refused, by the agent.** `gpg` takes it, as it takes one of SHA-256. The agent reads the hash of
the signature from `VALIDSIG` and says `DigestRefused`, with the fingerprint of the key, for every hash but SHA-2 and SHA-3, one
that it does not know included. A commit hashes what the whole branch holds, so a collision in the hash of its signature is a
forged branch. The setting `weak-digest SHA1` of `gpg` does the same for the data and was tried first: it holds for every
signature that `gpg` checks, the signatures on a key too. Measured in the image, a key whose own signatures are SHA-1, as those of
an old key are, was unusable with it, and a key that was revoked with a certificate of SHA-1, as an old certificate is, was
`GOODSIG` and applied again: the revocation was ignored. The two are tests, and the setting is not used.

**A key that the file lists and `gpg` cannot use is told apart from a key that is not listed.** Such a key, one with no user ID
or with no key that may sign, makes `gpg` report `KEY_CONSIDERED` with the flag for unusable and then a signature with no
public key, which is the answer for a key that is missing. The agent reads the first and says `KeyUnusable`, so that a person
who listed the key is not told that it is not listed.

**A commit with no signature that Git reads is unsigned.** A SHA-1 repository holds `gpgsig-sha256` of a commit that was made in
a SHA-256 one, and Git does not read it: `verify-commit` ends with 1 and writes nothing. The agent looks at the headers
itself, so that the answer is "no signature" and not that `gpg` ended without a verdict.

**A key that has expired or is revoked refuses every commit that it signed.** `gpg` judges the expiry when it verifies, and the
date in a commit is the signer's to write, so a commit that was signed before the expiry is not told apart from one that is
dated so. A person who keeps a key extends its expiry and lists it again.

**The push gate of ADR 0076 does not change.** The agent signs with SSH only, so its own commit is still known by the
fingerprint of its key, also for a Treebind that lists OpenPGP keys alone: `ssh-keygen` is asked with no allowed signers.

**The daily check of the base image watches `gpg` and `libgcrypt` too**, with `git` and `openssh-client` (ADR 0059): a fix
of the cryptography of `gpg` is in `libgcrypt`, and the version of `gpg` does not change with it.

Not chosen:

- **`weak-digest SHA1` in the `gpg.conf` of the home.** It ignores a revocation that was made with SHA-1 and refuses a key that
  was made with it, as above.
- **Accept a signature that was made before the key expired**, as a host that keeps what it once verified does. It trusts a date
  that the signer chose.
- **One field for both formats.** It needs a format of its own, or a guess from the content of the file.
- **An OpenPGP library in the agent.** It is a new dependency that parses the same input from the repository as `gpg`, which Git
  uses and the base image keeps patched.
- **`gpg --import` or `gpg --dearmor` to make the key ring.** It makes `gpg` a second program that the agent runs, for the sake
  of a few dozen lines that decode armor.
- **X.509 and `gitsign`.** They are refused, as before.

## Consequences

- A Treebind applies the merges and squashes of a Git host when the key of the host is listed. It then trusts the host, and
  everyone whom the host lets commit on the branch, and no longer the keys of people alone.
- An old key that has expired, as the one that GitHub signed with before 2024-01-16, refuses the tips that it signed until a
  newer commit is made. The host's new key is listed by hand: the agent fetches no key.
- `gpg` parses signatures that a writer of the repository chose, and OpenPGP parsers have had flaws. It runs in the agent
  container, as a user without root, on a read-only root filesystem and without capabilities, with a key ring of the call and in
  an image with no agent and no `dirmngr`.
- The tests that sign with OpenPGP need `gpg` on the machine, and are skipped without it, as those of SSH need `ssh-keygen`.
