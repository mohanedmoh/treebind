# Metrics and events: seeing the outcome of a sync

Every outcome of a sync is a condition, an event and a metric (NFR-6). The operator makes all three in the one place where
the outcome changes: when it writes `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed` and `HookFailed` from the report of the sync agent
([the status page](agent-status.md#what-synced-and-conflict-say)), and `VolumeReady` from the claim and `Synced`
([VolumeReady](agent-status.md#volumeready)). An event says that something changed and when, the
metrics let Prometheus keep the history and alert on it, and the conditions say what holds now. The decisions are in
[ADR 0038](adr/0038-the-operator-records-an-event-and-a-metric-where-it-writes-a-condition-of-the-sync.md).

Nothing of this comes from the sync pod: the agent has no metrics endpoint, and the operator makes the events and the metrics
from the report that it reads every 30 seconds. So they are as fresh as the conditions, and they show the changes that a poll
sees, not every pull and push of the agent.

## Events

The operator records an event on the Treebind, in its namespace, for each change of the status or the reason of `Synced`,
`Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed`, `HookFailed` or `VolumeReady` that it writes, except where the list below says that there is none,
and for what it does to the sync pod by itself ([below](#the-event-of-a-sync-pod-that-follows-the-application)). A poll that finds what the last one found records none, so a push that the host refuses at every
interval for an hour is one event, at the start.

<!-- tested: read-the-events -->
```sh
kubectl events -n <namespace> --for treebind/<name>
kubectl describe treebind -n <namespace> <name>
```

For a Treebind that synced and then had a push refused by the host, the first command printed this on a kind cluster, where the
commit was another:

<!-- output: events-of-a-refused-push -->
```
LAST SEEN   TYPE      REASON         OBJECT         MESSAGE
61s         Normal    SyncPending    Treebind/dod   Synced is Unknown: The sync agent has not seen the volume and the repository agree since it started, and no step has failed: the lock, the checkout, the first pull or the first push is still to come
29s         Normal    InSync         Treebind/dod   Synced is True: No step of the sync failed. The volume and the repository last agreed at commit 0123456789ab
2s          Warning   PushRejected   Treebind/dod   Synced is False: The last push failed: the repository refused the push, as for a protected branch, a hook or a rule. The volume and the repository last agreed at commit 0123456789ab. The log of the sync pod says more
```

| What changed | Type | Reason |
| :-- | :-- | :-- |
| `Synced` to `True` | `Normal` | `InSync`, or `PullRequestOpen` while the commits wait in a [pull request](pull-requests.md) |
| `Synced` to `False`, or to another reason while `False` | `Warning` | The reason of the step that failed: `PushRejected`, `FetchFailed`, `TooManyDeletions` and the others of [the table](recovering-from-a-conflict-or-a-rejected-push.md#which-section-deals-with-a-reason), or `SyncFailed`. `FetchFailed`, `PushFailed` and, for a Treebind that syncs in both directions, `NonFastForward` and `Blocked` come only once the step has failed with them for four intervals ([`Synced`](agent-status.md#synced)), so a step that puts itself right before then makes no event |
| `Synced` to `Unknown` because the operator has not read the report for 3 minutes | `Warning` | `AgentUnreachable` |
| `Synced` to `Unknown` for another reason | `Normal` | `SyncPending`, as after every start of the sync pod, `AgentOutdated`, while the sync pod is replaced, or `Suspended`, when the Treebind is [suspended](agent-status.md#a-suspended-treebind) |
| `Conflict` to `True`: a conflict that was not resolved | `Warning` | The reason of the update that could not be made: `Blocked`, `TooManyDeletions`, `TooManyCommits`, `CaseCollision`, `Refused`, `InsufficientSpace` or `PullFailed` |
| `Conflict` to `False` with `ConflictResolved`: the policy resolved a conflict | `Normal` | `ConflictResolved` |
| `Conflict` from `True` or `ConflictResolved` to `NoConflict` | `Normal` | `NoConflict` |
| `FilesLeftOut` to `True`, or to another reason while `True` | `Warning` | `SecretFound`, `FileTooLarge`, `FileUnreadable`, `FileBlocked`, `DatabaseInUse` or `OtherReason` |
| `FilesLeftOut` from `True` to `False` | `Normal` | `NoFilesLeftOut` |
| `GitHostReachable` to `False`, or to another reason while `False`: the sync agent's probe could not reach the Git host | `Warning` | `HostNotResolved`, `ConnectionRefused`, `NetworkUnreachable`, `ConnectionTimedOut`, `ProxyRefused` or `OtherReason` |
| `GitHostReachable` from `False` to `True`: a call to the Git host got an answer again | `Normal` | `Reachable` |
| `VolumeRoomLow` to `True`: less than 10% of the claim is free | `Warning` | `RoomLow` |
| `VolumeRoomLow` from `True` to `False`: 12% or more is free again | `Normal` | `RoomEnough` |
| `PullsDelayed` to `True`: the [budget of the Git host](pull.md#a-budget-for-each-git-host) makes the agent wait longer than its interval | `Normal` | `GitHostBudget` |
| `PullsDelayed` from `True` to `False` | `Normal` | `WithinBudget` |
| `HookFailed` to `True`, or to another reason while `True`: the application has not been [told of a pull](agent-status.md#hookfailed) | `Warning` | `HookUnreachable`, `HookTimedOut`, `HookUnauthorized`, `HookRefused`, `HookNotRun` or `OtherReason` |
| `HookFailed` from `True` to `False`: it has been told since | `Normal` | `HookSucceeded` |
| `VolumeReady` to `False`, or to another reason while `False` | `Warning` | `ClaimNotFound`, `BlockVolume`, `ReadOnlyClaim` or `ReadWriteOncePodClaim` for a claim that the operator refuses, or the reason of the check of the volume that failed: `NotWritable`, `ObjectStoreVolume`, `NoAtomicRename` and the others of [the table](agent-status.md#volumeready) |
| `VolumeReady` to `True`, as after every start of the sync pod once a step after the checks of the volume has passed or failed | `Normal` | `VolumeChecked` |

- **The reason is the reason of the condition**, so a filter or an alert on events uses the words of the conditions. The
  message begins with the condition and its status, `Synced is False:` or `Conflict is True:`, and goes on with the message of
  the condition. A conflict that was not resolved is two events with the same reason, one for each condition.
- **The message holds nothing that the agent wrote**: no name of a file and no words of the Git host, as the conditions do not.
  Those are in the checks of the report and in the log of the sync pod
  ([reading the agent's log](recovering-from-a-conflict-or-a-rejected-push.md#reading-the-agents-log-and-report)).
- **No event while `Conflict` is `Unknown`**, which it is exactly when `Synced` is, with the same reason, and none when it comes
  to `NoConflict` from `Unknown`, which every start of the agent makes it do.
- **No event when `GitHostReachable` turns `True` from `Unknown`, or turns `Unknown`**, which every start of the sync pod makes it
  do: the host that answers from the start is no news.
- **No event when `VolumeReady` turns `Unknown`**, which every start of the sync pod makes it do. A claim that is refused while
  its sync pod is kept, as at an upgrade, is the `Warning` of `VolumeReady` to `False`.
- **No event at the moment that a pause ends.** `Synced` then goes from `Suspended` to `AwaitingAgentReport`, and the first report of the
  new sync pod is the event, as after every start.
- **No event for a newer commit alone.** A busy Treebind agrees at a new commit at almost every poll, which
  `status.lastSyncedCommit` and the metric `treebind_last_synced_commit_timestamp_seconds` say.
- **The events are of the `events.k8s.io` API**, from the reporting controller `treebind-operator`, and their action is the
  condition that changed: `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed`, `HookFailed` or `VolumeReady`. `kubectl get events` shows them too. The API server keeps an event for an
  hour by default (its flag `--event-ttl`), so the history is for Prometheus.

### The event of a sync pod that follows the application

One event is not of a condition. When the operator deletes the sync pod of a Treebind with `spec.placement.appSelector`
because the application has moved to another node, so that the replacement runs beside it
([when the application moves](storage-support.md#when-the-application-moves)), it records on the Treebind:

| Type | Reason | Action | Message |
| :-- | :-- | :-- | :-- |
| `Normal` | `SyncPodFollowsApplication` | `DeleteSyncPod` | The sync pod, its node, and the nodes of the application, as many as fit in the 1024 bytes of a note, with how many more there are |

Its related object is the sync pod that was deleted. `Ready` then follows the new pod as always: `SyncPodNotReady` until it
is ready.

### The events of a sync pod that the operator replaces for a change of its own

Two more are not of a condition. A change of the pod template that the spec of a Treebind did not make, such as the new agent
image of an upgrade, replaces a few sync pods at a time ([upgrading the operator](agent-status.md#upgrading-the-operator)),
and the operator records on the Treebind when it replaces its sync pod for one, and when the new pod was not ready in time:

| Type | Reason | Action | Message |
| :-- | :-- | :-- | :-- |
| `Normal` | `SyncPodReplacementStarted` | `ReplaceSyncPod` | That the sync pod is replaced for a change of the operator's own, how many are replaced at a time, and how long the next ones wait for it at most |
| `Warning` | `SyncPodReplacementLate` | `ReplaceSyncPod` | That the new sync pod was not ready within 5 minutes and its sync interval (at most 10 minutes of it), so the next ones are replaced without waiting for it, and the pod to describe |

A change of the spec replaces the sync pod at once and records neither.

## Metrics

The operator serves them on its metrics endpoint, with the metrics of controller-runtime: port 8443, HTTPS, and only for a
caller that may `get` the path `/metrics`, which the ClusterRole `treebind-metrics-reader` grants. The chart's ServiceMonitor
(`prometheus.enabled`) scrapes it. To read them by hand, for an operator installed from `config/` in `treebind-system` (with the
chart, the namespace is the one of the release, and the ClusterRole is `<release>-treebind-metrics-reader` unless the release is
called `treebind`):

<!-- tested: read-the-metrics -->
```sh
kubectl -n treebind-system create serviceaccount metrics-probe
kubectl create clusterrolebinding metrics-probe --clusterrole=treebind-metrics-reader --serviceaccount=treebind-system:metrics-probe
TOKEN=$(kubectl -n treebind-system create token metrics-probe)
# The pod that holds the lease is the one that has the metrics of the Treebinds:
LEADER=$(kubectl -n treebind-system get lease c4984a8a.example.org -o jsonpath='{.spec.holderIdentity}' | cut -d_ -f1)
kubectl -n treebind-system port-forward "pod/$LEADER" 8443:8443 &
FORWARD=$!
# The port-forward listens a moment after it starts, so ask until it answers, for 10 seconds at most:
for i in $(seq 10); do curl -sk -o /dev/null https://127.0.0.1:8443/metrics && break; sleep 1; done
curl -sk -o /dev/null https://127.0.0.1:8443/metrics || echo "the port-forward did not answer: check the pod name and that port 8443 is free"
curl -sk -H "Authorization: Bearer $TOKEN" https://127.0.0.1:8443/metrics | grep '^treebind_'
kill $FORWARD
```

<!-- families -->
| Name | Type | Labels | What it says |
| :-- | :-- | :-- | :-- |
| `treebind_status_condition` | gauge | `namespace`, `name`, `condition`, `status`, `reason` | A condition of the Treebind with its status and its reason, of value 1. Each condition has one series, of what it says now: `Ready`, `SpecSupported`, `VolumeReady`, `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed`, `AgentUnreachable` and, for a Treebind with `spec.hooks.postPull`, `HookFailed` |
| `treebind_sync_outcome_changes_total` | counter | `namespace`, `name`, `condition`, `status`, `reason` | The changes of `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed`, `HookFailed` and `VolumeReady` that the operator wrote, by what they changed to. One for each event above |
| `treebind_sync_interval_seconds` | gauge | `namespace`, `name` | `spec.sync.interval`, in seconds |
| `treebind_sync_effective_interval_seconds` | gauge | `namespace`, `name` | How often the sync agent pulls now, in seconds: the longer of `spec.sync.interval` and the floor under it that the agent says it holds for the [budget of the Git host](pull.md#a-budget-for-each-git-host). It has no series until the agent says a floor, and none while its sync is not known or for an agent of an earlier release, which says none |
| `treebind_last_synced_commit_timestamp_seconds` | gauge | `namespace`, `name` | `status.lastSyncTime`: when the volume and the repository came to agree at `status.lastSyncedCommit`. It moves only when the commit changes, and is absent until there is one |
| `treebind_in_sync_last_seen_timestamp_seconds` | gauge | `namespace`, `name` | When the operator last read a report that said `InSync` or `PullRequestOpen`. It stops while the sync fails, is pending, or cannot be read, and while the sync pod does not run. A pull request that waits for a person is no failure, so it does not stop it, and neither does a failure that the sync puts right by itself before it has lasted four intervals ([`Synced`](agent-status.md#synced)). A [suspended](agent-status.md#a-suspended-treebind) Treebind has no series, and the time starts again when the pause ends |
| `treebind_volume_size_bytes` | gauge | `namespace`, `name` | The size of the file system of the claim, in bytes, as the sync agent measured it at its last pull. It has no series for a file system that says no size, or while the agent is not known |
| `treebind_volume_free_bytes` | gauge | `namespace`, `name` | What is free of it for a user who is not root, in bytes. [`VolumeRoomLow`](agent-status.md#volumeroomlow) is `True` when it is less than 10% of the size |
| `treebind_git_directory_bytes` | gauge | `namespace`, `name` | The size of the objects of the Git directory of the sync agent, in bytes: the history, which only grows. It has no series until the agent has read it, and none for a file system that says no size, as for the other two |
| `treebind_webhook_deliveries_total` | counter | `result` | The deliveries of the webhook of a Git host that the receiver of the operator answered (`spec.repository.webhook`, [ADR 0088](adr/0088-the-operator-receives-the-webhook-of-the-git-host-and-limits-what-it-forwards.md)), by `result`: `accepted` (the agent took a push or a ping), `ignored` (an event that starts nothing, or a delivery for a [suspended](agent-status.md#a-suspended-treebind) Treebind), `refused` (a method that is not POST, no signature, a body that is too large or cannot be read, or a signature that the agent said is not right), `limited` (a Treebind or the receiver had its share), `unknown` (a path that names no Treebind that takes a webhook), `failed` (no agent took it). Every replica that serves the receiver counts its own, and the series have no Treebind in a label, which a caller chooses the path of |

`namespace` and `name` are those of the Treebind. The times are in seconds since the epoch. A few things to know:

- **`treebind_in_sync_last_seen_timestamp_seconds` is the one to alert on**, and not `treebind_last_synced_commit_timestamp_seconds`.
  A Treebind with nothing to sync keeps the time of its last commit for days and is well, as
  [noticing that nothing has synced](recovering-from-a-conflict-or-a-rejected-push.md#noticing-that-nothing-has-synced-for-a-while)
  says of `status.lastSyncTime`. The time in sync is held in the memory of the operator. A leader that has just started, after
  a restart or a failover, takes for a Treebind whose `Synced` is not `True` the time of its last change of status, which is no
  earlier than the last time it was in sync, so an alert on it can come late after a failover, and never wrongly.
- **The counter counts changes, not tries.** A push that is refused at every interval is one change to `PushRejected`. A
  change that lasts less than a scrape is counted, where the gauge of the condition can miss it. The counts begin at zero when a
  replica begins to lead.
- **Only the leader has them**, except `treebind_webhook_deliveries_total`, which every replica that serves the receiver has. The operator runs as two replicas, and only the one that holds the lease reconciles
  ([operator replicas](operator-replicas.md)). The other serves the endpoint with no series of a Treebind. After a failover the
  new leader makes every series again at its first poll of each Treebind, within a poll interval.
- **A Treebind that is deleted takes its series with it**, the counters too, as soon as the operator sees the deletion.
- **How many series.** A Treebind has 17 gauge series, one for each of its 10 conditions and the 7 others, 18 with `HookFailed`, and a counter series
  for each status and reason that `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed`, `HookFailed` and `VolumeReady` have changed to since
  the replica began to lead: a handful, and at most about 40. No label holds a commit, a file,
  a message or a time.

### Prometheus and the label `namespace`

The Prometheus Operator gives every target of a ServiceMonitor the label `namespace`, which here is the namespace of the
operator, as most scrape configurations for Kubernetes do, and Prometheus keeps the label of the target unless the scrape honors
the labels of the series. The ServiceMonitors of the chart and of `config/prometheus` set `honorLabels: true`, so `namespace` is
the namespace of the Treebind. With a scrape configuration of your own, set `honor_labels: true` for the job, or read the
namespace of the Treebind from `exported_namespace` in the expressions below.

## Alerts

How long a sync may wait before a person is called is for each site to say. These are the expressions to start from. The
chart can install the alerts of the `PrometheusRule` below, with waiting times of your own
([the alert rules and the dashboard of the chart](#the-alert-rules-and-the-dashboard-of-the-chart)).

**No sync has succeeded for several intervals.** The time that the operator last saw the Treebind in sync, against five of
the intervals that its agent pulls at, and never less than 10 minutes, because the operator reads a report every 30 seconds,
a fifth more or less, and the scrape and the evaluation add their own intervals. A [budget of the Git host](pull.md#a-budget-for-each-git-host)
can raise that interval above `spec.sync.interval`, and the `or` takes `spec.sync.interval` for a Treebind whose agent says
none:

<!-- tested: promql-not-in-sync -->
```promql
time() - treebind_in_sync_last_seen_timestamp_seconds
  > clamp_min(5 * (treebind_sync_effective_interval_seconds or treebind_sync_interval_seconds), 600)
```

It fires for a sync that fails, for one that is pending, as with a second agent on the claim, for an agent that the operator
cannot read, and for a sync pod that does not run. It does not fire for a Treebind with nothing to sync. For `FetchFailed`,
`PushFailed`, and in both directions `NonFastForward` and `Blocked`, the time stops only once the step has failed for four
intervals, so the alert comes that much later.

A [suspended](agent-status.md#a-suspended-treebind) Treebind starts none of the alerts of this page. For a pause that somebody forgot, alert on
`treebind_status_condition{condition="Ready", reason=~"Suspending|Suspended"} == 1` with a `for` of as long as a pause may take. It also tells
of one that stays at `Suspending`, as with a sync pod on a node that does not answer.

<!-- tested: promql-others -->
```promql
# A step failed for a reason that waits for a person, which turns Ready False (agent-status.md#ready):
treebind_status_condition{condition="Ready", reason="NotSynced"} == 1
# A conflict that the policy could not resolve:
treebind_status_condition{condition="Conflict", status="True"} == 1
# A push that the host refused, in the last hour, even if it went through since:
increase(treebind_sync_outcome_changes_total{condition="Synced", reason="PushRejected"}[1h]) > 0
# The operator has not been able to read the report of the agent for 3 minutes:
treebind_status_condition{condition="AgentUnreachable", status="True"} == 1
# The volume cannot hold a checkout, or the claim is one that the sync pod cannot use (agent-status.md#volumeready):
treebind_status_condition{condition="VolumeReady", status="False"} == 1
# The sync agent cannot reach the Git host, and the reason says why (agent-status.md#githostreachable):
treebind_status_condition{condition="GitHostReachable", status="False"} == 1
# The application has not been told of files that a pull changed (agent-status.md#hookfailed). It is so for a while when a pull comes while the application restarts:
treebind_status_condition{condition="HookFailed", status="True"} == 1
# The conflicts that the policy resolved, in the last day:
sum by (namespace, name) (increase(treebind_sync_outcome_changes_total{condition="Conflict", reason="ConflictResolved"}[1d]))
```

A `PrometheusRule` for the Prometheus Operator. The chart installs these alerts with `prometheus.rules.enabled`; without
the chart, copy it and adapt it:

<!-- tested: prometheus-rule -->
```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: treebind
  namespace: treebind-system
spec:
  groups:
  - name: treebind
    rules:
    - alert: TreebindNotInSync
      expr: time() - treebind_in_sync_last_seen_timestamp_seconds > clamp_min(5 * (treebind_sync_effective_interval_seconds or treebind_sync_interval_seconds), 600)
      labels:
        severity: warning
      annotations:
        summary: Treebind {{ $labels.namespace }}/{{ $labels.name }} has not synced for five intervals
        description: kubectl describe treebind -n {{ $labels.namespace }} {{ $labels.name }} says why.
    - alert: TreebindNeedsAPerson
      expr: treebind_status_condition{condition="Ready", reason="NotSynced"} == 1
      for: 5m
      labels:
        severity: warning
      annotations:
        summary: A step of the sync of Treebind {{ $labels.namespace }}/{{ $labels.name }} failed for a reason that a person puts right
    - alert: TreebindConflictNotResolved
      expr: treebind_status_condition{condition="Conflict", status="True"} == 1
      for: 5m
      labels:
        severity: warning
      annotations:
        summary: A conflict of Treebind {{ $labels.namespace }}/{{ $labels.name }} waits for a person ({{ $labels.reason }})
```

The page for what to do is [recovering from a conflict or a rejected push](recovering-from-a-conflict-or-a-rejected-push.md).

## The alert rules and the dashboard of the chart

The Helm chart ships the alerts above and a Grafana dashboard. Both are off by default. These values switch them on:

<!-- tested: monitoring-values -->
```yaml
prometheus:
  enabled: true                      # the ServiceMonitor, so that Prometheus scrapes the operator
  rules:
    enabled: true                    # the three alerts of the PrometheusRule above
    labels:
      release: kube-prometheus-stack # what the ruleSelector of your Prometheus matches
    alertLabels:
      team: platform                 # on every alert, for Alertmanager to route by
    for:
      TreebindNeedsAPerson: 30m      # how long this alert waits before it fires
grafana:
  dashboard:
    enabled: true                    # the dashboard, in a ConfigMap
```

- **The rules** are a `PrometheusRule`, which needs the CRDs of the Prometheus Operator, as the ServiceMonitor does. An
  upgrade of the chart brings the alerts of its release. `prometheus.rules.for` takes a waiting time for each alert by its
  name, and `0s` is none. `TreebindNotInSync` already waits five intervals, at least 10 minutes, so a time set for it comes on
  top. `prometheus.rules.alertLabels` wins over a label of the rule, such as `severity`.
- **The dashboard** is `dashboards/treebind.json` of the chart, in a ConfigMap in the namespace of the release with the
  label `grafana_dashboard: "1"`, which the dashboard sidecar of the Grafana chart looks for. The sidecar has to watch that
  namespace. To put the dashboard in a folder, give the ConfigMap the annotation that your sidecar reads it from, such as
  `grafana.dashboard.annotations: {grafana_folder: Treebind}`. Without the sidecar, import the file into Grafana by hand. It
  asks for the data source and the namespaces of the Treebinds. At the top it shows what needs attention, below it each
  condition by reason, the age of the last sync, the pull intervals, the volumes, the changes and the webhook.
- **The metrics have no count of the files that wait to be committed**, so the dashboard shows the Treebinds whose changes
  are held back by their conditions and reasons.

## What is not there

- **Metrics of the sync agent itself**: how long a pull, a scan or a push takes, how many files a commit has, how old the writer
  lock is. The agent has no metrics endpoint, and the operator sees its outcomes at the poll, not each step.
- **A count of every try.** The operator sees the conditions change, so a conflict resolved twice between two polls, or a push
  refused at every interval, is one change.
- **Events for `Ready`, `SpecSupported` and `AgentUnreachable`.** `Ready` follows `Synced`, and the operator that loses the
  agent for 3 minutes says so in an event of `Synced`. Their state is in `treebind_status_condition`.
