<div align="center">

# Treebind

**Keep a Git repository and a Kubernetes volume in sync, in both directions.**

Declare a `Treebind`. It pulls changes from Git, commits what your application writes, and pushes it back.

[![CI](https://github.com/treebind/treebind/actions/workflows/ci.yml/badge.svg)](https://github.com/treebind/treebind/actions/workflows/ci.yml)
[![CodeQL](https://github.com/treebind/treebind/actions/workflows/codeql.yml/badge.svg)](https://github.com/treebind/treebind/actions/workflows/codeql.yml)
[![Release](https://img.shields.io/github/v/release/treebind/treebind?include_prereleases&label=release)](https://github.com/treebind/treebind/releases)
[![License](https://img.shields.io/github/license/treebind/treebind)](LICENSE)
[![Artifact Hub](https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/treebind)](https://artifacthub.io/packages/helm/treebind/treebind)

[Quickstart](docs/quickstart.md) · [Docs site](https://treebind.github.io/treebind/) · [Examples](#examples) · [Documentation](#documentation) · [Discussions](https://github.com/treebind/treebind/discussions)

⭐ **If Treebind is useful to you, [star it on GitHub](https://github.com/treebind/treebind).** It helps other people find it.

</div>

<p align="center">
  <img src="docs/images/demo.gif" alt="Treebind demo: a file written in a pod becomes a commit in Git, and a commit pushed to Git appears in the pod" width="860">
</p>
<p align="center">
  <sub>Recorded on a local kind cluster with <code>interval: 2s</code> and <code>settleTime: 1s</code>. The defaults are 30s and 5s. Re-record it with <code>hack/demo.sh</code>.</sub>
</p>

## Why Treebind

Many applications keep their state as plain files: dashboards, workflow definitions, site content, settings. People edit them in the application's own UI, so the edits have no history, no review and no rollback. GitOps tools deploy your manifests, but they do not follow the files an application writes while it runs.

Treebind puts such a directory under Git, **in both directions**:

- A user saves a dashboard in the application, and Treebind commits and pushes it.
- Someone merges a change in Git, and Treebind writes it into the application's directory.

Not every directory needs this: see [when to use Treebind, and when not to](docs/when-to-use.md).

## How it works

<p align="center">
  <img src="docs/images/how-it-works.svg" alt="How Treebind works: a Git repository and your application share a PVC through a sync agent. The agent pulls changes into the volume, and commits and pushes the application's edits. The operator creates the sync pod and writes Ready, Synced and Conflict on the Treebind resource." width="860">
</p>

| When... | Treebind... |
| :-- | :-- |
| the application writes a file | waits until the file has been quiet for `settleTime` (5s by default), commits it as one author, and pushes it as a fast-forward |
| someone pushes to the branch | pulls at every `interval` (30s by default) and writes the change into the directory, never over an edit that is not committed yet |
| both sides changed the same file | applies your `conflictPolicy`: `followRemote` (Git wins, your commits are kept in a ref) or `followLocal` (the application wins, in a merge commit that keeps Git's version in the history) |
| it cannot decide safely | stops, says why in `kubectl describe` (`Synced`, `Conflict`), and waits for you |

## Features

- **Two-way, or pull-only.** `bidirectional` commits and pushes the application's edits. `pull` is a read-only mirror of the repository.
- **Safe by default.** It never force-pushes the branch that it follows and never writes over an uncommitted local edit. It refuses an update that would remove more than 100 files at once ([deletion guard](docs/deletion-guard.md)), it never commits files named like secrets, such as `.env` and private keys, and it leaves out of its commits a file that holds what looks like a new token or private key ([secret scan](docs/local-changes.md#it-leaves-out-a-file-that-holds-a-new-secret)). It refuses storage that cannot hold a checkout, such as an object store mounted as a file system ([storage that is refused](docs/storage-support.md#storage-that-is-refused)).
- **Breaks echo loops.** `commit.maxPerHour` (60 by default) stops an application and a repository that answer each other from committing for ever ([echo loops](docs/echo-loops.md)).
- **Syncs exactly what you mean.** `repository.path` syncs one directory of a monorepo, and `paths.include` / `paths.exclude` take `.gitignore` patterns.
- **Observable.** `kubectl get treebind` shows `Ready`, `Synced` and `Conflict`, and says in a line what is wrong. Changes of `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed`, `HookFailed` and `VolumeReady` are also events and Prometheus metrics, with alert expressions in the [docs](docs/metrics-and-events.md).
- **Measured on your storage.** The [conformance suite](docs/conformance.md) runs the sync guarantees against a storage class in your cluster, and the [storage matrix](docs/storage-support.md) lists a class as supported only after it passed.
- **Locked down.** Two operator replicas with leader election. Pods run under the `restricted` Pod Security level. The operator never reads a Secret and can be limited to the namespaces you name ([RBAC](docs/rbac.md)). The chart and images are signed, with SBOMs, for amd64 and arm64.

## See it work

A Treebind is one small manifest. This one keeps a claim the same as a public repository, and has every field that you must give:

```yaml
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: site, namespace: web}
spec:
  repository:
    url: https://github.com/acme/site.git   # change: the address of your repository
  target:
    claimName: site-content                 # change: an existing PersistentVolumeClaim
  sync:
    direction: pull
```

To bring the application's edits back to Git, it syncs in both directions and needs a credential that may push:

```yaml
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: dashboards, namespace: monitoring}
spec:
  repository:
    url: https://github.com/acme/dashboards.git         # change: the address of your repository
    auth:
      tokenSecretRef: {name: git-token, key: token}     # change: your Secret with a token that may push
  target:
    claimName: app-data                                 # change: an existing PersistentVolumeClaim
    subPath: dashboards                                 # change: the directory of the claim that is synced
  sync:
    direction: bidirectional
    conflictPolicy: followLocal                         # the application wins when both sides changed a file
  agent:
    fsGroup: 65532                                      # change: the fsGroup of your application's pod, so that both can write
```

A deploy key over ssh and a GitHub App work too: see [credentials](docs/credentials.md).

Write a file the way your application would:

```sh
kubectl -n demo exec app -- sh -c 'echo "Written by the application" > /data/from-the-app.txt'
```

A few seconds later it is a commit on the branch. This is the log on the quickstart's Git server:

```
d3de362 treebind-bot: treebind: sync from-the-app.txt
a8b732d Developer: First commit
```

Push a commit from Git, and the file appears in the application's directory within the interval. The [quickstart](docs/quickstart.md) runs the whole loop on a local kind cluster, with a Git server inside the cluster, in about ten minutes. CI runs every command on that page on a kind cluster.

## Install

You need Kubernetes 1.35 or later, [Helm](https://helm.sh), an existing PVC, and a Git repository. To push to it, you need a token, an ssh deploy key or a GitHub App for it.

```sh
helm install treebind oci://ghcr.io/treebind/charts/treebind --version 0.1.0-beta.2 \
  --namespace treebind-system --create-namespace --wait
```

Each release also publishes an `install.yaml` for `kubectl apply`, and signs the chart and the images ([how to verify a release](docs/releasing.md#verify-a-release)). The [chart README](charts/treebind/README.md) lists what it installs and its values.

## Examples

Each example is a complete, tested walk-through that starts where the quickstart ends.

| Use case | What it shows |
| :-- | :-- |
| [Dashboards edited in the application](docs/examples/dashboards-edited-in-the-application.md) | Both directions, the author and message of the commits, and a dashboard changed in the application and in Git at the same time |
| [A static site that Git deploys and nginx serves](docs/examples/a-static-site-served-by-nginx.md) | `direction: pull`, a read-only mount, and a push that is live within the interval |
| [One directory of a monorepo](docs/examples/one-directory-of-a-monorepo.md) | `repository.path`, commits that change only that directory, and `paths.exclude` |

Each recipe sets up an application that you may run, and is tested the same way.

| Recipe | What it shows |
| :-- | :-- |
| [Prometheus rules from Git](docs/recipes/prometheus-rules.md) | [The call after a pull](docs/reload-hook.md): a pushed rule is live with no restart, and a broken one is reported while the old rules run on |
| [Node-RED flows](docs/recipes/node-red.md) | Both directions: a deploy in the editor is a commit, a push changes the running flow, and the credentials stay on the volume |
| [n8n workflows](docs/recipes/n8n.md) | An application that keeps its data in a database, with [the bridge](docs/bridge.md): a workflow that is published is a commit, and a push is live with no restart |
| [Home Assistant automations](docs/recipes/home-assistant.md) | An application that has its files already: they fill an empty repository, an automation made in the UI is a commit, and a push is live with no restart |
| [The files of two clusters](docs/recipes/two-clusters.md) | A Treebind in each cluster and one branch: a file that is written in one is in the other, and both agree after a conflict |

## Status and limitations

Treebind is beta, and its releases are pre-releases. Keep your own backups of what is on a claim, and read this before you use it with anything that matters.

- **The API will change once more.** It is `v1alpha1`, and the group `treebind.example.org` is a placeholder ([#15](https://github.com/treebind/treebind/issues/15)). When the group changes you will create every Treebind again; the claims keep their data. Until then a release upgrades in place and keeps your Treebinds, which the upgrade test checks on every change ([API versioning](docs/api-versioning.md)).
- **Tested on kind.** Most end-to-end tests run on kind clusters of one node with `local-path` storage; those of where the sync pod runs, of a drain and of an application that moves run on three nodes, with volumes that every node mounts. Every change of the code also runs the conformance suite against NFS on three nodes. `v0.0.1-alpha.5` was also tried by hand on a cluster of two nodes, with local and NFS volumes. **Four setups are listed as supported** ([storage support](docs/storage-support.md)): on kind, `local-path` on one node and NFS from the server of the Linux kernel on three; on Amazon EKS, EBS and EFS, each from one run of the conformance suite. Against a real Git host it was tried by hand on GitHub, over ssh and with a token, and nowhere else ([#291](https://github.com/treebind/treebind/issues/291), [#412](https://github.com/treebind/treebind/issues/412)).
- **Placement next to the application is opt-in.** With a `ReadWriteOnce` claim on several nodes, set [`spec.placement.appSelector`](docs/storage-support.md#access-modes-and-where-the-sync-pod-runs), or the scheduler can put the two on different nodes. When the application moves to another node, the operator replaces the sync pod beside it, after 30 seconds and at most once in 2 minutes ([when the application moves](docs/storage-support.md#when-the-application-moves)); a Deployment needs `strategy: type: Recreate` to move such a claim at all.
- **The agent in your own pods is opt-in, and new.** With `spec.placement.mode: sidecar` a webhook of the operator puts the agent into the pods of an application, for a claim of `ReadWriteOncePod` or for a Job ([the sidecar](docs/sidecar.md)). The webhook is off by default, a pod made while it is down has no agent, and none of it has been tried on a cloud.
- **One sync pod, and a lost node needs a person.** A drain moves the sync pod within seconds on a `ReadWriteMany` claim; a disk that one node attaches has to move first, and on a local volume the sync waits until the node is uncordoned. When a node is lost, Kubernetes does not replace the sync pod until the node is back, its Node is deleted, as a cloud does for a machine that is gone, or someone confirms that it is down and gives it the out-of-service taint, and the new agent then waits 30 seconds for the writer lock ([a drained or lost node](docs/node-loss-and-drain.md)).
- **Credentials are an ssh key, or a token over https** ([credentials](docs/credentials.md)). For a host that needs a particular user name with its token, such as a GitLab deploy token or Bitbucket Cloud, `spec.repository.auth.username` comes with the release after `v0.1.0-beta.2`. The agent polls at its interval; with `spec.repository.webhook` and the receiver of the operator switched on, a push of GitHub, GitLab or Gitea makes it pull within seconds, and the poll stays as the fallback ([the webhook](docs/webhook.md); new in `v0.1.0-beta.1`, and not tried against a real Git host).
- **Some fields are accepted and ignored.** `spec.agent.resources.claims` is not built yet, and the condition `SpecSupported` says so.

## Documentation

The same pages are a [site with a menu and search](https://treebind.github.io/treebind/). It follows the `main` branch, so it can describe what is not released yet.

| Topic | Page |
| :-- | :-- |
| Get started | [Quickstart](docs/quickstart.md) · [Credentials](docs/credentials.md) · [Reaching a Git host: your own authority, a proxy, port 443](docs/restricted-networks.md) · [Examples](#examples) |
| Writing a Treebind | [API reference](docs/api-reference.md): every field, with its type, default and validation · [API versioning and deprecation](docs/api-versioning.md): what may change, and how you are told |
| How the sync behaves | [Pulling](docs/pull.md) · [Pulling at once: the webhook of the Git host](docs/webhook.md) · [Local changes and commits](docs/local-changes.md) · [The agent in your pods](docs/sidecar.md) · [Pull requests](docs/pull-requests.md) · [Conflicts](docs/conflicts.md) · [Deletion guard](docs/deletion-guard.md) · [Echo loops](docs/echo-loops.md) |
| When something is wrong | [Recovering from a conflict or a rejected push](docs/recovering-from-a-conflict-or-a-rejected-push.md) · [Reading the agent's status](docs/agent-status.md) · [Pausing the sync to work on the volume](docs/suspend.md) · [A drained or lost node](docs/node-loss-and-drain.md) · [Host keys and their rotation](docs/host-keys.md) · [Network policies and service meshes](docs/network-policies.md) |
| Running it | [Operator replicas](docs/operator-replicas.md) · [RBAC](docs/rbac.md) · [Pod Security and file ownership](docs/pod-security.md) · [Metrics and events](docs/metrics-and-events.md) · [Deleting a Treebind](docs/deleting-a-treebind.md) · [Kubernetes versions](docs/kubernetes-support.md) · [Storage support](docs/storage-support.md) · [Footprint](docs/footprint.md) · [Threat model](docs/threat-model.md) · [Trying it on EKS, AKS or GKE](docs/cloud-smoke-test.md) |
| Design decisions | [Architecture decision records](docs/adr/README.md) |

## Contributing

Contributions are welcome, and you do not need to know Kubernetes internals to start. Issues labelled [`good first issue`](https://github.com/treebind/treebind/labels/good%20first%20issue) are self-contained, with named files and an acceptance test. A maintainer gives a first response within three working days.

- Start with [CONTRIBUTING.md](CONTRIBUTING.md). Commits are signed off (`git commit -s`), and [docs/development.md](docs/development.md) gets you a working setup.
- Ask questions and share ideas in [Discussions](https://github.com/treebind/treebind/discussions).
- **Storage reports wanted.** The [storage support matrix](docs/storage-support.md) fills in from what people report: [run the conformance suite on your cluster](docs/conformance.md#on-your-own-cluster). The maintainers have run it on EKS once, and not on AKS or GKE: [the cloud guides](docs/cloud-smoke-test.md) say what to try and how to report it.
- Decisions are made as described in [GOVERNANCE.md](GOVERNANCE.md). Report security problems privately, as [SECURITY.md](SECURITY.md) describes.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
