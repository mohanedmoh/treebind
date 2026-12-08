# 0068. API compatibility is promised from v1beta1, and removal takes a new version

- Status: accepted
- Date: 2026-12-08
- Issue: #69

## Context

Changes within an API version are to stay compatible, and deprecations are to follow a written policy (#69). The API is
`v1alpha1` under a placeholder group, one breaking release is planned before beta
([ADR 0041](0041-what-the-breaking-release-before-beta-changes-in-the-api.md)), and the project has one maintainer.

## Decision

[API versioning and deprecation](../api-versioning.md) is the policy. What it chooses:

- Compatibility is promised from `v1beta1` on. `v1alpha1` may break without notice ahead, but not in a patch release.
- From `v1beta1` on, removal takes a new API version. A deprecated version stays served for at least 2 minor releases and 6
  months, and `v1` for at least 4 minor releases and 12 months.
- Condition reasons, metric names and the labels of the sync pod are covered with the resource. Chart values, flags,
  environment variables, messages and logs are not.
- A rule may become stricter within a version only to refuse a value that could never have worked.
- A release may stop a sync, or leave a file out, where going on could lose data or publish a secret, and a security problem
  with no compatible fix may break any rule. The release notes say why.
- Downgrades are not supported.

## Consequences

- A user of a beta can rely on the resource, the reasons and the metrics, and not on the settings of the chart.
- Old versions are carried for a shorter time than in the
  [Kubernetes deprecation policy](https://kubernetes.io/docs/reference/deprecation-policy/), which one maintainer can keep.
- Nothing tests that a deprecation is announced or kept for its time. It is checked in review and at a release.
