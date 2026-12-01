# 0059. A daily check proposes a new agent base image when Git or OpenSSH in it changed

- Status: accepted
- Date: 2026-12-01
- Issue: #148
- Extends: [0010](0010-the-agent-image-is-built-on-chainguards-git-image.md), whose procedure for a new Git it prompts

## Context

NFR-14 asks that the sync image bundles a current Git and is rebuilt when Git ships a security fix. The agent carries the
Git of its base image, `cgr.dev/chainguard/git`, pinned by digest in `.ko.yaml` (ADR 0010). A fix reaches users when a
maintainer takes the new digest, raises `MIN_GIT` and cuts a patch release (`docs/releasing.md`). Nothing prompts that, so a
stale Git stays in the image until someone remembers.

The digest says little about Git. Chainguard rebuilds the image whenever one of its packages changes, and the image is the
closure of Git, so every package in it is one of Git's dependencies. On 2026-12-01 the pinned digest and `latest` had the
same Git, 2.56.1, and differed in 46 of the 57 packages of the newest image: `git` itself was `2.56.1-r0` and `2.56.1-r3`, glibc `2.44-r16` and
`2.44-r31`, and zlib, expat, curl and ncurses had new versions. A check that proposes a pin whenever the digest differs would
open an issue on nearly every day and keep it open for ever.

## Decision

A workflow, `agent-base.yml`, runs `hack/agent-base-update.sh` every day at 04:41 UTC, and on demand. The script reads the
package database of both images (`/lib/apk/db/installed`, from `docker create` and `docker cp`) and compares two packages: `git`
and `openssh-client`, which are Git and the ssh that Git runs for an `ssh://` remote. The whole string is compared, the revision
included. A new upstream release changes the version. A fix that Chainguard backports changes only the revision (`-r0` to
`-r3`), and that is the case that NFR-14 is about.

When one of the two differs, the script prints the body of an issue: the two packages with the pinned and the newest version,
both digests, the value of `MIN_GIT`, whether `hack/verify-agent-base.sh` found Chainguard's signature on the new digest, a
pointer to the steps of `docs/releasing.md`, and, in a folded section, every package that differs. When neither differs it
prints nothing. A signature that does not verify does not stop the report: it is said in it, with what cosign said, so a
digest that is not signed is not pinned by someone who read only the title.

`hack/agent-base-issue.sh` keeps one issue for it, found by its title and the label `area/packaging`, as the nightly run keeps
one for its failures: it opens it with the labels `area/packaging` and `needs-triage`, rewrites its body when the report
changed, and closes it with a comment when the report is empty, which happens when the pin has been taken. It writes no comment
while it is open, so a body that moves with the newest image sends no notification.

The workflow is a scheduled one, so it starts without the owner's approval, as the nightly run does, and it has the permission
to write issues and nothing else. cosign is the one of `ci.yml` and `release.yml`, pinned by version and by the SHA-256 of the
download. `hack/test-agent-base-update.sh` runs both scripts against stand-ins for `docker`, `cosign` and `gh`, in the `image`
job of CI.

The script does not change `.ko.yaml` or `MIN_GIT`. Whether a rebuild or a release fixes a vulnerability is for the person who
reads what Chainguard says about the package, and `MIN_GIT` is raised only for a release that does.

## What was tried

- The script against the real registry on 2026-12-01 found `git` and no other change of the two, and said that Chainguard signed
  the newest digest. It read both package lists in 4 seconds with the images cached.
- `docker buildx imagetools inspect` exits with an error when the reader of its output closes the pipe early, which `awk` did
  with `exit`. A run of the script failed three times in a row on this, after an earlier run had passed with the same code,
  so it comes and goes. The output is read whole now, and five runs after that passed.
- OSV, which serves Chainguard's advisories, was asked about every package of the two images. It listed 96 advisories for the
  pinned image and 82 for the newest, 26 of them for each of the two OpenSSL libraries in both. A trigger on advisories
  would need rules about which count, and was not tried further.

## Consequences

- A change of Git or ssh in the base image shows within a day as an issue that says what moved and how to take it. The owner
  can leave it open, and it follows the newest image.
- Other packages of the image (glibc, libcurl, OpenSSL, the CA bundle) do not propose a pin by themselves. A fix in one of
  them reaches the agent with the next pin and not before. This is a decision about noise and not a claim that they do not
  matter: the cure is a check that reads advisories, below.
- The check asks `cgr.dev` for two images a day and nothing else. It sends nothing from this repository.
- A scheduled workflow runs only from the default branch, so the first run is after the merge, from "Run workflow".
- The operator's base image, `defaultBaseImage` in `.ko.yaml`, is not checked. It has no Git and no ssh.

## Alternatives

- **Dependabot.** It does not read `.ko.yaml`. A Dockerfile that only Dependabot reads, with a check that it agrees with
  `.ko.yaml`, would make it propose a pull request for every new digest, and every one of them would fail that check until
  someone edited `.ko.yaml` by hand. It would also have to reach `cgr.dev`.
- **A workflow that opens the pull request.** A pull request that the workflow's token opens starts no workflow, and the ones
  of this repository wait for the owner anyway, so the owner would close and reopen it to get CI. The issue carries the same
  information, and the steps are a few lines.
- **A proposal on every new digest.** See the context: it never rests.
- **A scan of the two images for advisories** (Trivy, Grype, OSV). It is the right answer to "is there a fix pending", and
  covers glibc and OpenSSL as well. It adds a tool, or a service, with rules about which finding counts, and is left for when
  the images are scanned for the sake of the beta's finding count.
