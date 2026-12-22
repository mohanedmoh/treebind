# Treebind

Treebind keeps a Git repository and the files of an application in sync through a shared
PersistentVolumeClaim. This chart installs the operator that runs one sync agent for each `Treebind`.

The documentation is at [github.com/treebind/treebind](https://github.com/treebind/treebind). The conditions that a
`Treebind` reports, and what to do when one is not `True`, are in
[agent-status.md](https://github.com/treebind/treebind/blob/main/docs/agent-status.md) and
[recovering-from-a-conflict-or-a-rejected-push.md](https://github.com/treebind/treebind/blob/main/docs/recovering-from-a-conflict-or-a-rejected-push.md).

## Install

The chart and both images are published by a release, and signed. Install a release with its version (the chart version has
no leading `v`, the images have):

```sh
helm install treebind oci://ghcr.io/mohanedmoh/charts/treebind --version <version> \
  --namespace treebind-system --create-namespace
```

By default the images are `ghcr.io/mohanedmoh/treebind-operator` and `ghcr.io/mohanedmoh/treebind-agent`, tagged `v<version>`.
Pin a digest by putting it in the repository value (`manager.image.repository=<name>@sha256:...`). How to check the signatures
of the chart and the images is in
[releasing.md](https://github.com/treebind/treebind/blob/main/docs/releasing.md#verify-a-release). The
[quickstart](https://github.com/treebind/treebind/blob/main/docs/quickstart.md) installs the chart on a kind cluster and
syncs a first Treebind.

From a checkout, which has no published images, build them into your cluster and set them as values:
[development.md](https://github.com/treebind/treebind/blob/main/docs/development.md#the-helm-chart) has the commands.

## What it installs

- The operator, as a Deployment of two replicas with leader election, so that one reconciles and the other takes over.
- The `Treebind` custom resource definition. It is kept when the release is uninstalled (`crd.keep`), and with it every
  `Treebind`, its sync pod and its claim.
- The roles that the operator needs, cluster-wide or in the namespaces that you name.
- The metrics Service of the operator, which is served over HTTPS and to callers that may read `/metrics`, and, with
  `prometheus.enabled`, a ServiceMonitor for the Prometheus Operator.
- With `prometheus.rules.enabled`, a PrometheusRule with the alerts of the metrics, and with `grafana.dashboard.enabled`, a
  ConfigMap with a Grafana dashboard
  ([metrics and events](https://github.com/treebind/treebind/blob/main/docs/metrics-and-events.md#the-alert-rules-and-the-dashboard-of-the-chart)).

## The values that most installs set

| Value | Default | What it does |
| :-- | :-- | :-- |
| `manager.image.repository`, `manager.image.tag` | `ghcr.io/mohanedmoh/treebind-operator`, `v` and the chart's `appVersion` | The operator image. |
| `agent.image.repository`, `agent.image.tag` | `ghcr.io/mohanedmoh/treebind-agent`, `v` and the chart's `appVersion` | The image that the operator makes the sync pods from. |
| `agent.arbitraryUserID` | `false` | Run the sync pods under any user ID that the platform gives them, such as OpenShift's. Turning it on or off replaces every sync pod once; with it on, `kubectl drain` needs `--delete-emptydir-data`, and the agent image has to be of this release or newer, also with `helm upgrade --reuse-values` ([pod-security.md](https://github.com/treebind/treebind/blob/main/docs/pod-security.md#any-user-id)). |
| `agent.githubAppHosts` | `[]` | The hosts of GitHub Enterprise Server that a Treebind may use a [GitHub App](https://github.com/treebind/treebind/blob/main/docs/credentials.md#a-github-app) with, as fully qualified host names (three labels or more) with their port when it is not 443, or `*` for any host and any route. github.com and the hosts under ghe.com are always allowed. |
| `agent.maxUnavailable` | `1` | The most sync pods that the operator replaces at a time for a change that no Treebind's spec made, such as the new agent image of an upgrade. The next ones are replaced when those are ready, or when one is not ready after 5 minutes and its sync interval, at most 10 minutes of it. A change of a Treebind's spec replaces its sync pod at once ([upgrading the operator](https://github.com/treebind/treebind/blob/main/docs/agent-status.md#upgrading-the-operator)). |
| `gitHostBudget.pollsPerMinute`, `gitHostBudget.hosts` | `600`, `{}` | The polls a minute of the repositories that the sync agents of one Git host share: the operator gives each a floor under its pull interval that keeps them within it, and no agent pulls more often than its `spec.sync.interval`. `0` is no budget. `hosts` gives a host its own, by its name alone, such as `github.com: 900` ([the budget of a Git host](https://github.com/treebind/treebind/blob/main/docs/pull.md#a-budget-for-each-git-host)). |
| `manager.replicas` | `2` | Operator replicas. Keep `--leader-elect` while it is above 1. |
| `rbac.namespaced`, `rbac.namespaces` | `false` | Serve only the Treebinds of the namespaces listed, with a Role in each ([rbac.md](https://github.com/treebind/treebind/blob/main/docs/rbac.md)). |
| `rbac.helpers.enabled`, `rbac.helpers.aggregate` | `false` | Install admin, editor and viewer roles for Treebinds. With `aggregate`, the built-in `edit` and `view` roles of Kubernetes include Treebinds too ([rbac.md](https://github.com/treebind/treebind/blob/main/docs/rbac.md#treebinds-in-the-built-in-edit-and-view-roles-optional)). |
| `crd.keep` | `true` | Keep the CRD when the release is uninstalled. |
| `metrics.secure`, `metrics.port` | `true`, `8443` | The metrics endpoint. |
| `prometheus.enabled` | `false` | Install a ServiceMonitor. |
| `prometheus.rules.enabled`, `prometheus.rules.labels`, `prometheus.rules.annotations` | `false`, none, none | Install a PrometheusRule with the alerts `TreebindNotInSync`, `TreebindNeedsAPerson` and `TreebindConflictNotResolved`. The labels are those that the `ruleSelector` of your Prometheus matches. Needs the CRDs of the Prometheus Operator. |
| `prometheus.rules.alertLabels` | none | Labels of every alert, over those of the rule, such as `severity`. |
| `prometheus.rules.for.<alert>` | `""`, `5m`, `5m` | How long each of the three alerts waits before it fires, in the order above. `0s` is no wait, `""` is the one of the rule. |
| `grafana.dashboard.enabled`, `grafana.dashboard.labels`, `grafana.dashboard.annotations` | `false`, `grafana_dashboard: "1"`, none | Install a ConfigMap in the release namespace with the Grafana dashboard of the chart, with the label that the Grafana sidecar looks for. An annotation such as `grafana_folder` can name its folder, when your sidecar reads it. |
| `webhook.enabled`, `webhook.port`, `webhook.allowFrom` | `false`, `9443`, `[]` | The webhook that adds the agent to the pods that carry the label `treebind.example.org/treebind`, for a Treebind with `spec.placement.mode: sidecar`. The operator makes the certificate of the webhook itself, in memory, and may get and update the one `MutatingWebhookConfiguration` that the chart makes; it still reaches no Secret. The operator also writes a key into the path the API server calls, so a pod cannot reach the webhook by guessing it. A pod that the webhook does not reach starts without the agent. With `networkPolicy.enabled` the chart also makes the policy that opens the port to every source, or to the peers of `allowFrom` (the entries of `from` of a NetworkPolicy). |
| `receiver.enabled`, `receiver.port`, `receiver.allowFrom` | `false`, `8082`, `[]` | The receiver of the webhook of the Git host, for a Treebind with `spec.repository.webhook`. The operator listens on the port, and the chart makes a ClusterIP Service on port 80 for an ingress or a gateway of yours to send the delivery to, on plain HTTP: the TLS ends there, and the chart makes no Ingress. The path is `POST /v1/webhooks/<namespace>/<name>`. The operator never reads the secret of the webhook: it limits what it takes and forwards the delivery to the agent, which checks the signature and pulls at once. With `networkPolicy.enabled` the chart makes the policy that opens the port to every source, or to the peers of `receiver.allowFrom` (the entries of `from` of a NetworkPolicy). [The guide](../../docs/webhook.md) has the Ingress and the route to send the delivery with, and what each Git host sends. |
| `networkPolicy.enabled` | `false` | Restrict ingress to the operator. The policies for the sync pods and for the operator's reach to them are examples in [network-policies.md](https://github.com/treebind/treebind/blob/main/docs/network-policies.md), not chart values. |

The other values, with their comments, are in `values.yaml`.

`helm install`, `upgrade`, `template` and `lint` refuse a value that the chart does not have, such as a mistyped key, and
a value of the wrong type, such as `"false"` in quotes for a switch, and name it (`values.schema.json`).
`agent.arbitraryUserID` is the one switch that also takes `"true"` and `"false"` in quotes. What the chart passes on to
Kubernetes, such as labels, annotations, `manager.resources` and `manager.nodeSelector`, takes any key. For an upgrade of
a release that has such a value, see
[upgrading the operator](https://github.com/treebind/treebind/blob/main/docs/agent-status.md#upgrading-the-operator).

## Uninstall

```sh
helm uninstall treebind --namespace treebind-system
```

The CRD stays, and with it every Treebind, its sync pod and its claim. The sync pods go on running, but nothing reconciles the
Treebinds or reads their status until an operator is installed again. Deleting the CRD deletes every Treebind; what deleting one
does to its pod and its claim is in [deleting-a-treebind.md](https://github.com/treebind/treebind/blob/main/docs/deleting-a-treebind.md).
