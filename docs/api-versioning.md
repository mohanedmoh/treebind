# API versioning and deprecation

Treebind's releases are beta, and its API is not: it is `v1alpha1`, under the placeholder group `treebind.example.org`, and
may still break. Compatibility is promised from `v1beta1` on.

## What is covered

- The `Treebind` resource: fields, allowed values, validation, defaults, immutability and name rules
  ([API reference](api-reference.md)).
- Condition types, statuses and reasons, which reasons make `Ready` `False` ([status](agent-status.md)), and the
  outcomes and reasons of the checks in the sync agent's report.
- The names and labels of the [`treebind_*` metrics](metrics-and-events.md#metrics).
- The sync pod's `app.kubernetes.io/` labels `name`, `component`, `instance` and `managed-by`.

Not covered: messages, logs, chart values, the operator's flags and environment variables, other labels and
annotations that it writes, events that are not about a condition, the Go packages, and the format of the agent's
report, which has its own version ([ADR 0011](adr/0011-the-agent-status-endpoint.md)). How the sync behaves is not
covered either: a release may stop a sync, or leave a file out of it, where going on could lose data or publish a
secret, and its notes say so.

## Stages

| Stage | What may change | How you are told |
| :-- | :-- | :-- |
| `v1alpha1`, today | Anything, except that a patch release has fixes only ([versions](releasing.md#versions-and-tags)) | No notice ahead. The release notes say what breaks and what to do |
| One breaking release, before `v1beta1` ([ADR 0041](adr/0041-what-the-breaking-release-before-beta-changes-in-the-api.md)) | The API group, and the removals and stricter rules planned with it | The release notes. You create your Treebinds again; the claims keep their data |
| `v1beta1`, then `v1` | Compatible changes only | [Deprecation](#deprecation-and-removal) |

The first release that serves `v1beta1` serves it beside `v1alpha1`, with the same schema and conversion `None`, so you
create nothing again. Change `apiVersion` in your manifests before `v1alpha1` goes. A later version with another schema
needs a conversion plan in an ADR first.

## Compatible changes

These may come within a version:

- A new optional field that changes nothing for a Treebind without it, such as `spec.agent.seLinuxOptions`.
- A looser rule, such as a higher limit.
- A new enum value, such as another way to resolve a conflict in `spec.sync.conflictPolicy`.
- A new condition type, such as `VolumeReady`, or a new metric.
- A new reason, also one that takes cases from a more general one, as `HostKeyMismatch` did from `FetchFailed`. The
  release notes name both, and say if `Ready` now turns `False` for the case.

So expect values you do not know: find a condition by its type, decide on its status, and do not fail on an unknown
reason or enum value.

Not compatible: removing or renaming something, requiring a field, a stricter rule, a new immutability, and a changed
default or meaning. One exception: a new rule may refuse a value that could never have worked, such as a repository URL
that starts with `SSH://`, which Git refuses. Thanks to
[validation ratcheting](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#validation-ratcheting),
a stored Treebind with that value can still be updated while the value stays, and a new one is refused. The rule goes on
the field itself and has to be one that ratcheting covers.

A security problem with no compatible fix may break any rule on this page. The release notes say why.

## Deprecation and removal

From `v1beta1` on, removal takes a new API version, as in rule 1 of the
[Kubernetes deprecation policy](https://kubernetes.io/docs/reference/deprecation-policy/). What is deprecated keeps
working as long as a version that had it is served.

The release notes announce it and say what to use instead. A deprecated field's description starts with `Deprecated:`,
the page that lists a reason, metric or label says it, and a deprecated version is marked in the CRD, so `kubectl` warns
whoever uses it.

A deprecated version stays served for at least **2 minor releases and 6 months** (`v1beta1`, and `v1alpha1`, which the
first release that serves `v1beta1` deprecates), or **4 minor releases and 12 months** (`v1`). Both must pass, counted
from the release that deprecates it. Patches and further pre-releases of one minor version do not count. A version is
removed only after the stored objects are rewritten in a newer one.

## Upgrades

The CRD is upgraded with the operator. `helm upgrade` applies it, as it is a template of the chart (with
`crd.enabled=false` that is yours to do), and `install.yaml` and `config/default` contain it.

[The upgrade test](development.md#the-upgrade) upgrades the newest release to the new code with `helm upgrade` on kind,
with one Treebind that syncs both ways and seven that only pull. It checks, among other things, that none is recreated,
the spec of the first keeps every field, the CRD serves every stored version, no file is lost and the sync goes on. CI
runs it when code changes, and nightly on each [supported Kubernetes version](kubernetes-support.md).

Not tested: upgrading from an older release than the newest, upgrading with `install.yaml` or kustomize, and the fields
that the test does not set. Read the notes of every release that you skip. Going back to an older release, also with
`helm rollback`, is not tested and not supported.
