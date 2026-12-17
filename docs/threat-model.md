# Threat model

This page says what Treebind protects, from whom, and how well. It is for a person who decides whether to run Treebind,
and for a contributor who changes it. Each threat has the protection that stands in its way, the page or decision record
that says so, the test that holds it, and what is left. The review behind this version was made in December 2026, on
the code of `main` before v0.1.0 (#66).

A change to the API, to the writer lock, or to code that a row of this page names updates the page in the same pull
request: a new row, a new test, or a new status. A finding that is made later is added to [Findings](#findings), and to its row.

## What is protected

| Asset | Where it is | Why it matters |
| :-- | :-- | :-- |
| The Git credential | A Secret of the namespace, mounted into the sync pod only ([credentials](credentials.md)) | It can read the repository, and for a `bidirectional` Treebind write it |
| The signing key, when `spec.commit.signing` names one | A Secret of the namespace, mounted into the sync pod only ([signed commits](local-changes.md#it-signs-what-it-commits)) | Whoever has it signs commits that the host shows as verified for its account |
| The repository | On the Git host | The agent pushes to it. A push of a secret, of a workflow, or of files the Treebind leaves out cannot be taken back |
| The data on the claim | The volume that the application and the sync pod share | The agent writes it at every pull. A file lost or written over silently is lost for the application |
| The cluster | The operator's roles, the pods it makes | The operator acts for anyone who may create a Treebind ([RBAC](rbac.md)) |

## The parties

Each party has only the access in the second column. The review asked, for each one, what it can reach and what stands
between it and what it should not reach.

| Party | What it has | What it is trusted with | What it must not reach |
| :-- | :-- | :-- | :-- |
| 1. The application | Writes anything on the claim, `.treebind` included when it runs as the agent's user or as root and mounts the whole claim. No API access, no other mount of the sync pod | The content of the synced files | Code execution in the sync container, the credential, the Git directory's configuration, anything outside the claim |
| 2. A writer of the repository | The content of the branch: links, `.gitmodules`, `.gitattributes`, odd paths, large or deep trees | The content of the synced files | The same, and data of the application that the Treebind does not sync |
| 3. A person who may create or change a Treebind | The verbs of `treebind-editor-role`, and nothing on Secrets, pods or RBAC | The Treebind: its repository, its claim, its sync | Secrets, claims and objects of the namespace that Kubernetes does not give them, and anything of another namespace |
| 4. Another pod of the cluster | A network path to the sync pod's port 8080 and to the operator's metrics port | Nothing | The report of the agent, the metrics, a way to slow or stop the agent or the operator |
| 5. The network and the Git host | What answers at the address of `spec.repository.url` | To serve the branch | The credential of another host, a sync with a host it pretends to be |
| 6. The supply chain | The images, their base images, the Go modules, the workflows, the chart and `install.yaml` | What the release workflow signs | A release that runs code that is not the project's |

## Trust boundaries

| Boundary | Between | What crosses it | What holds it |
| :-- | :-- | :-- | :-- |
| The claim | The application (1) and the sync container | Files | The agent reads and writes the synced files through a root that does not follow a link out of it, Git runs with a fixed configuration, and the Git directory is checked before every command ([ADR 0013](adr/0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md), [ADR 0019](adr/0019-the-agent-refuses-a-git-directory-that-holds-more-than-it-put-there.md)) |
| `.treebind` | The synced files and the agent's state | Nothing, with a `subPath` that the application mounts alone | The `subPath` ([Git directory](git-directory.md)); without one, mode 0700 and the checks above |
| The Git connection | The agent and the Git host (5) | The branch, the commits, the credential | ssh with a mandatory `known_hosts`, https with the image's certificate authorities, or those of `spec.agent.network.caBundleConfigMapRef` in their place ([ADR 0071](adr/0071-a-treebind-names-the-certificate-authorities-of-its-git-host.md)), through the one proxy of `spec.agent.network.httpsProxy` by `CONNECT` when there is one ([ADR 0072](adr/0072-a-treebind-names-the-https-proxy-of-its-git-host.md)), a token only for the origin of the URL ([host keys](host-keys.md), [ADR 0049](adr/0049-the-agent-gives-an-https-token-through-a-credential-helper-and-reports-authentication-failed.md)) |
| The Treebind | The person who writes it (3) and the operator | A pod spec, references to a claim and to Secrets | The CRD's rules, the operator's own narrow roles ([RBAC](rbac.md)). Not the rights of the person who writes it: see [T-2](#a-person-who-may-create-or-change-a-treebind-3) |
| The status endpoint | The operator and the agent; other pods (4) | The report | A token of the operator for the audience of that one Treebind, checked by the agent ([ADR 0011](adr/0011-the-agent-status-endpoint.md), [ADR 0015](adr/0015-the-operator-reads-the-agents-status.md)) |
| The release | The project and the people who install it (6) | Images, chart, `install.yaml` | Pinned actions, approved runs, keyless signatures and digests ([releasing](releasing.md)) |

## Threats

Status: **Held** means a test holds it today. **Partly held** means a part is held and the rest is a finding or is
accepted. **Open** means a finding stands in this version. **Accepted** means the project chose to leave it, and says so
where it is documented.

### The application (1)

| ID | Threat | What stops it | Test that holds it | What is left | Status |
| :-- | :-- | :-- | :-- | :-- | :-- |
| A-1 | A config key, a hook or an attribute file planted in `.treebind/git` makes Git run a program | Fixed settings on every command line, an empty environment, `GIT_ATTR_SOURCE` of an empty tree, and a look at the Git directory before every command ([ADR 0013](adr/0013-git-runs-only-through-a-runner-with-a-fixed-configuration.md), [ADR 0019](adr/0019-the-agent-refuses-a-git-directory-that-holds-more-than-it-put-there.md)) | `TestPlantedTrapsDoNotSpring` (`internal/agent/git/harden_test.go`), `TestVerifyGitDirRefusesWhatTheAgentDoesNotWrite` (`internal/agent/git/gitdir_test.go`) | Without a `subPath`, an application of the agent's user or root can write between the look and the start of Git ([Git directory](git-directory.md#without-a-subpath)) | Accepted without a `subPath`; Held with one |
| A-2 | A link in the synced directory makes the agent read or write outside the claim | Reads and writes of synced files go through `os.Root`; a link is committed as a link; the scan for secrets reads the link, not its target | `TestALinkToAFileOutsideTheClaimIsCommittedAsALinkAndItsTargetIsNotRead`, `TestALinkToASecretIsLeftOut` (`internal/agent/commit/secrets_test.go`), `TestLstatWorkTreeLooksAtAFileOfTheSyncedDirectoryAndNotBeyondALinkOutOfIt` (`internal/agent/layout/lstatworktree_test.go`) | None known | Held |
| A-3 | A link or a file in place of `.treebind`, `.treebind/git` or a directory on the way to the synced directory | The agent refuses a link, a file, another owner or an open mode, and follows no link inside `.treebind` | `TestPrepareRefusesALinkWhereADirectoryShouldBe`, `TestPrepareRefusesADirectoryThatIsSwappedForALinkAfterItWasLookedAt` (`internal/agent/layout/prepare_test.go`) | The way to the synced directory is looked at once, at start | Held |
| A-4 | A pipe or a device in place of a file makes the commit hang | The commit looks at a file again before it reads it, opens it without waiting for a writer, and reads only a regular file | `TestAPipeThatTookThePlaceOfAFileDoesNotHoldTheCommit` (`internal/agent/commit/verify_test.go`) | None known | Held |
| A-5 | The application writes a workflow or `.gitmodules` that the agent would push | The filter leaves out `.github`, `.gitlab`, `.gitlab-ci.yml`, `.gitea`, `.forgejo` and `.gitmodules` at the top of the synced directory, and the push refuses a commit that adds one ([ADR 0053](adr/0053-the-agent-pushes-only-commits-that-change-what-the-treebind-syncs.md)) | `TestFilterLeavesOutWhatTheHostOrACloneRuns` (`internal/agent/paths/filter_test.go`), `TestAPlantedCommitThatAddsAWorkflowIsNotPushed` (`internal/agent/push/scope_test.go`) | A Treebind whose `spec.repository.path` is such a directory writes into it on purpose | Held |
| A-6 | The application writes a secret that the agent would push | The scan by the rules of gitleaks leaves the file out ([ADR 0055](adr/0055-the-agent-leaves-out-of-its-commits-a-file-that-holds-a-new-secret-by-the-rules-of-gitleaks.md)) | `internal/agent/commit/secrets_test.go` | A secret of no known form, an encoded one, a file over 10 MiB or of an `exclude` pattern ([local changes](local-changes.md#it-leaves-out-a-file-that-holds-a-new-secret)) | Partly held |
| A-7 | The application's own change, or the removal of a file, is written over by a pull | Git's fast-forward refuses a local edit or an untracked file in the way, and the pull refuses an update that changes a file that the application removed, which Git would write again ([ADR 0020](adr/0020-the-agent-pulls-by-fast-forward-and-never-writes-over-a-local-edit.md), [pull](pull.md)) | `TestPullDoesNotWriteOverALocalEditAndSaysWhichFiles` (`internal/agent/pull/pull_test.go`), `TestPullDoesNotBringBackAFileThatTheApplicationRemoved`, `TestPullDoesNotReplaceALinkThatTheApplicationPutInPlaceOfADirectory` (`internal/agent/pull/removed_test.go`) | A `pull` Treebind cannot commit a removal, so its pull stays `Blocked` until the file is put back | Held |
| A-8 | The application fills the claim so that a checkout is left half written | Room is asked for before each step ([Git directory](git-directory.md#room-on-the-claim)) | `internal/agent/pull/space_test.go` | A write that the volume refuses anyway says `InsufficientSpace` | Held |
| A-9 | The application takes the signing key, or gets a signature over content that was never committed | The key is mounted in the sync pod only; the file that is signed is written to an `emptyDir` of that pod, never to the claim; the program and the key that sign are set on every command line, and a config of the repository that names them is refused ([ADR 0075](adr/0075-the-agent-signs-its-commits-with-an-ssh-key-of-the-treebind.md)) | `TestTheFileThatIsSignedIsWrittenToTheTemporaryDirectoryThatIsGiven`, `TestTheConfigOfARepositoryCannotChangeWhatSignsAndWithWhat` (`internal/agent/git/signing_test.go`) | The application decides what the files hold, so a signature says that the agent made the commit and not who wrote its files | Held |

### A writer of the repository (2)

| ID | Threat | What stops it | Test that holds it | What is left | Status |
| :-- | :-- | :-- | :-- | :-- | :-- |
| R-1 | A link in the branch that points out of the claim, and a later file below it | Git writes a link as a link and never writes through one | `TestPullWritesALinkOfTheRepositoryThatPointsOutOfTheClaimAsALinkAndNothingThroughIt` (`internal/agent/pull/content_test.go`) | None known | Held |
| R-2 | `.gitattributes` that select a filter, an encoding or `ident` | Attributes are read from an empty tree; a filter needs a config key, which the Git directory may not hold | `TestPullWritesTheBytesOfTheRepositoryWhateverItsAttributesSay` (`internal/agent/pull/content_test.go`) | None known | Held |
| R-3 | `.gitmodules` and a submodule that would be fetched or run | `submodule.recurse=false`, `fetch.recurseSubmodules=false`; a gitlink is an empty directory | `TestPullOfASubmoduleFetchesNothingAndWritesAnEmptyDirectory` (`internal/agent/pull/content_test.go`), `TestAPlantedGitlinkIsRefused` (`internal/agent/push/scope_test.go`) | None known | Held |
| R-4 | A path into `.treebind` when the whole claim is synced | The update is refused with `ReservedPath` ([ADR 0017](adr/0017-the-first-checkout-never-writes-over-data-it-did-not-put-there.md)) | `TestPullRefusesAnUpdateThatWritesIntoTheStateDirectory` (`internal/agent/pull/pull_test.go`) | None known | Held |
| R-5 | `..`, `.git` and names that some file systems read as `.git` | Git refuses such paths in a tree before it writes | Git's own checks; the filter's `TestFilterLeavesOutTheNamesThatNTFSReadsAsRepositoryControl` | Relies on the Git of the image, at least the version the agent checks for at start | Held |
| R-6 | An update that removes many files | The deletion guard and a recovery ref ([deletion guard](deletion-guard.md)) | `internal/agent/pull/guard_test.go` | The cap is a setting of the Treebind | Held |
| R-7 | A very large file or a pack that takes the memory of the sync container | `core.bigFileThreshold`, smaller delta caches, room asked for before a fetch | `TestNew` (`internal/agent/git/runner_test.go`) | A fetch larger than the claim fails with `InsufficientSpace` | Partly held |
| R-8 | A commit that the repository's own people did not sign, or that a writer of the repository forged, is applied to the volume | With `spec.repository.verification`, an update is applied only when its tip has a signature of a listed key, SSH in the allowed signers or OpenPGP in the file of public keys: the first checkout before it writes a file, and every pull before the fast-forward or a resolution, and for `spec.repository.path` the tip of the repository and not the snapshot. A commit that fails writes nothing, a file of keys that cannot be used refuses every update of its format, and a Treebind of a directory that signs does not push on a tip that no listed key and not the agent signed. An OpenPGP key that expired or was revoked is refused, and so is a signature made with SHA-1. `gpg` is given only a block that is one detached signature of a binary document, and a home that is made for the call, in which only the listed keys are known and nothing is fetched or started. A file of keys that holds a key twice, a certificate of revocation as a block of its own, a key that `gpg` cannot read or a packet that is no part of a public key is refused, because `gpg` would ignore a revocation in a second copy of a key and lose the keys that come after one it cannot read ([ADR 0076](adr/0076-the-agent-applies-a-pulled-update-only-when-its-commit-is-signed-by-a-key-that-the-treebind-lists.md), [ADR 0077](adr/0077-the-agent-verifies-an-openpgp-signature-with-a-key-ring-of-the-keys-that-the-treebind-lists.md), [pull](pull.md#it-verifies-what-it-pulls)) | `TestAnUpdateWhoseTipIsNotSignedIsNotAppliedAndSaysVerificationFailed`, `TestTheCommitThatIsVerifiedIsTheOneThatTheFetchBroughtAndNotTheOneThatWasAskedFor` (`internal/agent/pull/verify_test.go`), `TestAnAgentThatSignsDoesNotStandOnACommitOfTheRepositoryThatNoListedKeySigned`, `TestAnAgentThatSignsDoesNotStandOnACommitThatAKeyThatIsNotListedSigned`, `TestAnAgentThatSignsDoesNotStandOnACommitThatCarriesACopyOfItsOwnSignature` (`internal/agent/push/verify_test.go`), `TestOpenWritesNoFileForATipThatIsNotSignedAndNamesTheCommit` (`internal/agent/checkout/verify_test.go`), `TestTheConfigOfARepositoryCannotChangeWhoIsTrusted` (`internal/agent/git/verify_test.go`), `TestACommitOfAnOpenPGPKeyThatHasExpiredOrIsRevokedIsNotVerified`, `TestWhatIsNotOneDetachedSignatureIsNotGivenToGPG`, `TestTheConfigOfARepositoryCannotChangeHowAnOpenPGPSignatureIsChecked`, `TestARevocationThatGPGWouldNotReadIsARefusedFileAndNotACommitThatIsApplied`, `TestAKeyThatGPGCannotReadIsRefusedAndDoesNotHideTheOtherKeys`, `TestACommitSignedWithSHA1IsNotVerified`, `TestARevocationMadeWithSHA1IsHonouredAndAKeyMadeWithSHA1StillSigns`, `TestAListedKeyThatGPGCannotUseIsSaidSoAndNotNotListed`, `TestACommitWhoseOnlySignatureGitDoesNotReadIsUnsigned` (`internal/agent/git/verify_pgp_test.go`), `TestAFileThatGPGWouldReadWrongIsRefused` (`internal/agent/git/pgp_test.go`) | Only the tip: a signature of the tip does not say that the commits below it were signed, and the content of a directory that is there when the field is set is not looked at. Whoever holds a listed key can sign anything, and the files of keys are ConfigMaps that whoever may change them decides. The key that GitHub signs with vouches for whoever GitHub lets commit. Git judges `valid-before` at the date that the commit says, so a person who leaves is taken off the file, and an agent that does not verify signs on top of whatever the branch holds, so its key is listed only for a Treebind that follows what verifying agents write. `gpg` reads signatures that a writer of the repository chose | Held for the tip, when the field is set |

### A person who may create or change a Treebind (3)

| ID | Threat | What stops it | Test that holds it | What is left | Status |
| :-- | :-- | :-- | :-- | :-- | :-- |
| T-1 | The operator reads a Secret for them | No role of the operator reaches Secrets ([RBAC](rbac.md)) | `TestNoRoleOfTheOperatorReachesSecrets` (`internal/controller/rbac_exact_test.go`) | None in the operator | Held |
| T-2 | The sync pod sends a Secret of the namespace to a host they choose, or syncs a claim of the namespace to a repository they choose | A Treebind can name only a Secret and a claim of its own namespace. Nothing checks them against the rights of the person who wrote it, and [RBAC](rbac.md#what-the-right-to-create-a-treebind-gives) says so | None for the rights of the person; `internal/controller/statefulset_test.go` holds the limit of the namespace (T-6) | Whoever may create a Treebind may use the Secrets and the claims of its namespace through the sync pod, and has to be trusted with them (F-3). A key that `spec.commit.signing` names signs what that Treebind commits, under the address that it gives | Accepted |
| T-3 | `spec.target.mountPath` puts the claim over a directory of the agent image | A rule of the CRD refuses `/`, a `//` or `.` segment, and a path on or above the directories of the image ([RBAC](rbac.md#what-a-treebind-chooses-for-its-sync-pod)) | `The mountPath of a Treebind` (`internal/controller/mount_path_schema_test.go`) | The list is of the directories of today's image. [ADR 0041](adr/0041-what-the-breaking-release-before-beta-changes-in-the-api.md) removes the field | Held |
| T-4 | A Treebind named so that its sync objects take the name of an existing StatefulSet or Service | The operator changes an object of that name only when the Treebind controls it; otherwise the reconcile fails and `Ready` says `ReconcileFailed` ([RBAC](rbac.md#what-it-can-never-do)) | `Objects of the name of the sync objects that the Treebind did not make` (`internal/controller/foreign_objects_test.go`), `internal/controller/statuskeys_test.go` for the ConfigMap | None known | Held |
| T-5 | `spec.agent` gives the sync pod what a pod author chooses | User 0 is refused; seccomp, no privilege escalation and dropped capabilities stay ([pod security](pod-security.md#the-overrides-of-specagent), [ADR 0044](adr/0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md)) | `internal/controller/agent_overrides_test.go` | Priority, tolerations, labels and annotations are theirs to choose, as [RBAC](rbac.md#what-a-treebind-chooses-for-its-sync-pod) lists | Accepted |
| T-6 | A reference to another namespace | References are names in the Treebind's namespace | `internal/controller/statefulset_test.go` | None known | Held |
| T-7 | A URL with a password, a `file://`, `git://` or `ext::` transport | CRD rules: an address starts with `ssh://` or `https://` in lower case, names a host, holds no password and does not use `http://` ([ADR 0067](adr/0067-the-api-refuses-a-repository-address-with-no-host-or-a-scheme-in-capitals-now.md), [ADR 0069](adr/0069-a-repository-is-never-reached-over-plain-http.md)); `protocol.allow=never` with ssh and https only, `GIT_ALLOW_PROTOCOL` | `internal/controller/treebind_schema_test.go`, `A Treebind stored with a repository address of the scheme http` (`internal/controller/repository_scheme_test.go`), `TestOnlySSHAndHTTPSCanBeUsed` (`internal/agent/git/transport_test.go`) | A Treebind with an `http://` address that was stored before the rule stays in the API, and never syncs: `Ready` says `UnsupportedRepositoryScheme` | Held |

### Another pod of the cluster (4)

| ID | Threat | What stops it | Test that holds it | What is left | Status |
| :-- | :-- | :-- | :-- | :-- | :-- |
| P-1 | Reads the report of an agent: paths, host names, error text | A token of the operator, for the audience of that Treebind, checked without a call to the API server; the same answer for every refusal | `TestHandlerRefusesCallersItDoesNotAccept` (`internal/agent/status/status_test.go`), `TestVerifyRefusesTokensThatAreNotWhatTheyClaim` (`internal/agent/auth/auth_test.go`) | A pod that receives the operator's call, by labels that match the Service, can replay its token to that one agent only | Held |
| P-2 | Floods the status endpoint | Header and body limits, timeouts, a cap on requests in flight, a limit on reads of the key file | `TestHandlerTurnsAwayRequestsBeyondTheCap` (`internal/agent/status/status_test.go`), `internal/agent/auth/auth_test.go` | None known | Held |
| P-3 | Reads or floods the operator's metrics | `metrics.secure`: TokenReview and SubjectAccessReview for `/metrics`, by the filter of controller-runtime | `The metrics endpoint with the authentication of the operator` (`internal/controller/metrics_auth_test.go`): no token and a bad token give `401`, a token without the right gives `403` | A pod that reaches the port can still make the operator review tokens. The chart's `networkPolicy.enabled` limits who reaches the port, and is off by default | Partly held |

### The network and the Git host (5)

| ID | Threat | What stops it | Test that holds it | What is left | Status |
| :-- | :-- | :-- | :-- | :-- | :-- |
| N-1 | A host that is not the one in `known_hosts` | `StrictHostKeyChecking=yes`, no other known hosts file, no update of the file, `-F /dev/null` ([host keys](host-keys.md), [ADR 0005](adr/0005-ssh-repositories-require-known-hosts.md), [ADR 0056](adr/0056-the-agent-says-that-ssh-refused-a-host-key-and-whether-the-key-changed-or-the-host-is-unknown.md)) | `TestARealSSHAgainstKnownHosts`, `TestARealSSHTrustsOnlyWhatKnownHostsVouchesFor` (`internal/agent/git/hostkey_sshd_test.go`) | The person who writes the ConfigMap decides what is trusted | Held |
| N-2 | A certificate that does not match, or a configuration that turns the check off | `http.sslVerify=true` on every command; the certificate authorities are the image's, or those of the ConfigMap that the Treebind names | `TestACertificateThatIsNotTrustedGetsNoRequest` (`internal/agent/git/token_test.go`), `TestHTTPSSettingsOfARepositoryConfigDoNotApply` (`internal/agent/git/transport_test.go`) | Whoever writes that ConfigMap decides which server is trusted under the host's name, as with `known_hosts` ([ADR 0071](adr/0071-a-treebind-names-the-certificate-authorities-of-its-git-host.md)) | Held |
| N-3 | A redirect to another host gets the token | The credential helper answers only for the origin of the URL, and redirects are followed for the first request only | `TestTheTokenIsOnlyGivenToTheHostOfTheRepository` (`internal/agent/git/token_test.go`) | None known | Held |
| N-4 | A host that is slow or stops answering | ssh keep-alives, Git timeouts, a probe of the host ([ADR 0058](adr/0058-the-agent-probes-the-git-host-after-a-call-that-got-no-answer-and-says-why-in-a-condition-of-its-own.md)) | `internal/agent/git/deadline_test.go` | None known | Held |
| N-5 | The credential is seen where the cluster shows things | The token is read by the helper at each question; the key is a file for ssh; neither is in an argument, the environment, a file of the claim, a log, a status or an event ([credentials](credentials.md#what-the-agent-does-with-it)) | `TestATokenFetchesAndPushesOverHTTPSAndIsInNothingThatGitWrites` (`internal/agent/git/token_test.go`) | Checked once on kind for this review (logs, objects, events, pod specs, volumes); not a test | Held |
| N-6 | A proxy that is not the Treebind's, or one that reads the token | Git is given one proxy, the Treebind's, by `-c http.proxy`, and no proxy variable of the agent or setting of the repository config reaches it; the proxy is sent `CONNECT host:port` and nothing else, so TLS runs through it to the host | `TestGitReachesTheHostThroughTheProxyWithAConnectOnly`, `TestAProxyThatTheEnvironmentOrTheRepositoryNamesIsNeverUsed` (`internal/agent/git/proxy_test.go`) | A proxy whose authority is put in `caBundleConfigMapRef` reads the token, as the writer of that ConfigMap already decides which server is trusted ([ADR 0072](adr/0072-a-treebind-names-the-https-proxy-of-its-git-host.md)) | Held |

### The supply chain (6)

| ID | Threat | What stops it | Test that holds it | What is left | Status |
| :-- | :-- | :-- | :-- | :-- | :-- |
| S-1 | A workflow runs code of a pull request with a token that can write | `pull_request` only, never `pull_request_target`; `contents: read` by default; every run waits for the owner's approval; untrusted text reaches `run:` only through the environment | The workflows themselves | The settings of the repository and its environments are not in the repository and were not seen | Held |
| S-2 | An action is replaced under its tag | Every action is pinned by its commit; Dependabot proposes updates | The workflows themselves | None known | Held |
| S-3 | A release image that is not the one built | ko builds, keyless signatures of every digest, SBOMs, `install.yaml` with digests ([releasing](releasing.md)) | `hack/build-installer.sh` reads the output back | The chart's default is a tag, which can be moved; the page says to pin a digest | Partly held |
| S-4 | A base image that changes | Both base images are pinned by digest; the agent's base is checked for Chainguard's signature and watched daily ([ADR 0010](adr/0010-the-agent-image-is-built-on-chainguards-git-image.md)) | `hack/verify-agent-base.sh` | The `Dockerfile` of `make docker-build` names unpinned images; releases do not use it | Held |
| S-5 | A Go module with a known vulnerability | `govulncheck` in CI and Dependabot | CI | None known | Held |

## Findings

The review found six. Five were fixed in pull requests, without issues, before this page was published. One was settled as
the behaviour that [RBAC](rbac.md#what-the-right-to-create-a-treebind-gives) describes.

| ID | Severity | Party | What | Result | Row |
| :-- | :-- | :-- | :-- | :-- | :-- |
| F-1 | High | 3 | A Treebind took over a StatefulSet or a Service named `<name>-sync` that it did not make | Fixed (#349) | T-4 |
| F-2 | Critical | 3 | `spec.target.mountPath` could put the claim over the agent's programs, Git or the certificate authorities | Fixed (#350) | T-3 |
| F-3 | Critical | 3 | The references of a Treebind are not checked against the rights of its author: any Secret of the namespace can be sent to a host they choose, and any claim of the namespace synced to or from a repository they choose | Accepted as designed: creating a Treebind is the right to use the Secrets and the claims of its namespace, and RBAC says so (#300, #386). Nothing ships to check it | T-2 |
| F-4 | High | 1 | A pull wrote back a file that the application had removed, and replaced a link that it had put in place of a directory | Fixed (#351) | A-7 |
| F-5 | Low | 4 | A bad token at the metrics endpoint gave `500` and an `ERROR` log with a stack trace for each request | Fixed (#398) | P-3 |
| F-6 | Low | 1 | Four checks of a synced file followed a link in a directory on the way | Fixed (#397) | A-2 |

Decided after it, and covered in the rows above: #88 (the signatures of the pulled commits are checked when the Treebind asks
for it, R-8), #268 (plain `http://` is refused, T-7), #293 (no review from another account is
required to merge, [governance](../GOVERNANCE.md#while-there-is-one-maintainer)), and #297 and #300 (Treebinds in the built-in
roles and the use of deploy keys, [RBAC](rbac.md)).

## What the review did not cover

- **Network policies on a plugin other than kindnet**, and service meshes: the pages for them were not tried again.
- **Helm**: the chart was read and its tests run; it was not installed for this review.
- **A real cloud, another version of Kubernetes than 1.37, a FUSE or object store, NFS**: the review used envtest and kind.
- **The settings of the repository on its host**: rulesets, environments, who may approve. They are not in the repository.
- **The content of the base images** beyond the versions of Git and OpenSSH, and the rules of gitleaks themselves.
- **A token sent over https on kind**: the image trusts only public authorities, so no in-cluster host could ask for it.
  The tests of `internal/agent/git/token_test.go` send it to a local host with an authority of their own.
- **A demonstration of F-2 in a running pod**: the evidence was the rule, the pod spec and the image, and the fix is a rule of
  the API; no planted file was run.
