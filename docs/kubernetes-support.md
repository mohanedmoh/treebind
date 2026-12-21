# Kubernetes support

Treebind supports a window of three minor versions of Kubernetes, today 1.35,
1.36 and 1.37. The end of life in the table is the day on which Kubernetes itself
ends support for a version
([Kubernetes release and end-of-life dates](https://endoflife.date/kubernetes)).

| Version | Status | How it is tested |
| :-- | :-- | :-- |
| 1.37 | Supported, end of life 28 October 2027 | [On every change of the code](#on-every-change-of-the-code) and [nightly](#nightly) |
| 1.36 | Supported, end of life 28 June 2027 | [Nightly](#nightly) |
| 1.35 | Supported, end of life 28 February 2027 | [Nightly](#nightly) |

The tests on a cluster run on kind, with one node image for each version, pinned
by digest in the workflows. That image can be an older patch release than the
newest one.

Helm accepts the chart on Kubernetes 1.35 or later (`kubeVersion` in
[`Chart.yaml`](https://github.com/mohanedmoh/treebind/blob/main/charts/treebind/Chart.yaml)), and so also on a version newer
than those in the table, which no workflow tests.

## On every change of the code

[`ci.yml`](https://github.com/mohanedmoh/treebind/blob/main/.github/workflows/ci.yml) runs these on 1.37, for a pull request
that changes code and for each push to `main`:

- The end-to-end suite, on amd64 and on arm64.
- The specs that cause a failure on purpose, and the specs that need three nodes.
- The install of the Helm chart, the upgrade from the newest release, and the
  quickstart with its worked examples.
- The storage conformance suite, on local-path and on NFS.

A pull request that changes only documentation skips them, except that a change
to the quickstart or to an example runs the quickstart. Every pull request also
runs the reconciler tests against a 1.37 API server, with no cluster. A release
tag runs those tests and the end-to-end suite again, on both architectures,
before anything is published.

## Nightly

[`nightly.yml`](https://github.com/mohanedmoh/treebind/blob/main/.github/workflows/nightly.yml) runs these on each of 1.35, 1.36
and 1.37, once a day on `main`, and can be started by hand from the Actions tab:

- The end-to-end suite, on amd64 and on arm64.
- The specs that cause a failure on purpose.
- The install of the Helm chart, the upgrade from the newest release, and the
  quickstart with its worked examples.

The specs that need three nodes, the storage conformance suite and the reconciler
tests do not run on 1.35 or 1.36. Apart from the end-to-end suite on arm64, every
test on a cluster runs on amd64.

## How the window moves

The window moves when its oldest version leaves support. A newer release of
Kubernetes does not move it before that. The oldest version is then removed from
the table, the next one is added, and the node images in the workflows are
updated: those in `nightly.yml`, and the default in
[`e2e.yml`](https://github.com/mohanedmoh/treebind/blob/main/.github/workflows/e2e.yml), which every change of the code is
tested on.
