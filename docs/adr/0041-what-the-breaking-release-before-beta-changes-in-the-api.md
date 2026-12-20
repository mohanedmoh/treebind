# 0041. What the breaking release before beta changes in the API

- Status: accepted
- Date: 2026-11-27
- Issue: #305
- Supersedes: the part of [ADR 0003](0003-reserved-placement-and-agent-fields.md) that accepts `placement.mode: sidecar`
- Superseded in part by: [0084](0084-the-agent-runs-in-the-pods-of-an-application-that-asks-for-it-with-a-label.md), which keeps `sidecar` in
  `spec.placement.mode`, now that it works
- Extended by: [0046](0046-the-sync-pod-runs-beside-the-application-on-a-claim-that-one-node-mounts.md), which adds
  `spec.placement.appSelector` as decided below
- Extended by: [0049](0049-the-agent-gives-an-https-token-through-a-credential-helper-and-reports-authentication-failed.md), which adds `spec.repository.auth.tokenSecretRef` as
  decided below
- Extended by: [0067](0067-the-api-refuses-a-repository-address-with-no-host-or-a-scheme-in-capitals-now.md), which puts the
  rule for a repository URL (#298) into the API before the breaking release
- Extended by: [0069](0069-a-repository-is-never-reached-over-plain-http.md), which decides that plain `http://` is never
  allowed and refuses it in the API now

## Context

The API group `treebind.example.org` is a placeholder (ADR 0001, #15). Changing it changes the `apiVersion` of every
Treebind, so every user creates their objects again, once. That release is the one chance to make a change that an
existing object could not live with.

Most of what is planned does not need that chance. An optional field, a new value of an enum or a looser rule breaks no
object and can be added in any later release. What cannot be added later without breaking someone is a rule that
refuses what is accepted today, a field or a value that is taken away, and a new immutability.

## Decision

### The group and the version

- The group is a domain that the owner registers. The domain is not chosen yet (#15), and a record of its own will name it.
  The annotation `treebind.example.org/template-hash` moves with it.
- The first release under the new group serves `v1alpha1`. The first beta adds `v1beta1` with the same schema, served
  beside `v1alpha1` with the conversion strategy `None`, and stores `v1beta1`. Nobody creates an object again for that,
  because `None` only changes `apiVersion`.

### Changes that go into the breaking release

| Change | Why now |
| :-- | :-- |
| `spec.placement.mode` loses the value `sidecar`; `standalone` stays | Sidecar placement (#63, #114) comes after beta. A beta should not accept a value that does nothing, and the value can be added back when it works. This reverses ADR 0003 for this value |
| `spec.target.mountPath` is removed | It sets where the claim is mounted inside the sync container, which no user of the volume sees, and changing it on a Treebind that has a checkout breaks the checkout, because the Git directory holds the path |
| `spec.sync.interval` is at least 5 s (1 s today, ADR 0002) | Every pull asks the Git host. One Treebind at 1 s asks 3600 times an hour. The end-to-end tests and the chart test already use 5 s |
| `commit` is refused with `direction: pull` (#299) | It is ignored today |
| A repository URL needs a host, and its scheme in lower case followed by `//` (#298) | `ssh:/h/x.git`, `ssh:///x.git`, `SSH://...` and `HTTPS://...` are accepted and can never work: Git refuses a transport in capitals. The agent has the same rule, as it has for the interval. The API got this rule before the breaking release, and the agent gets it with it; some of these addresses do work ([ADR 0067](0067-the-api-refuses-a-repository-address-with-no-host-or-a-scheme-in-capitals-now.md)) |

`spec.sync.settleTime` stays at 1 s or more: it only decides when the agent looks at its own volume.

### What stays as it is

- **`spec.repository.url`, `branch` and `path` can still be changed.** ADR 0002 keeps them mutable "because the agent can
  re-sync", which is not how it works now: the agent refuses another branch (`RepositoryMismatch`), another directory
  (`PathMismatch`) and a repository with no history in common. A new address of the same repository is followed. The
  decision stands for another reason: the agent protects the volume, moving a repository to another host works, and the
  way out that the messages give, to set the field back, needs a field that can be set.
- Only `spec.target.claimName` and `subPath` are immutable (ADR 0002).
- **The fields of `spec.agent` stay** (ADR 0003). They are implemented before beta (#96, #83), and `SpecSupported`
  goes on saying what is not.
- Condition types and reasons stay (ADR 0004). The list is read once as a whole before the first beta.
- The cap of 56 characters on the name, and the rules for names, branches, paths and patterns, stay.

### Added later, with the shape decided now

- `spec.placement.appSelector`, a label selector for the pods of the application, for the pod affinity of a
  ReadWriteOnce claim, never `nodeName` (#97).
- `spec.repository.auth.tokenSecretRef`, a key of a Secret that holds an HTTPS token (#58). It is not set together with
  `sshKeySecretRef`, and only with an `https://` address.

### Plain `http://`

This is #268 and is not decided here. It has to be decided before the breaking release. Allowing it later, with an
opt-in, adds a field. Deciding that it is never allowed means refusing `http://` in the schema, which belongs in the
breaking release. Until then the API accepts the address and the operator refuses it in `Ready` (ADR 0039).

## Consequences

- Users move once: delete the Treebinds, install the new release, create them again. The claims keep their data and the
  checkout is reopened (#295 writes and tests the steps). An agent of the old group and one of the new cannot both write
  a volume, because of the writer lock.
- A Treebind that set a `mountPath` other than `/work` needs one more step. Its Git directory holds the old path in
  `core.worktree`, and the agent refuses it with `GitDirUnsafe` until that setting of `.treebind/git/config` names the
  path of the synced directory under `/work`. A test of the checkout holds both.
- A manifest that sets `sidecar`, an interval under 5 s, or `commit` on a pull Treebind is refused after the move.
  `mountPath` is then a field that the API does not know: `kubectl` refuses it, and a client that does not ask for strict
  field validation gets a warning and has the field dropped. The migration steps list each.
- Serving two versions later means that removing `v1alpha1` needs the stored objects rewritten first.
- The versioning and deprecation policy (#69) says what may change from here on.
- The changes of the table are not released before the group changes, so that users are broken once and not twice.
