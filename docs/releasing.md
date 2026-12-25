# Releasing

Releases are cut from `main` by pushing an annotated tag. The
[release workflow](https://github.com/treebind/treebind/blob/main/.github/workflows/release.yml) does the rest. Only the
repository owner can create or move release tags, and, like every workflow, the
release waits for the owner's approval before it starts.

## Versions and tags

| What | Rule | Example |
| :-- | :-- | :-- |
| Release tag | `vMAJOR.MINOR.PATCH`, annotated, created from `main` | `v0.1.0` |
| Pre-release | `-alpha.N`, `-beta.N` or `-rc.N`, marked as a pre-release | `v0.1.0-rc.1` |
| One version | The images, the Helm chart (version and appVersion, without the `v`) and `install.yaml` carry the same version | chart `0.1.0`, images `v0.1.0` |

While the API is `v1alpha1`, a minor bump may break and a patch is fixes only.
Never delete or move a published tag. If a release is wrong, publish a fixed
patch and say so in the notes of the bad release.

## Release checklist

1. Every issue in the milestone is closed or moved, and `main` is green. Run
   `make test-upgrade` on the commit that you are about to tag: it upgrades
   the newest published release to that commit and checks that a Treebind keeps
   syncing and nothing is lost (see [the upgrade test](development.md#the-upgrade)).
2. Take the newest base for the agent image, when `.ko.yaml` does not have it yet, by the steps for
   [a security release of Git](#when-git-ships-a-security-release). The daily check looks at four of its packages.
   A fix in another one, such as OpenSSL, comes with this step.
3. Open the draft release notes (see [release.yml](https://github.com/treebind/treebind/blob/main/.github/release.yml) for
   how pull requests are sorted). Each breaking change says what to do instead.
4. Set the version that [the quickstart](quickstart.md) installs, the `--version`
   of its `helm install`, to the version you are about to tag, without the `v`,
   in a pull request, and merge it. `hack/quickstart-version.sh` prints the
   version of the page. The release fails at its first step when the two differ,
   except that a pre-release may leave the page at a release that is not a
   pre-release. [The recipe for n8n](recipes/n8n.md) names the version of the
   bridge, with a `v`: set it too, and take away the note that the bridge is not
   in a release yet, there and in [its guide](bridge.md). `make test-recipes`
   fails when the pages do not fit together.
5. Create an annotated tag on `main`, at that merge or after it, and push it:
   ```sh
   git tag -a v0.1.0 -m "v0.1.0"
   git push origin v0.1.0
   ```
6. Approve the **Release** run on the Actions tab (**Review pending
   deployments**, then `ci`), and watch it finish.
7. Verify the signatures (below).
8. Run the quickstart and the worked examples against what was published:
   `make test-quickstart RELEASED=1` makes a kind cluster, runs every command of
   the pages as they are written, with the published chart and images, and
   deletes the cluster. `make test-recipes RELEASED=1` does the same with the
   recipes. Then, on a clean kind cluster, install once from
   `install.yaml`, which the quickstart does not use, and check that the operator
   rolls out and names the agent image of the release:
   ```sh
   kubectl apply -f https://github.com/treebind/treebind/releases/download/v0.1.0/install.yaml
   kubectl -n treebind-system rollout status deployment/treebind-controller-manager
   kubectl -n treebind-system get deployment treebind-controller-manager \
     -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="AGENT_IMAGE")].value}'
   ```
9. Announce in Discussions with the release link and any upgrade notes.

## What the workflow does

1. Checks that the tag is `v` plus a semantic version, that its commit is on
   `main`, and that the quickstart installs this version (step 4 of the
   checklist).
2. Runs lint, the tests and the end-to-end suite again on the tagged commit,
   the suite on amd64 and on arm64, and the specs that wait for minutes on amd64.
3. Checks Chainguard's signature on the agent's base image, then builds the
   operator, agent and bridge images with [ko](https://ko.build) for
   `linux/amd64` and `linux/arm64`, and pushes them to
   `ghcr.io/treebind/treebind-operator`, `ghcr.io/treebind/treebind-agent` and
   `ghcr.io/treebind/treebind-bridge`, tagged with the version and referred to by
   digest. ko attaches an SPDX SBOM to each image.
4. Signs every image digest with cosign, keyless, using the workflow's identity.
5. Packages the chart with the release version, pushes it to
   `oci://ghcr.io/treebind/charts`, and signs it. For a pre-release it adds the
   annotation `artifacthub.io/prerelease: "true"` to the chart first, and the step
   fails when the packaged chart has the annotation on a release that is not one
   or lacks it on one that is.
6. Renders `install.yaml` from `config/default` with the digests of the operator image and of the agent image filled in
   (`hack/build-installer.sh`). The base names an agent image that no release publishes, so the script reads the result
   back and fails the release when `install.yaml` does not say the two digests or has an image with the tag `latest`. CI
   runs the same script with digests that are not published.
7. Creates a **draft** GitHub release with notes generated from pull request
   labels, attaches `install.yaml`, the SBOMs and `checksums.txt`, and only then
   publishes it. A release that is already published cannot change once
   immutable releases are on, which is why the order matters. A tag with a suffix
   such as `-rc.1` is marked as a pre-release.
8. Pushes `charts/artifacthub-repo.yml` to the OCI repository of the chart at the tag `artifacthub.io`, for
   [Artifact Hub](#artifact-hub).

## Verify a release

Images and the chart are signed by the release workflow's identity. Replace the
digest with the one from the release page:

```sh
cosign verify \
  --certificate-identity-regexp '^https://github.com/treebind/treebind/\.github/workflows/release\.yml@refs/tags/v.+$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/treebind/treebind-operator@sha256:<digest>
```

The same command works for `treebind-agent`, for `treebind-bridge` and for
`ghcr.io/treebind/charts/treebind@sha256:<digest>`.

The releases up to `v0.1.0-beta.1` were made before the repository moved to the
`treebind` organization. Their images and chart are at `ghcr.io/mohanedmoh`, where
they stay, so name that address for them in the command above. Their signatures name
the old address of the workflow, so verify them with this identity:

```sh
  --certificate-identity-regexp '^https://github.com/mohanedmoh/treebind/\.github/workflows/release\.yml@refs/tags/v.+$' \
```

Check the downloaded assets against `checksums.txt`:

```sh
sha256sum --check --ignore-missing checksums.txt
```

Pin images by digest in production. The tag is a convenience and can be
re-pointed by whoever can push to the registry; the digest cannot.

## The agent image

The agent runs Git and ssh, so unlike the operator it is not built on distroless.
`.ko.yaml` gives it Chainguard's `cgr.dev/chainguard/git` as its base, pinned by
the digest of its multi-platform index. The image runs as UID 65532 with a passwd
entry and carries Git, OpenSSH and the CA certificates. For every package in it
there is an SPDX SBOM under `/var/lib/db/sbom`, with the license and the source
of the package. Git is GPL-2.0-only. The reasons for this base, and what they
cost, are in [ADR 0010](adr/0010-the-agent-image-is-built-on-chainguards-git-image.md).

Two scripts keep it honest. CI runs both on every pull request, and the release
runs the first before it publishes:

- `hack/verify-agent-base.sh` checks that Chainguard signed the digest in
  `.ko.yaml`. It needs cosign.
- `hack/check-agent-image.sh <image>` runs the agent image with the settings of
  the sync pod, a read-only root filesystem, no capabilities and no privilege
  escalation. It checks that the user is numeric and not root, that Git is not
  older than `MIN_GIT`, that ssh finds the user in the passwd file, and that Git
  can make a commit. Then it runs the image as a random user ID with group 0, as a
  platform may run the sync pod: the agent writes the passwd file as its init
  container does, and clones over ssh from a throwaway server started from
  `alpine`, which installs OpenSSH from the network. Against the same server it
  checks that a changed and an unknown host key are reported as
  `HostKeyMismatch` and `HostKeyUnknown`, and a certificate of an unknown
  authority as `CertificateNotTrusted`, because the agent reads them from the
  words of the image's ssh and libcurl. `make check-agent-image` builds the image
  and runs it.

### When Git ships a security release

The agent carries the Git of its base image, so a Git fix reaches users in a new
release of the agent. The workflow `agent-base.yml` looks every day whether the
`git`, `openssh-client`, `gpg` or `libgcrypt` package of `cgr.dev/chainguard/git:latest` differs
from the one in the pinned image, and opens an issue, titled "agent image: the base
image has a newer Git, ssh or GnuPG", with the new digest, the packages that differ and
whether Chainguard signed it. The issue is rewritten while the newest image changes
and closed when the pin has caught up
([ADR 0059](adr/0059-a-daily-check-proposes-a-new-agent-base-image-when-git-or-openssh-in-it-changed.md)).
It looks at those four packages and not at the digest, because the digest moves
nearly every day. To run it on demand, use **Run workflow** on its page in the
Actions tab. The steps:

1. Look up the digest of the current image. Chainguard rebuilds the image as its
   packages are updated. The `Digest:` line of the index is the one to pin:
   ```sh
   docker buildx imagetools inspect cgr.dev/chainguard/git:latest
   ```
2. Put it in `.ko.yaml`, under `baseImageOverrides`.
3. Raise `MIN_GIT` in `hack/check-agent-image.sh` to the release that has the fix,
   so that a base with an older Git fails.
4. Run `hack/verify-agent-base.sh` and `make check-agent-image`, and open the pull
   request.
5. After it merges, cut a patch release. A published image never changes.

## Packages

The workflow publishes four GHCR packages: `treebind-operator`,
`treebind-agent`, `treebind-bridge` and `charts/treebind`. A package that a workflow creates is
linked to this repository and takes its visibility, so while the repository is
public the packages are public too. After the first release of a package, check it
under the organization's **Packages**. If it is private, open it, then **Package
settings**, then **Change visibility**, then **Public**; GHCR has no API for
that setting.

Right after GHCR creates a new package it can briefly refuse the next write, so
the workflow retries registry writes (the image builds, the chart push and the
signatures) with a growing delay.

## Artifact Hub

The chart carries what [Artifact Hub](https://artifacthub.io) shows of it: the `artifacthub.io/*` annotations of
`charts/treebind/Chart.yaml` (license, category, the CRD, links) and the chart's `README.md`. The annotation
`artifacthub.io/prerelease: "true"`, which makes Artifact Hub list a version as a pre-release, is not in the file: the release
workflow adds it to the chart of a tag with a suffix, as it sets the version. The repository
`oci://ghcr.io/treebind/charts/treebind` is registered in the Artifact Hub account of the owner, as a repository of kind Helm
charts, and Artifact Hub reads each new version of the chart by itself.

What makes the listing a verified publisher is `charts/artifacthub-repo.yml`, which holds the ID that Artifact Hub gave the
repository. It is pushed to the same OCI repository at the tag `artifacthub.io`, with the media types that Artifact Hub looks for,
by `hack/push-artifacthub-repo.sh`. The release workflow runs that as its last step, after the release is published, so a failure
of it is a red run and not a release that is half made. It is the same file every time, so a push that is repeated changes
nothing. To push it by hand, as for a repository that has had no release since the file was added, log in to the registry with a
token that may write the package (`write:packages`) and run the script with [oras](https://oras.land):

```sh
echo "$TOKEN" | oras login ghcr.io --username <owner> --password-stdin
hack/push-artifacthub-repo.sh ghcr.io/<owner>/charts/treebind
```

The file has no `owners`, because Artifact Hub takes the email of an owner from the account and makes it public in the artifact.
Artifact Hub scans the images that `artifacthub.io/images` lists, and the chart does not list any, because their tag is the version
of a release.

## Maintainers: changing the release tools

The release workflow downloads ko, cosign and Helm at pinned versions and checks
each download against a pinned SHA-256. To update one, change its version and
checksum together in `release.yml`, and run the release against a throwaway
pre-release tag first. Helm has a second checksum there, `HELM_SHA256_ARM64`,
of the linux/arm64 download of the same version, which the release does not use
and `hack/pinned-helm.sh` does on an arm64 machine: change it with the version.
The chart job of CI fails, in the pull request that changes the pin, when it is
not the checksum of that download.
