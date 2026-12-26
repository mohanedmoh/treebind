# Reading the sync agent's status

The sync agent holds no Kubernetes credential, so the operator goes to it for the
state of a sync: every 30 seconds it asks the agent of each Treebind for its report
(`GET /status` on port 8080 of the sync pod) with a short-lived token of its own
service account. The decisions behind this are in
[ADR 0011](adr/0011-the-agent-status-endpoint.md),
[ADR 0015](adr/0015-the-operator-reads-the-agents-status.md) and
[ADR 0037](adr/0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md).

Whether the operator can read the report is the condition `AgentUnreachable`. It is
about the operator's view of the agent, not about the sync, so it never changes
`Ready`: the sync can work while the operator cannot read it. What the report says of
the sync is in the conditions `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed` and `HookFailed` and in
`status.lastSyncedCommit`
and `status.lastSyncTime`, which [a section of their own](#what-synced-and-conflict-say)
describes.

```
kubectl describe treebind <name>
kubectl get treebind <name> -o jsonpath='{.status.conditions[?(@.type=="AgentUnreachable")]}'
```

## What the condition says

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `False` | `ReportReceived` | The operator read the report | Nothing |
| `Unknown` | `AwaitingAgentReport` | The operator has not polled yet | Wait a minute |
| `Unknown` | `Suspended` | The Treebind has [`spec.suspend`](#a-suspended-treebind), so the operator does not ask the agent | Nothing. It syncs again when `spec.suspend` is taken off |
| `Unknown` | `PollFailing` | The polls have failed for less than 3 minutes | Wait: a pod that has just started, or a rollout, looks like this |
| `Unknown` | `AgentNotRunning` | The name of the sync pod does not resolve | The pod does not exist yet, or has no address: `Ready` and `kubectl describe pod` say why (`SyncPodUnschedulable` for a pod that the scheduler cannot place, as after a drain of the node of a claim of local-path; an unbound claim). It is never `True`, but after 3 minutes `Synced` is `Unknown` if a report was read before |
| `Unknown` | `TokenUnavailable` | The operator could not get a token for the agent | The operator's log. The operator needs permission to create a token of its own service account, which the Role `token-role` in its namespace gives it. With `--status-subject` naming another account, that Role has to name the account too |
| `Unknown` | `KeysUnavailable` | The operator could not put the cluster's public keys where the agent reads them, so the agent refuses its token | The operator's log, and whether a ConfigMap called `<name>-sync-keys` that the operator did not create is in the way |
| `True` | `ConnectionFailed` | The polls failed for 3 minutes: the connection was refused or nothing answered | A network policy or a service mesh must let the operator reach port 8080 of the sync pod ([examples](network-policies.md#the-operator-reaching-the-agent)). When `Ready` says `SyncPodNodeNotReady`, the node of the sync pod is not ready, and the message says so instead: `Ready` names the node and what to do |
| `True` | `TokenRefused` | The agent answers 401 | The ConfigMap `<name>-sync-keys` may not have reached the pod yet, or may hold other keys |
| `True` | `UnexpectedResponse` | The agent answers with a status that is not a report | The log of the sync pod |
| `True` | `ReportUnreadable` | The answer is too large, is not JSON, has another version or is another Treebind's | The log of the sync pod, and whether the operator and the agent image are of the same release |

A failure is `Unknown` with the reason `PollFailing` and turns `True` only when the
polls have failed for 3 minutes in a row. It goes back to `False` at the first poll
that works. After a failed poll the operator tries again in a minute, not in 30
seconds.

## What `Synced` and `Conflict` say

From the same report the operator writes six more conditions, a seventh for a Treebind that
[calls its application](#hookfailed), and two fields of the status, in the same write as `AgentUnreachable` and only when something changed. `kubectl describe treebind <name>` shows them, and `kubectl get treebind`
shows `Ready`, `Synced` and `Conflict`, with [what is wrong](#ready) in its last column. The decisions behind them are in
[ADR 0037](adr/0037-the-operator-writes-synced-and-conflict-from-the-agents-report-and-ready-follows-only-a-failure-that-waits-for-a-person.md).
Changes of `Synced`, `Conflict`, [`FilesLeftOut`](#filesleftout), [`GitHostReachable`](#githostreachable), [`VolumeRoomLow`](#volumeroomlow),
[`PullsDelayed`](#pullsdelayed) and [`HookFailed`](#hookfailed) are also events on the
Treebind, and every condition is a metric:
[metrics and events](metrics-and-events.md). [The quickstart](quickstart.md#7-read-the-outcome-in-kubectl-describe) shows them on
a Treebind that syncs, and [an example](examples/dashboards-edited-in-the-application.md) after a conflict that the policy resolved.

```
kubectl get treebind <name> -o jsonpath='{.status.conditions[?(@.type=="Synced")]}'
kubectl get treebind <name> -o jsonpath='{.status.lastSyncedCommit} {.status.lastSyncTime}'
```

`status.lastSyncedCommit` is the full id of the commit of the repository at which the agent last saw the checkout and the
branch agree, after a pull or a push. With `spec.repository.path` it is the repository's commit and not the checkout's
snapshot of it ([the directory of the repository](repository-path.md)). `status.lastSyncTime` is when the agent first saw
them agree at that commit, by its clock and in whole seconds. The two change together, when the commit changes: a pull that
finds nothing new changes neither, so a Treebind with nothing to sync keeps its time. A restart of the sync pod, a step that
fails and a poll that fails clear nothing.

### Synced

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | `InSync` | No step of the sync has failed, or one has failed for less than four intervals with a reason that the sync puts right by itself ([below](#synced)), and the agent has seen the checkout and the branch agree since it started, at `status.lastSyncedCommit` | Nothing |
| `True` | `PullRequestOpen` | No step has failed, or one has failed for less than four intervals with a reason that the sync puts right by itself, and the commits of the volume wait in a [pull request](pull-requests.md) for a person to merge it, so the volume and the followed branch do not agree yet. The `PullRequest` check has the number and the address | Review and merge the pull request, or close it |
| `False` | The reason of the step that failed, as its check spells it: `FetchFailed`, `Blocked`, `TooManyDeletions`, `PushRejected` and the others of [the checks](#what-the-report-holds) | A step failed: at once for a reason that needs a person, and for one that the sync puts right by itself once the step has failed with it for four intervals ([below](#synced)). The message says which step, what the reason means, and at which commit the volume and the repository last agreed | The check of the same name in the report and the log of the sync pod, which say which file and what the Git host said. The page of the step says what to do: [the checkout](checkout.md), [pulling](pull.md), [local changes](local-changes.md). For a push that the host refused and for a conflict that was not resolved, [recovering from a conflict or a rejected push](recovering-from-a-conflict-or-a-rejected-push.md) starts from these conditions |
| `False` | `SyncFailed` | A step failed with a reason that this release of the operator does not define, as an agent of another release can report | The log of the sync pod, and whether the operator and the agent image are of the same release |
| `Unknown` | `AwaitingAgentReport` | The operator has not polled yet | Wait a minute |
| `Unknown` | `Suspended` | The Treebind has [`spec.suspend`](#a-suspended-treebind), so the operator does not ask the agent | Nothing. It syncs again when `spec.suspend` is taken off |
| `Unknown` | `SyncPending` | No step has failed, and the agent has not seen the volume and the repository agree since it started: the lock, the checkout, the first pull or the first push is still to come, as after every start of the sync pod | Wait: the first pull comes within one interval of the checkout |
| `Unknown` | `AgentOutdated` | The report is of another pod template than the spec gives now, as while the sync pod is replaced after a change of the spec, or of an agent of the release before, which reports none. A change of only the pod affinity (`spec.placement.appSelector`) does not count: it changes nothing that the agent does, and neither does a template that waits for a new agent image ([upgrading the operator](#upgrading-the-operator)) | Wait for the new pod. If it lasts, `Ready` says whether the sync objects could not be updated (`ReconcileFailed`), and `kubectl describe pod` says why the new pod does not run |
| `Unknown` | `AgentUnreachable` | The operator has not read a report for 3 minutes, whatever the reason, so it does not know what the sync does: `AgentUnreachable` is `True`, or it is `Unknown` because the sync pod does not run (`AgentNotRunning`) or the operator cannot make the call (`TokenUnavailable`, `KeysUnavailable`). For the second, the 3 minutes count only once a report has been read: a Treebind that was never read keeps `AwaitingAgentReport`. The next report puts it back | `AgentUnreachable` says why, and `Ready` says why the sync pod does not run |

- **It follows the steps, not the files.** `True` says that no step has failed for longer than the sync puts it right in, and
  that the agent has seen the two agree, or, with `PullRequestOpen`, that the commits wait in a pull request, and not
  that nothing waits. Files that the application wrote and that have not settled, files that have settled and are not
  committed yet, and commits of the checkout that are not pushed yet are no failure, so they do not make `Synced` `False`.
  `status.lastSyncedCommit` says at which commit the volume and the repository last agreed.
- **The reason is of the first step that failed.** The order is the one of the report. A reason that needs a person comes
  before one that waits for the Git host, so that a host that does not answer does not hide a file that someone has to move.
  A failure that is still within its four intervals (next) is passed over.
- **A step that puts itself right shows after four intervals.** A step that fails with `FetchFailed` or `PushFailed`, or, for
  a Treebind that syncs in both directions, with `NonFastForward` or `Blocked`, is tried again by the agent, and is usually over
  within a few tries. `Synced` says such a failure only once the step has failed with that reason for four times
  `spec.sync.interval`, 2 minutes with the default of 30 seconds, counted by the agent's clock from the `since` of its check
  to the time of the report. Until then it stays `True`, with the message of `True`. In a soak of 9.3 days a
  `NonFastForward` was over in 16 seconds at the median, 41 seconds at the 99th percentile and 268 seconds at the most, a
  `FetchFailed` in 49 seconds at the median and 62 at the 90th percentile, and a `PushFailed` in 115 seconds at the 90th
  percentile; without the wait `Synced` turned `False` and back about 20 times a day, each time with an event. A reason that
  needs a person, such as `PushRejected` or `TooManyDeletions`, shows at once. So does a failure from an agent of an earlier
  release, which does not say since when, and a failure before the agent has seen the volume and the repository agree since
  it started, when `Synced` is not `True` to begin with. The check in the report and the log of the sync pod say every
  failure at once, and [`GitHostReachable`](#githostreachable) says when the host did not answer
  ([ADR 0090](adr/0090-synced-waits-four-intervals-for-a-step-that-heals-itself.md)).
- **A restart makes it `Unknown`.** The agent keeps what it saw in memory, so after every start of the sync pod `Synced` says
  `SyncPending` until the first pull or push that finds the two in agreement, or `False` if a step fails first. It is `True`
  again after that, with the commit and the time of the status as they were if nothing new came.
- **The messages are fixed.** A message is a sentence for the step and the reason, the first 12 digits of
  `status.lastSyncedCommit`, and where to read more. Nothing that the agent wrote is in it, because everyone who can read the
  Treebind reads it, and the text of a check names files and quotes the Git host.
- **How current it is.** The operator reads the report every 30 seconds, a fifth more or less, every minute after a poll that
  failed, and at once after a change of the spec. A change shows in the status that long after the agent made it, and a change
  from Git also waits for the pull. The conditions carry the generation of the spec they were made for.

### Conflict

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | The reason of the update that could not be made: `Blocked`, `TooManyDeletions`, `TooManyCommits`, `CaseCollision`, `Refused`, `InsufficientSpace`, `SigningFailed` or `PullFailed` | The last pull found that your directory and the repository each have commits that the other lacks, and could not resolve it with `spec.sync.conflictPolicy`. Local work waits for a person | The message, the `Pull` and `Conflict` checks of the report, [conflicts](conflicts.md) and [what to do](recovering-from-a-conflict-or-a-rejected-push.md#a-conflict-that-was-not-resolved). A pull that passes without a conflict puts it back to `False` |
| `False` | `ConflictResolved` | The last conflict that the agent found since it started was resolved by the policy: a file that both sides changed took the winner's version, or a file could not be put on it. The message says which side won and where the version that lost is: with `followRemote` the commits of your directory are kept only on the volume, as `refs/treebind/local/<number>` in `.treebind/git`, and are never pushed to the Git host; with `followLocal` the repository's version is in the history of the branch, on the Git host | The `Conflict` check names the policy, the counts and the exact ref. [Where each policy leaves your version](recovering-from-a-conflict-or-a-rejected-push.md#where-each-policy-leaves-your-version) says how to read it |
| `False` | `NoConflict` | The agent knows of no conflict that waits, and has resolved none since it started. A pull that brought your directory and the repository together, with no file that both changed in different ways and none that could not be put on the winner's version, is no conflict and does not change it ([ADR 0089](adr/0089-a-pull-that-overrides-no-file-is-not-a-conflict.md)), so two writers that change different files leave it `NoConflict`. It is also the answer for a `pull` Treebind, which has no conflict to resolve: an update that it cannot take, `Diverged` among them, makes `Synced` `False` | Nothing |
| `Unknown` | As `Synced` | `Conflict` is `Unknown` whenever `Synced` is, for a Treebind that only pulls too, with the same reason and message | See `Synced` |

The agent keeps what it knows of a conflict in memory. After a restart the `Conflict` check is skipped until a conflict has
been resolved, so `Conflict` can say `NoConflict` before a pull has run, while `Synced` is `False` for another step, even though the pull
before the restart could not resolve a conflict. The next pull that finds the conflict again makes it `True`.

### FilesLeftOut

Whether changed files are left out of the commits for a reason that your spec does not give. It does not change `Synced` or
`Ready`: the files that can be committed are, and the volume and the repository can be in sync otherwise
([ADR 0054](adr/0054-the-treebind-says-that-changed-files-are-left-out-in-a-condition-that-names-none.md)).

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | `SecretFound` | A changed file holds what looks like a secret that its version in the repository does not hold, so the agent does not commit it | The `Commit` check and the log name the file and the rule. [Take the secret out, or exclude the file](local-changes.md#it-leaves-out-a-file-that-holds-a-new-secret) |
| `True` | `FileTooLarge` | A changed file is larger than `spec.commit.largeFiles.maxMiB`, 100 MiB by default, so the agent does not commit it: a Git host refuses a push that holds it | The `Commit` check and the log name the file and its size. [Make it smaller, move it, exclude it, or raise the limit](local-changes.md#it-leaves-out-a-file-that-is-larger-than-a-limit) |
| `True` | `FileUnreadable` | The agent may not read a changed file | The `Commit` check and the log name it. Give the user of the sync pod the right to read it |
| `True` | `FileBlocked` | A file took the name of a directory in which the repository holds a file that is not synced | The `Commit` check names both. [A commit changes only what is synced](local-changes.md) |
| `True` | `DatabaseInUse` | A SQLite database with changes has been in use for five minutes or more | [SQLite databases](local-changes.md#sqlite-databases) |
| `True` | `OtherReason` | The agent is of another release than the operator and gives a reason that the operator does not know | The log of the sync pod |
| `False` | `NoFilesLeftOut` | No changed file is left out, which is also the answer for a `pull` Treebind, which commits none | Nothing |
| `Unknown` | `SyncPending` | The agent has not scanned the volume since it started | `Synced` |
| `Unknown` | `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated`, `Suspended` | As for `Synced` | See `Synced` |

With several kinds of file the reason is the first of the table, and the message counts each kind. The message names no
file, because everyone who can read the Treebind reads it: the log of the sync pod does. Files that `spec.paths` or the
default secret names leave out, and files that wait for their quiet period, are not counted. The agent keeps what it
knows in memory, so after a restart a database counts again after five minutes.

### GitHostReachable

Whether the Git host of `spec.repository.url` answers the sync agent. After a call to the host that failed for a cause that
the words of Git do not tell apart, the agent probes the host once: it looks up the name and opens a TCP connection to the port
of the address (22 for `ssh://`, 443 for `https://`, or the port that the address names), with 5 seconds for each, sends nothing
and closes it. For a Treebind with a proxy it connects to the proxy and sends the one request that asks it for the host
(`CONNECT`), and nothing after it. It does not change `Synced` or `Ready`: `Synced` keeps the reason of the step, such as
`FetchFailed`, once the step has failed with it for four intervals, and this condition says why the step could not reach the
host, from the first call that failed. A host that is away for a minute now and then shows here and not in `Synced`, because
the sync got through ([ADR 0058](adr/0058-the-agent-probes-the-git-host-after-a-call-that-got-no-answer-and-says-why-in-a-condition-of-its-own.md)).

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | `Reachable` | The last call to the host got an answer: it worked, the repository refused a push, the host refused the credential, or ssh did not accept the key that the host offered. Or the call failed and the probe then opened a connection, so the call failed for another cause, such as a repository that is not there | `Synced` says whether the sync works, and the check of the step says why it did not |
| `False` | `HostNotResolved` | The name of the host did not resolve: DNS said that there is no such name, answered with an error, or gave no answer within 5 seconds, which is what a network policy that drops the queries does | The host in `spec.repository.url`, and that the sync pod may reach the cluster's DNS ([network policies](network-policies.md#dns)) |
| `False` | `ConnectionRefused` | A connection to the port was refused: nothing listens on it at the address that the name resolved to | The port in `spec.repository.url`, and whether the host is up |
| `False` | `NetworkUnreachable` | The sync pod has no route to the address, as for an IPv6 address in a cluster of IPv4 | The address of the host and the network of the cluster |
| `False` | `ConnectionTimedOut` | A connection to the port got no answer within 5 seconds: a network policy, a firewall or a host that is down drops it | That the sync pod may reach the host on the port ([network policies](network-policies.md#the-git-host)) |
| `False` | `ProxyRefused` | Only for a Treebind with `spec.agent.network.httpsProxy`: the proxy answered the request to open a connection to the host with anything but success, or closed the connection with no answer | The proxy's own log and rules, and the log of the sync pod, which has the line that it answered ([reaching a Git host](restricted-networks.md#a-proxy-to-the-git-host)) |
| `False` | `OtherReason` | The agent is of another release than the operator and found a cause that the operator does not know | The log of the sync pod |
| `Unknown` | `SyncPending` | No call to the host has ended since the agent started, or the probe could not tell, or the agent is of a release that does not say | Wait for the first call, which comes with the checkout or the first pull |
| `Unknown` | `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated`, `Suspended` | As for `Synced` | See `Synced` |

For a Treebind with `spec.agent.network.httpsProxy` the probe asks the proxy for the host, so the four causes above are the
proxy's, and the messages say "the proxy".

The message names neither the host nor its address, because everyone who can read the Treebind reads it: the `reachability`
of [the report](#what-the-report-holds) and the log of the sync pod do. The probe runs only after a try that failed, so no
more often than the agent asks the host, and never while a call runs: a call that hangs is ended by its own deadline first
(2 minutes for `ls-remote`, which asks first), and the probe comes after it. Any later call that gets an answer makes it
`True` again. Without a proxy the probe goes straight to the host, as Git does, and with the proxy of the Treebind it asks the
proxy for the host. A certificate that the agent does
not trust is not a cause of the probe: the connection opens, the condition is `True`, and the check of the step says why the
call failed. The agent keeps what it knows in memory, so after a restart it says `SyncPending` until the first call.

### VolumeRoomLow

Whether the claim is filling up. It is the warning that comes before `InsufficientSpace`, and it changes neither `Synced` nor
`Ready`: a claim with little room left is syncing, and an application that writes to it fails before the sync does
([ADR 0074](adr/0074-the-treebind-says-that-the-claim-has-little-room-left-in-a-condition-of-its-own.md)).

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | `RoomLow` | Less than 10% of the file system of the claim is free, or it was and is not 12% free again. The sync stops when 4 MiB are left | [Make the claim larger or free room on it](git-directory.md#knowing-that-the-claim-is-filling-up). The metrics have the numbers, and say how much of the claim is the history of the Git directory |
| `False` | `RoomEnough` | 12% or more of the claim is free, or it was and has not come below 10% | Nothing |
| `Unknown` | `SyncPending` | The agent has not measured since it started, it is of a release that does not, or the file system of the claim does not say its size | Wait for the first pull. A network file system that says no size stays `Unknown`, and `InsufficientSpace` is what says that it is full |
| `Unknown` | `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated`, `Suspended` | As for `Synced` | See `Synced` |

The message is a fixed sentence and holds no number, so that the status is written when the condition changes and not at every
poll: the numbers are the metrics `treebind_volume_size_bytes`, `treebind_volume_free_bytes` and `treebind_git_directory_bytes`
and the log of the sync pod, which says them in a line `claim has room` when the free share changes by a whole percent, at most
once a minute. The agent measures at every pull, so a change shows within an interval and a poll. Like `FilesLeftOut`, it makes
no event when it turns `Unknown`, or turns `False` from `Unknown`.

### PullsDelayed

Whether the [budget of polls for the Git host](pull.md#a-budget-for-each-git-host) makes the agent wait longer between two
pulls than `spec.sync.interval`. It changes neither `Synced` nor `Ready`: the sync works, and a change of the repository reaches
the volume later
([ADR 0091](adr/0091-the-operator-gives-the-agents-of-a-git-host-a-floor-under-their-pull-interval.md)).

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | `GitHostBudget` | The agent holds a floor above the interval, and the message says both times | Nothing is broken. For a shorter wait, raise the budget of the host, or lengthen the intervals of the Treebinds that use it |
| `False` | `WithinBudget` | The agent pulls at `spec.sync.interval` | Nothing |
| `Unknown` | `SyncPending` | The agent reports no floor, as one of an earlier release does, which the budget does not slow | The image of the agent |
| `Unknown` | `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated`, `Suspended` | As for `Synced` | See `Synced` |

The condition says what the agent holds, which reaches it a minute or two after the operator writes it. Like `FilesLeftOut`, it
makes no event when it turns `Unknown`, or turns `False` from `Unknown`. The metric
[`treebind_sync_effective_interval_seconds`](metrics-and-events.md#metrics) has the interval that the agent pulls at.

### HookFailed

Whether the call of `spec.hooks.postPull`, which tells the application that a pull changed its files, fails. Only a Treebind with
`spec.hooks.postPull` has the condition. It changes neither `Synced` nor `Ready`: the files are on the volume, and the
application may go on with the ones that it read before
([ADR 0094](adr/0094-the-agent-calls-a-service-of-the-namespace-after-a-pull.md)).

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | `HookUnreachable` | The Service gave no answer in HTTP: its name does not resolve, the DNS does not answer, nothing listens on the port, or the connection was closed | The name and the port in `spec.hooks.postPull.service`, whether the Service has endpoints, and whether the application is up |
| `True` | `HookTimedOut` | No answer within `spec.hooks.postPull.timeout` | A [network policy](network-policies.md) that drops the connection, or an application that takes longer, which needs a longer timeout |
| `True` | `HookUnauthorized` | The application answered 401 or 403, or the Secret is not there, has no such key or holds what cannot be sent, and nothing was sent | The Secret of `spec.hooks.postPull.auth`. A Secret that is made or changed later reaches the agent within a minute or two, and is used at the next call |
| `True` | `HookRefused` | The application answered with another status that is not 2xx | The path and the method, and the files: an application answers so when it cannot read them. No redirect is followed |
| `True` | `HookNotRun` | The agent could not make the call: it could not read or write on the volume what the application is to be told, or could not check that it is the only writer | `Synced` and `VolumeRoomLow` |
| `True` | `OtherReason` | The agent is of another release and gives a cause that the operator does not know | The log of the sync pod |
| `False` | `HookSucceeded` | Nothing is waiting to be told: the last call was answered with a 2xx status, or no pull has changed a file for it since `spec.hooks.postPull` was set | Nothing. A wrong Service or Secret shows at the first pull that changes files |
| `Unknown` | `SyncPending` | The agent has not come to it since it started | `Synced` |
| `Unknown` | `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated`, `Suspended` | As for `Synced` | See `Synced` |

The agent makes a call that failed again after 10 seconds, and then after a wait that doubles to 5 minutes, until one goes
well, also after the sync pod was replaced. A pull that changes files makes it at once. The message is a fixed sentence for
the reason: what the application answered is in the field `hook` of [the report](#what-the-report-holds) and in the log of the
sync pod, because everyone who can read the Treebind reads its conditions. Like `FilesLeftOut`, it makes no event when it turns
`Unknown`, or turns `False` from `Unknown`.

### VolumeReady

Whether the volume can hold a checkout safely. The operator writes it in the same pass as `Ready`, from the claim, which it
reads at every pass, and from `Synced`, whose reason is the one of the check of the volume that failed
([ADR 0057](adr/0057-the-treebind-refuses-a-volume-that-cannot-hold-a-checkout-safely.md),
[storage that is refused](storage-support.md#storage-that-is-refused)).

| Status | Reason | Means | What to check |
| :-- | :-- | :-- | :-- |
| `True` | `VolumeChecked` | The claim lets the sync pod write to it, and the agent has gone past its checks of the volume to a later step | Nothing |
| `False` | `ClaimNotFound` | The claim of `spec.target.claimName` is not there. No sync pod is made until it is, and the operator looks again about every 30 seconds | The name of the claim, and its namespace, which has to be the Treebind's |
| `False` | `ReadOnlyClaim` | The claim asks only for `ReadOnlyMany`, and the agent writes to the volume. No sync pod is made | Use a claim that asks for `ReadWriteOnce` or `ReadWriteMany` ([access modes](storage-support.md#access-modes-and-where-the-sync-pod-runs)) |
| `False` | `ReadWriteOncePodClaim` | The claim asks for `ReadWriteOncePod`, which lets only one pod use it, so the sync pod and the application cannot both. No sync pod is made for it | Use a claim that asks for `ReadWriteOnce`, or run the sync container in the application's pod with `spec.placement.mode: sidecar` ([ReadWriteOncePod](storage-support.md#readwriteoncepod)) |
| `False` | `BlockVolume` | The claim asks for `volumeMode: Block`, a raw device with no file system, and the agent works on the files of a directory. The kubelet does not start a pod that mounts such a claim as a directory, as the sync pod would, so no sync pod is made | Use a claim of `volumeMode: Filesystem`, the default ([storage that is refused](storage-support.md#storage-that-is-refused)) |
| `False` | `MountPathInvalid`, `NotMounted`, `ObjectStoreVolume`, `NotWritable`, `ReadOnlyVolume`, `WriteFailed`, `InsufficientSpace`, `GitDirUnsafe`, `NoExclusiveCreate`, `NoAtomicRename`, `TimedOut` | A step of the sync failed for a cause of the volume: the reason of `Synced`, which is the one of the check that failed. `InsufficientSpace` and `GitDirUnsafe` can come from a later step too | The check of the same name in the report, and the page that [the table of reasons](recovering-from-a-conflict-or-a-rejected-push.md#which-section-deals-with-a-reason) names |
| `Unknown` | `ClaimUnreadable` | The operator could not read the claim, and tries again | The log of the operator, and `Ready`, which says `ReconcileFailed` when no sync pod could be made for it or when the operator may not read claims |
| `Unknown` | `SyncPending` | The agent has not got past its checks of the volume since it started, or it has and no later step has passed or failed yet | Wait, as for `Synced` |
| `Unknown` | `SyncFailed` | A step failed with a reason that this release of the operator does not define, so it cannot tell whether the volume is the cause | The log of the sync pod |
| `Unknown` | `AwaitingAgentReport`, `AgentUnreachable`, `AgentOutdated` | As for `Synced`. `AwaitingAgentReport` is also what a `Synced` of an earlier generation gives | See `Synced` |
| `Unknown` | `Suspended` | The Treebind has [`spec.suspend`](#a-suspended-treebind). Nothing is said of the claim before the pause ends, so it can be taken away and made again meanwhile | Nothing |

The claim comes first: a claim that is refused makes `VolumeReady` `False` whatever `Synced` says, unless the Treebind is suspended. A Treebind whose sync
objects were made before its claim was refused, as one that synced before the upgrade to the release that refuses such a
claim, keeps them: they are kept up to date, the message of `VolumeReady` says that they are kept, and an event warns. Delete
the StatefulSet `<name>-sync` to stop that sync pod: the operator makes no new one while the claim is refused.

### The claim in `status.volume`

`status.volume` says what storage the sync runs on, as the operator last read the claim of `spec.target.claimName`, so that
whoever may read the Treebind sees it there. The operator writes it in the same pass and the same write as `VolumeReady`, but
for `fsType`, which it writes from the report of the sync agent when it polls it, and a user never sets it
([ADR 0064](adr/0064-status-volume-says-what-storage-a-sync-runs-on-and-a-claim-of-volumemode-block-is-refused.md)).

```sh
kubectl get treebind <name> -o jsonpath='{.status.volume}'
```

For a claim of the class `standard` that is bound to a volume of 10 GiB of the CSI driver `ebs.csi.aws.com`, with a file
system of ext4, it prints:

```
{"accessModes":["ReadWriteOnce"],"capacity":"10Gi","driver":"ebs.csi.aws.com","fileEvents":"All","fsType":"ext4","scanInterval":"30s","storageClassName":"standard"}
```

| Field | What it says |
| :-- | :-- |
| `accessModes` | The access modes that the claim asks for, its `spec.accessModes`, each once |
| `storageClassName` | The storage class that the claim names, its `spec.storageClassName`. It is absent when the claim names none, and empty when it names `""`, which binds it only to a volume that has no class |
| `capacity` | The size of the volume that the claim is bound to, its `status.capacity.storage`, which can be more than the claim asks for. It is absent while the claim is not `Bound`, as when its volume is lost |
| `driver` | The driver of the volume. For a claim that is `Bound`, the CSI driver of its PersistentVolume, `spec.csi.driver`. For a volume of a plugin that is built into Kubernetes, the CSI driver that Kubernetes marked it as migrated to, in the annotation `pv.kubernetes.io/migrated-to`, or else the kind of the volume, such as `nfs`, `hostPath` or `local`. While the claim is `Pending`, the provisioner of its storage class. It needs the optional role that lets the operator get PersistentVolumes and StorageClasses ([read volumes and storage classes](rbac.md#read-volumes-and-storage-classes-optional)) |
| `fsType` | The type of the file system of the volume, as the mount table of the sync agent shows it, such as `ext4`, `xfs`, `nfs4` or, for a FUSE file system that gives a subtype, `fuse.sshfs`. It comes from the [report](#what-the-report-holds) of the agent, and needs no role |
| `scanInterval` | The longest that the sync agent waits between two looks for files that changed on the volume: `30s`, and longer, `1m0s`, `2m0s` or `5m0s`, on a volume where file events do not cover every writer and a look is slow ([what the answers change](storage-support.md#what-the-answers-change)). It comes from the report, as `fsType` does, and is absent for a Treebind that only pulls |
| `fileEvents` | Which writes of the volume the file events of the sync pod cover: `All`, `ThisNodeOnly` for a volume that another node can write or of which this is not known, where only a look finds the writes of the others, or `None`, for a volume that delivers no events or when the sync pod could not set up its watcher. Absent as `scanInterval` is |

A claim that is refused is described too: `VolumeReady` says whether the claim is taken, and `status.volume` what it is.
`status.volume` is absent while the claim is not there, and a read of the claim that fails leaves it as it was, while
`VolumeReady` says `ClaimUnreadable`. Nothing watches the claim, so a bind or a resize shows at the next pass of the operator:
within about 30 seconds while the sync pod is not ready, and otherwise, also during a pause, within about 5 minutes.

`driver` is absent without the optional role, and while no driver is known: a claim that is not bound and names no class or the
class `""`, a
class of `kubernetes.io/no-provisioner`, whose volumes are made by hand, a claim whose volume is lost, and a volume or a class
that is not there. Nothing else of the PersistentVolume or the StorageClass is copied: no volume handle, attributes, server,
path or node affinity, and no parameters of the class, because whoever may read the Treebind reads its status. The operator
remembers the driver of a volume for an hour, the provisioner of a class for 5 minutes and that a volume or a class is not there
for a minute, so a claim that stays bound costs no call more than the read of the claim, and a class that is made again with
another provisioner shows within 5 minutes. A volume that is deleted and made again under its name, of another driver, can show
the old driver for up to an hour, unless a pass sees its claim `Lost` in between. A read
that fails for another cause than a missing right or a missing object leaves `driver` as it was
([ADR 0065](adr/0065-status-volume-names-the-driver-of-the-volume-and-the-optional-role-that-reads-it-only-gets.md)).

`fsType` is absent until the operator has read a report that has it, so also while no sync pod has answered yet, before the
agent's `Mount` check has found the mounted volume, and with a sync agent of an earlier release. A report without it, and a
sync pod that stops answering, leave it as it was, and it goes when the claim does, with the rest of `status.volume`. A claim
that is `Pending` or of `volumeMode: Block` has none, since no sync pod has a file system of it mounted. The
operator polls the agent about every 30 seconds, so it shows at the next poll. A claim that is deleted and made again between
two passes of the operator, and bound again by the next one, can show the type of the old volume until the new sync pod
reports. Nothing else of the mount is
reported, neither its source, which can name a storage server, nor its options. A type that is not printable ASCII with no
space, or is longer than 263 characters, is left out
([ADR 0066](adr/0066-status-volume-gets-the-type-of-the-file-system-from-the-sync-agents-mount-table.md)).

### Ready

`kubectl get treebind` shows the message of `Ready` in its last column. The message names the reason of a `Synced` that is `False` for the
current spec, whatever `Ready` is, so you see what is wrong without a second command:

```
NAME      READY   SYNCED   CONFLICT   AGE   STATUS
site      True    True     False      9d    1 of 1 sync pods ready
wiki      True    False    False      9d    1 of 1 sync pods ready, but Synced is False: FetchFailed
reports   False   False    False      2m    0 of 1 sync pods ready, and Synced is False: AuthenticationFailed
```

What the sync pod itself says of the cause comes before that, as when no node has room for it. The reasons are in [the table of `Synced`](#synced).

While `VolumeReady` is `False` and no sync pod is ready, `Ready` is `False` with `VolumeNotReady`, and the message names the
reason of `VolumeReady`: `No sync pod is made while VolumeReady is False: ReadOnlyClaim` for a claim that is refused, and
`0 of 1 sync pods ready, and VolumeReady is False: NotWritable` for a volume that the agent refused. It says why better than
`SyncPodNotReady`, `SyncPodUnschedulable` or `SyncPodOOMKilled` would. A sync pod that is ready, as one that was kept for a
claim that is refused now, keeps `Ready` as the rest of this section says.

When the sync pod is ready, `Ready` is `False` with the reason `NotSynced` only when `Synced` is `False` for the current spec
and its reason is one that a person puts right. For the reasons that the sync puts
right by itself `Ready` stays `True`, while `Synced` says them once they have lasted four intervals, because `Ready` is what
`kubectl wait` and the health checks of a GitOps controller act on, and a Git host that is down should not turn every Treebind
that uses it not ready ([ADR 0030](adr/0030-the-agent-is-ready-after-its-first-pull-and-stays-ready-while-it-runs.md)).

| Reason of `Synced` `False` | `Ready` |
| :-- | :-- |
| `FetchFailed`, `PushFailed` | Stays `True`: the Git host did not answer, and the agent asks again with a wait that grows. `Synced` says them once the step has failed with them for four intervals, 2 minutes with the default ([`Synced`](#synced)) |
| `AuthenticationFailed` | `False` with `NotSynced`: the Git host refused the token, the key or the GitHub App, or asked for one that the Treebind does not give. The agent asks again with a wait that grows, and the first try that passes after the Secret is put right clears it ([credentials](credentials.md#when-the-host-does-not-let-the-agent-in)) |
| `HostKeyMismatch`, `HostKeyUnknown` | `False` with `NotSynced`: the known hosts do not have the key that the Git host offered, and a person verifies it before the ConfigMap is changed. The agent asks again with a wait that grows, and the first try that passes clears it ([host keys](host-keys.md)) |
| `CertificateNotTrusted` | `False` with `NotSynced`: the certificate of the Git host does not verify or does not name it, and a person names the authority or puts the certificate right. The agent asks again with a wait that grows, and the first try that passes clears it ([reaching a Git host](restricted-networks.md#a-certificate-of-your-own-authority)) |
| `SigningFailed` | `False` with `NotSynced`: the key of `spec.commit.signing` cannot be used, so the agent commits and pushes nothing, and a person puts the key right. The agent reads it again at the next try, and the first one that passes clears it ([signed commits](local-changes.md#it-signs-what-it-commits)) |
| `VerificationFailed` | `False` with `NotSynced`: the tip of the update is not signed by a key that `spec.repository.verification` lists, or the file of its format cannot be used, so the agent applies nothing (or, for a Treebind of a directory that signs, pushes nothing on top of such a tip), and a person signs the tip or lists the key. The agent reads the files again at the next try, at the interval, and the first one that passes clears it ([it verifies what it pulls](pull.md#it-verifies-what-it-pulls)) |
| `NonFastForward` (a push that the Git host's ref update found the branch moved under counts as one) and `Blocked`, for a Treebind that syncs in both directions | Stays `True`: the next pull brings the commits that the push lacked, and the next scan commits the edit that was in the way of the update. `Synced` says them once the step has failed with them for four intervals, as for `FetchFailed` |
| `PullRequestClosed` | `False` with `NotSynced`: a person closed the [pull request](pull-requests.md) of the agent's branch with no merge, and a person decides what becomes of the changes |
| `PushOutOfScope` | `False` with `NotSynced`: a commit that waits changes a path that the Treebind does not sync, and a person takes the commits that wait off the branch ([recovering](recovering-from-a-conflict-or-a-rejected-push.md#a-push-that-the-agent-refused-a-commit-outside-what-the-treebind-syncs)) |
| `InsufficientSpace` | `False` with `NotSynced`: the claim has to be made larger or have room freed on it. The agent asks again before each write and goes on by itself once there is room ([room on the claim](git-directory.md#room-on-the-claim)) |
| Any other, `SyncFailed` too, and `Blocked` for a Treebind that only pulls | `False` with `NotSynced`: a file, a branch, the volume, a limit of the spec or a rule of the repository has to change |

`Unknown` never makes `Ready` `False`, and neither does a `Synced` of an earlier generation, which is what a change of the spec
leaves in place until the next poll. `Conflict` is not an input: a conflict that cannot be resolved is a failed step, so
`Synced` says its reason, and `Ready` follows that.

A Treebind with `spec.placement.mode: sidecar` has no sync pod, and its `Ready` says what the pods of the application have: `NoAgentPod` when no pod that has the label is alive,
`PodsWithoutSidecar` when one has no agent, which includes a pod that the webhook declined, `SyncPodNotReady` until an agent runs and one has synced, `NotSynced` for the reasons above, and
`SyncPodReady`. `VolumeNotReady`, the reasons of a refusal and `ReconcileFailed` can take the place of these ([the sidecar](sidecar.md#what-you-see)).

#### A suspended Treebind

With `spec.suspend: true` the operator stops the sync pod and keeps everything else, so that nothing of it uses the claim, as
[the guide to the pause](suspend.md) shows. `Ready` says when that is so
([ADR 0096](adr/0096-a-suspended-treebind-has-no-sync-pod-and-says-when-its-claim-is-free.md)):

| `Ready` | Reason | Means | What to do |
| :-- | :-- | :-- | :-- |
| `False` | `Suspending` | The sync pod is not gone yet, and can still write to the claim. Or the Treebind was in the mode [`sidecar`](sidecar.md#pausing-the-sync) before, and a pod of the application still has the agent. The message names the pods | Wait: the agent finishes the step that it is in. If it lasts, `kubectl describe pod <name>-sync-0` says why. A pod on a node that does not answer stays, because nobody knows whether it still writes ([node loss](node-loss-and-drain.md)). Restart the pods of the application that the message names |
| `False` | `Suspended` | The sync pod is gone, and nothing of this Treebind uses the claim. The operator has asked the API server for the pods, and not its cache | Nothing. It syncs again when `spec.suspend` is taken off |

Both come before anything that is wrong with the spec, the claim or the Service, which is said when the pause ends. `ReconcileFailed`
comes before both: the operator could not stop the sync pod, or could not find out whether it is gone, so the claim may be in use. From the
start of the pause `Synced`, `Conflict`, `VolumeReady` and the other conditions of this page are `Unknown` with `Suspended`, and when it ends
the ones that come from the agent say `AwaitingAgentReport` until the first report, as for a new Treebind. `status.lastSyncedCommit` and
`status.lastSyncTime` stay as they are.

### Upgrading the operator

A sync pod is replaced when its pod template changes. The template is made from the spec of the Treebind, the agent image,
and a few settings of the operator: `AGENT_ARBITRARY_USER_ID`, and the issuer and the service account of the operator's
token (`--status-issuer`, `--status-subject`, and the name of the service account that the chart gives the operator). It
carries no version of the operator, so an upgrade replaces a sync pod only when one of those changes. A release changes the
agent image, so every sync pod is replaced once at an upgrade. A release changes the template itself only on purpose, and
its notes say so: a test holds the templates of a few Treebinds byte for byte.

**A new address after `0.1.0-beta.1`.** The chart and the images of the releases up to `0.1.0-beta.1` are at `ghcr.io/mohanedmoh`,
where they stay, and those of the later releases are at `ghcr.io/treebind`. Do not give `helm upgrade` the flag `--reuse-values`
at the upgrade from one of the first to one of the later ones: it keeps the `values.yaml` of the chart before, so the operator is
given the old address with the new version, where there is no image. Its new pod cannot pull, the pods before run on, and Helm
calls the upgrade done unless it has `--wait`. With the webhook of the [sidecar](sidecar.md) on, a pod made then gets no agent,
because the new chart takes away the path that the pods before answer. Give `--reset-then-reuse-values` instead, which keeps the
values that you set, takes the others from the new chart, and also mends such an upgrade. Or set `manager.image.repository` to
`ghcr.io/treebind/treebind-operator` and `agent.image.repository` to `ghcr.io/treebind/treebind-agent`. A repository that you
set yourself, such as a mirror or a pinned digest, stays as it is with either flag, so change it too. To change a value of a
release up to `0.1.0-beta.1` without upgrading it, name the chart `oci://ghcr.io/mohanedmoh/charts/treebind`.

**A few at a time.** A change that the spec of a Treebind did not make, such as the new agent image of an upgrade or a new
setting of the operator, replaces at most 1 sync pod at a time, or the number that `agent.maxUnavailable` of the chart sets
(`--agent-max-unavailable`, or `AGENT_MAX_UNAVAILABLE`, of the operator). The next one is replaced when the new pod is ready,
which is after its first pull ([the probes](#the-probes)), or when it is not ready 5 minutes and its sync interval after it
was made, counting at most 10 minutes of the interval, so that a Treebind that pulls once a day does not hold back the
others for a day: then the operator records the `Warning` event `SyncPodReplacementLate` on its Treebind and goes on without it, so
that one Treebind whose repository does not answer does not hold back the others. Each replacement is the `Normal` event
`SyncPodReplacementStarted` ([events](metrics-and-events.md#the-events-of-a-sync-pod-that-the-operator-replaces-for-a-change-of-its-own)).
A sync pod takes about its sync interval and a minute to be replaced, so with the default of 1 an upgrade of 100 Treebinds
that pull every 30 seconds takes about an hour or two. Raise it for a faster upgrade, as with
`helm upgrade ... --set agent.maxUnavailable=5`, or to a number above the count of your Treebinds to replace every sync pod
at once, as the releases before did.

While a Treebind waits, its sync pod runs on with the agent image and the settings before, and nothing of its sync changes:

- `Ready` stays `True`, and its message says that a change of the operator's own waits to replace the sync pod, and how
  many are replaced at a time.
- `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed` and `HookFailed` go on saying what the pod reports, and not `AgentOutdated`: the
  template that it runs is of the current spec. The annotation `treebind.example.org/template-generation` of the
  StatefulSet `<name>-sync` names the generation of the Treebind whose spec its template is of. At the upgrade from a
  release older than 0.0.1-alpha.6, whose templates are others, the operator cannot tell that, and a Treebind that waits
  says `AgentOutdated` until its turn.
- A change of its spec is applied at once, with the new image, and so is the change of a Treebind whose sync pod is not
  ready, which takes no sync away. A new Treebind gets its sync pod at once. None of them counts, but a change of the spec
  of a Treebind whose sync pod is being replaced for the operator's change goes on counting until the new pod is ready: it
  carries that change too.
- A [suspended](#a-suspended-treebind) Treebind has no sync pod to replace. The upgrade leaves it alone, and its sync pod starts with
  the new template when the pause ends, with no wait. One that is suspended while its sync pod is being replaced stops counting.

A new issuer or service account of the operator's token (`--status-issuer`, `--status-subject`, or another name of the
chart's service account) replaces every sync pod at once: an agent checks the token against the ones of its template, so a
pod that waited for its turn would refuse the operator, and its Treebind would say `AgentUnreachable` until then.

The operator keeps what it replaces on the StatefulSets (the annotation `treebind.example.org/replacing-until`), so an
operator that restarts, or another replica that takes the lead, goes on where the one before stopped. To see which sync
pods are being replaced:

```sh
kubectl get statefulsets -A -l app.kubernetes.io/managed-by=treebind-operator \
  -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,IMAGE:.spec.template.spec.containers[0].image,REPLACING-UNTIL:.metadata.annotations.treebind\.example\.org/replacing-until'
```

The rest of this section is about the upgrades to the releases that changed the template or the API.

Every sync pod is replaced once when the operator is upgraded to the release that writes these conditions. The pod template
gains the variable `TREEBIND_TEMPLATE_HASH`, the hash of the rest of the template, which the agent reports so that the operator
can tell a report of the current spec from one of the spec before. While a pod is replaced `Ready` says `SyncPodNotReady`, and
`Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed` and `HookFailed` turn `Unknown` until the new pod has pulled: with `AgentOutdated` while the operator reads the old pod,
and with `SyncPending` once it reads the new one. After that no pod is replaced for a change that the agent does not see, such as
writing out `mountPath: /work`, which is the default.

A setting of the operator that changes the pod template of every Treebind replaces every sync pod once too, a few at a
time as above: a new agent image, and turning `AGENT_ARBITRARY_USER_ID` (the chart value `agent.arbitraryUserID`) on or off
([any user ID](pod-security.md#any-user-id)).

The operators before this release accepted `spec.agent` and ignored it. From this release on it applies
([the overrides](pod-security.md#the-overrides-of-specagent)), so a Treebind that sets any field of it but `resources.claims`, and
`fsGroup`, which a later release applies (below), gets a new pod template at the upgrade, and its sync pod is replaced:

- A `runAsUser` that is not 65532 runs the new pod as that user, with the `passwd` init container. On a claim that the agent
  used before as 65532 the agent refuses its state directory with `GitDirUnsafe`
  ([when the user ID changes](pod-security.md#when-the-user-id-changes)). The init container needs an agent image of this
  release or newer, which `helm upgrade --reuse-values` and a pinned `agent.image` or `AGENT_IMAGE` do not give.
- `runAsUser: 0` turns `Ready` `False` with `UnsupportedAgentUser`, and the old pod is left running.
- A label value that a label cannot have is refused by the API server: `Ready` turns `False` with `ReconcileFailed`, and the
  old pod runs on.
- A priority class that does not exist is refused only when the new pod is made: the old pod is gone, no new one is made, and
  the events of the StatefulSet say `FailedCreate`.

From the release that writes `VolumeReady` on, the operator refuses a claim that is not there, asks only for `ReadOnlyMany` or
asks for `ReadWriteOncePod`, and the agent refuses an object store and a volume that fails its probe
([storage that is refused](storage-support.md#storage-that-is-refused)):

- A Treebind whose sync pod the operator made before keeps it, whatever the claim, and it is kept up to date:
  `VolumeReady` is `False` with the reason, and an event warns. `Ready` follows the sync pod as before.
- The new agent of the upgrade checks the volume when it starts. On an object store that it knows, or a volume that fails its
  probe, it writes nothing and the sync stops: `VolumeReady` and `Synced` are `False` with the reason, and `Ready` is `False`
  with `VolumeNotReady`. Such a volume could lose commits or let two agents write at once, so this is not kept running. The
  files on the volume are left as they are.

Read `spec.agent` of your Treebinds before the upgrade: `kubectl get treebinds -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}: {.spec.agent}{"\n"}{end}'`.

The chart of 0.0.1-alpha.5 and before took any value and ignored what it did not read. From this release on Helm refuses a
key that the chart does not have, such as a mistyped one, and a value of the wrong type, such as `"true"` in quotes for
`metrics.secure`. An upgrade whose values have one is refused and names it, and the release stays as it was. The values of
the release before are among them when you give the upgrade none of your own, or give it `--reuse-values` or
`--reset-then-reuse-values`. With `--reuse-values`, setting the key to `null` does not take it away. Write the values of
the release to a file, remove or correct in it what the message names, and upgrade with that file and `--reset-values`:

```sh
helm get values treebind --namespace treebind-system -o yaml > treebind-release-values.yaml
helm upgrade treebind oci://ghcr.io/treebind/charts/treebind --version <version> \
  --namespace treebind-system --reset-values -f treebind-release-values.yaml
```

From the release that applies `spec.agent.fsGroup` on, every sync pod sets `fsGroupChangePolicy: OnRootMismatch`, so every
sync pod is replaced once at the upgrade, a few at a time as above, with a pinned agent image too. The policy matters only to
a pod that has an `fsGroup`: on a volume to which Kubernetes applies it, the kubelet then walks the claim only while its root
does not have the group, and not at every start of the sync pod, as it did where the platform gives the pod an `fsGroup`, such
as OpenShift ([ADR 0061](adr/0061-the-operator-applies-spec-agent-fsgroup-and-every-sync-pod-says-onrootmismatch.md)). A
Treebind that sets `spec.agent.fsGroup`, which the operators before reported in `SpecSupported` and ignored, gets the group
at the upgrade. On a volume that applies it, the first mount of its new sync pod walks the whole claim, the pod does not start
until the walk is done, and the agent then takes `.treebind` back
([what the volume needs](pod-security.md#what-the-volume-needs)).

From the release that gives the sync container a request of 128Mi of ephemeral storage on, every sync pod is replaced once
at the upgrade, a few at a time as above, with a pinned agent image too; at an upgrade from a release before the one that sets
`OnRootMismatch`, that is one replacement for both. The `passwd` init container gets the request as well. Where the namespace
or the node does not take the request, the new pod is not made or not placed, and the sync stops until the Treebind sets
what [the resources of the sync pod](pod-security.md#the-resources-of-the-sync-pod) says for that case:

- a ResourceQuota of `requests.ephemeral-storage` with less than 128Mi left, a LimitRange with a `min` of ephemeral storage
  above 128Mi, or one whose `maxLimitRequestRatio` its default limit breaks: `FailedCreate` in the events of the
  StatefulSet, and a `requests.ephemeral-storage` that fits mends it;
- a LimitRange with a default limit or a `max` of ephemeral storage below 128Mi: `FailedCreate` as well, and a
  `limits.ephemeral-storage` that fits mends it, which lowers the request. A limit below what the node keeps of the log, about
  22 MiB with the kubelet's defaults, gets the pod evicted;
- a node without local storage capacity isolation, such as one of kind on rootless Docker or Podman: the pod stays `Pending`
  with `SyncPodUnschedulable` and `Insufficient ephemeral-storage`, and a `requests.ephemeral-storage` of `"0"` mends it,
  unless a LimitRange of the namespace has a `maxLimitRequestRatio` of ephemeral storage, which refuses a request of 0.

Look for such LimitRanges and quotas before the upgrade, with `kubectl get limitranges,resourcequotas -A -o yaml`. On GKE
Autopilot, which makes the limit of ephemeral storage equal to the request, the sync pod now has 128Mi of both instead of the
1 GiB that Autopilot gave it ([ADR 0062](adr/0062-the-sync-container-requests-ephemeral-storage-for-its-log-and-has-no-limit-of-it.md)).

From the release that adds `spec.agent.seLinuxOptions` and `spec.agent.seLinuxChangePolicy` on, a Treebind can give its sync
pod the SELinux level and the change policy of the application's pod
([settings per distribution](pod-security.md#settings-per-distribution)). The pod template of a Treebind that sets neither does
not change, so the fields replace no sync pod at the upgrade. A Treebind that sets a level, a type or a policy gets a new
template, and its sync pod is replaced once; `seLinuxOptions: {}` changes nothing. The CRD refuses an SELinux user, a role, a
type that the `baseline` Pod Security level does not allow, and a policy other than `MountOption` and `Recursive`, an empty
one too
([ADR 0063](adr/0063-the-sync-pod-takes-its-selinux-options-and-change-policy-from-spec-agent.md)).

From the release that writes `status.volume` on, the operator describes the claim of every Treebind in its status at its first
pass after the upgrade ([the claim in `status.volume`](#the-claim-in-statusvolume)). The pod template does not change, so no
sync pod is replaced for it. The same release refuses a claim of `volumeMode: Block`, which the kubelet does not mount as a
directory, so a sync pod made for one never started: such a Treebind gets `VolumeReady` `False` with `BlockVolume`, and an
event warns. It keeps its sync objects, as a Treebind whose claim is refused does, and its StatefulSet `<name>-sync` can be
deleted to take away the sync pod
([ADR 0064](adr/0064-status-volume-says-what-storage-a-sync-runs-on-and-a-claim-of-volumemode-block-is-refused.md)).

From the release that writes `status.volume.driver` on, an operator that has the optional role to read volumes and storage
classes names the driver of the volume of every Treebind at its first pass after the upgrade, and the role grants `get` alone
where it granted `get`, `list` and `watch`. An operator without the role writes no `driver`, and changes nothing else. The pod
template does not change, so no sync pod is replaced for it
([ADR 0065](adr/0065-status-volume-names-the-driver-of-the-volume-and-the-optional-role-that-reads-it-only-gets.md)).

From the release that holds the pulls of a Git host to a budget on, the sync pod mounts a second file of the ConfigMap of
its keys, the floor under its pull interval, and is told where it is, so every sync pod is replaced once at the upgrade, a
few at a time (above), as at every release that changes the agent image. A sidecar gets the file when its application's pods
are made again. An operator of an earlier release writes no floor, and an agent of an earlier release reads none and pulls at
`spec.sync.interval`, though the operator counts it as if it held its floor
([ADR 0091](adr/0091-the-operator-gives-the-agents-of-a-git-host-a-floor-under-their-pull-interval.md)).

From the release that writes `status.volume.fsType` on, the sync agent reports the type of the file system of its volume. A
Treebind gets `fsType` once its sync pod runs the new agent, which the upgrade replaces a few at a time (above), and at the
first poll of it. An agent of an earlier release, as one of a pinned `agent.image` or `AGENT_IMAGE`, reports none, and its
Treebind has no `fsType`. An operator of an earlier release ignores the field of a newer agent. The pod template does not
change for it
([ADR 0066](adr/0066-status-volume-gets-the-type-of-the-file-system-from-the-sync-agents-mount-table.md)).

## The cluster has to allow the call

The operator calls the sync pod on port 8080, and an agent in the pods of an application on port 18080 ([the sidecar](sidecar.md#the-network)). In a namespace with a default-deny
network policy, or in a service mesh that does not let the call through, that call
fails, and the condition says `ConnectionFailed` after 3 minutes. The sync itself is
not affected, and the logs and metrics of the sync pod keep working.
[Network policies and service meshes](network-policies.md) has policies that let the
operator in, and the ones that the sync pod needs to reach its Git host, and what to
set for Istio and Linkerd.

## See what the operator sees

The endpoint answers only a token of the operator's service account whose audience is
the Treebind, so a plain request gets 401. To read the report by hand, ask for such a
token and call the pod from a pod in the cluster:

```
TOKEN=$(kubectl -n <operator namespace> create token <operator service account> \
  --audience=<API group of the CRD>/<namespace>/<name> --duration=10m)
# from any pod in the cluster that has curl or wget:
curl -H "Authorization: Bearer $TOKEN" \
  http://<name>-sync-0.<name>-sync.<namespace>.svc:8080/status
```

The agent's probes need no token: `/healthz` and `/readyz` on the same port, which [the next section](#the-probes)
describes.

## The probes

The kubelet asks the sync pod two questions on port 8080 every 10 seconds, with a timeout of 2 seconds, and a probe that
fails three times in a row counts as failed. Neither needs a token and neither says more than its word.

| Probe | Path | Answers 200 | Answers 503 |
| :-- | :-- | :-- | :-- |
| Readiness | `/readyz` | A pull has passed since the agent started, or, for a Treebind that syncs in both directions, a push has worked | Neither has happened yet |
| Liveness | `/healthz` | The loop of the agent has been heard from within what it promised | It has not |

**Ready means the agent has synced.** The first pull that ends `Passed` makes it ready: the checkout was at the tip of the
branch (`UpToDate`), was brought to it (`Advanced`), has commits that the repository does not have yet (`Ahead`), or it and the branch each had commits that the other lacked, and the policy brought them together, a conflict or not (`Resolved`). For a
Treebind that syncs in both directions the first push that works makes it ready as well, whichever of the two comes first,
so a Treebind on an empty repository is ready as soon as its first commit is pushed, and does not wait for a second pull. A
push that is rejected, that fails or that finds nothing to push does not make it ready. The `Pull` and `Push` checks in the
report say `Passed` before the pod is ready, and the agent logs one line when it turns ready. The first pull comes up to one
interval after the checkout ([pulling](pull.md)), and the kubelet sees the agent ready at its next probe, up to 10 seconds
after that. The operator turns the `Ready` condition of the Treebind on when the sync pod is ready, so
`kubectl wait --for=condition=Ready treebind/<name>` waits for the first pull or the first push.
[ADR 0033](adr/0033-the-agent-pushes-the-commits-as-a-fast-forward-and-is-ready-after-its-first-push.md) has the reasons.

**It stays ready while the agent runs.** A pull that fails later (the repository does not answer, a file is in the way,
the branches diverged, the update would remove too many files) does not make the pod not ready, because the files on the
volume are as they were, and a Git host that is down for an hour should not turn every Treebind that uses it
not ready. The `Pull` check says what the last pull found, and `Synced` says it in the Treebind: it turns `Ready` `False` only
for a reason that a person puts right ([below](#ready)). A container that restarts starts not ready, because nothing in its
memory says that the one before it synced, and is ready again after its first pull.

**Alive means the loop is not stuck.** The loop of the agent beats, and each beat says how long it is until the next:
the length of the wait before a pull, a scan or a retry; the timeout of a Git command while one runs; and 5 minutes for the
code between them. `/healthz` answers 503 when the loop has been silent for longer than it promised and a grace of 30
seconds, and the kubelet restarts the container, 20 to 30 seconds later. A long interval, a long wait after failed pulls, a
fetch of a large repository, and a wait for the writer lock that another agent holds are all promised, so none of them is
taken for a stuck loop. A pull that fails, or a volume check that fails, is not either: the loop goes on, and the report
says what failed. An agent that has nothing more to do (no lock, checkout or pulls to run) is alive for good. The log
says `the loop of the agent did not beat within what it promised`, with how late it is, at most once a minute.
[ADR 0030](adr/0030-the-agent-is-ready-after-its-first-pull-and-stays-ready-while-it-runs.md) has the reasons.

| What you see | What it means | What to check |
| :-- | :-- | :-- |
| The pod is `0/1`, and `Ready` is `False` with `SyncPodNotReady`, for less than one interval after it started | The first pull is not due yet | Wait |
| The same, for longer | No pull has passed | The `Pull` check: its reason says what is in the way, and [pulling](pull.md) says what to do |
| The same, with `BranchGone` | The repository has no such branch, or no commit at all yet | Put a commit on the branch, or set `spec.repository.branch` to one that exists. A Treebind that syncs in both directions turns ready by itself when its first commit is pushed |
| The same, and the `Pull` check is `Skipped` with `NotChecked` | The volume, the lock or the checkout has not passed | The check that failed, in the same report |
| There is no sync pod, and `Ready` is `False` with `UnsupportedRepositoryScheme` | `spec.repository.url` has the scheme `http://`, which the agent refuses, so the operator creates no sync pod. The API refuses such an address now, so only a Treebind that was stored with one before has it. A sync pod that the Treebind had is left as it was, and `Synced` says `AgentOutdated` for it | Use an `ssh://` or `https://` address: [the checkout](checkout.md#things-to-know) says why |
| There is no sync pod, and `Ready` is `False` with `GitHubAppHostNotAllowed` | The Treebind uses a [GitHub App](credentials.md#the-hosts-an-app-may-be-used-with), and the host of `spec.repository.url` is not `github.com`, a host under `ghe.com`, or one that the installation names in `agent.githubAppHosts`. The operator creates or changes no sync object, and a sync pod that the Treebind had is left as it was | Ask whoever installed the operator to name the host in `agent.githubAppHosts`, or use a host that is allowed |
| There is no sync pod, and `Ready` is `False` with `GitHubAppNetworkNotAllowed` | The Treebind uses a [GitHub App](credentials.md#the-hosts-an-app-may-be-used-with) and names both `spec.agent.network.httpsProxy` and `spec.agent.network.caBundleConfigMapRef`, which together could read the JWT of the App. The operator creates or changes no sync object, and a sync pod that the Treebind had is left as it was | Leave one of the two out, or ask whoever installed the operator to set `*` in `agent.githubAppHosts` |
| There is no new sync pod, and `Ready` is `False` with `UnsupportedAgentUser` | `spec.agent.runAsUser` is `0`, and the sync pod does not run as root. The operator creates or changes no sync object, and a sync pod that the Treebind had is left as it was and runs on: `Synced` and `Conflict` turn `Unknown` with `AgentOutdated`, since its reports are of the template before | Set another user, or leave `runAsUser` out ([the overrides of the sync pod](pod-security.md#the-overrides-of-specagent)) |
| `Ready` is `False` with `ReconcileFailed`, and the message holds `spec.template` | The API server refused the StatefulSet for what `spec.agent` gives the pod, such as a label value that a label cannot have, or a quantity that it does not take. The message gives its words | The field that the message names, under `spec.agent` |
| `Ready` is `False` with `ReconcileFailed`, and the message holds `spec.placement.appSelector` | The selector is one that Kubernetes does not take, such as one with an unknown operator, `In` with no value or a label value with a space. No sync pod is made or changed | The selector, as the message says ([where the sync pod runs](storage-support.md#access-modes-and-where-the-sync-pod-runs)) |
| `Ready` is `False` with `ReconcileFailed`, and the message holds `PersistentVolumeClaim` | The operator could not read the claim of the Treebind: it may not (`forbidden`), or no sync pod was made yet and the read failed. A sync pod that there is keeps its affinity. `VolumeReady` is `Unknown` with `ClaimUnreadable` | The `get` on `persistentvolumeclaims` in the role of the operator ([permissions](rbac.md#what-it-may-do)), and what else the message says |
| There is no sync pod, and `Ready` is `False` with `VolumeNotReady` | The operator refuses the claim: it is not there, is of `volumeMode: Block`, asks only for `ReadOnlyMany` or asks for `ReadWriteOncePod`. `VolumeReady` says which | [VolumeReady](#volumeready) |
| The pod is `0/1`, and `Ready` is `False` with `VolumeNotReady` | The agent refused the volume, and checks it again with a wait that grows, or the claim was refused after the sync pod was made | `VolumeReady` and the check of the volume that failed in the report ([storage that is refused](storage-support.md#storage-that-is-refused)) |
| The pod stays in `ContainerCreating`, `Ready` is `False` with `SyncPodNotReady`, and `kubectl describe pod` shows `FailedMount` with `conflicting SELinux labels of volume` | Another pod on the node has the claim mounted, and its SELinux level or `seLinuxChangePolicy` is not the sync pod's: where the kubelet mounts the claim with the label of the pod, they cannot use it at once | That the sync pod has the level and the policy of the application's pod ([SELinux](pod-security.md#selinux)) |
| The pod is not there, `Ready` is `False` with `SyncPodNotReady`, and `kubectl describe statefulset <name>-sync` shows `FailedCreate` | The StatefulSet was taken, but its pod was refused when it was made: a priority class that does not exist, a quota, or the pod security admission of the namespace | What the event says. A priority class has to exist before the pod is made |
| The pod is `1/1`, and `Ready` is `False` with `NotSynced` | A step of the sync failed for a reason that a person puts right | `Synced`: its reason and message, then the check of the same name in the report ([`Synced` and `Ready`](#ready)) |
| The container restarts, and `kubectl describe pod` shows `Liveness probe failed: HTTP probe failed with statuscode: 503` | The loop was stuck: a step took longer than it promised, most often a call on a volume that does not answer | The log of the container before the restart (`kubectl logs --previous`), for the line about the loop and how late it was, and the volume |
| The container restarts, and `Ready` is `False` with `SyncPodOOMKilled` | The container was killed for using more memory than its limit, which the message names. Git needed it, for the first checkout of a large repository or for a large file, and every restart is killed again on the same fetch or pull | [Memory and room for a large repository](checkout.md#memory-and-room-for-a-large-repository), [large files](#large-files) |
| The pod is `Pending`, and `Ready` is `False` with `SyncPodUnschedulable` | The scheduler cannot place the sync pod, and the message gives its words. After a drain of the node of a claim of local-path they say `volume node affinity conflict` and `were unschedulable`: only that node can mount the volume, and it is cordoned. Nothing is synced while the pod waits: `AgentUnreachable` says `AgentNotRunning`, and after 3 minutes `Synced` is `Unknown` with `AgentUnreachable` | What the message says no node has. For a drained node, `kubectl uncordon <node>` once it may run pods again ([a planned drain](node-loss-and-drain.md#where-the-new-sync-pod-goes)) |
| The same, and the message says that the pod may only run on the node of a pod that `spec.placement.appSelector` selects | The sync pod has a required pod affinity to the application ([where the sync pod runs](storage-support.md#access-modes-and-where-the-sync-pod-runs)). The scheduler's words follow: `didn't match pod affinity rules` for nodes with no selected pod, and `persistentvolumeclaim ... not found` for a claim that is not there | That a pod that `appSelector` selects runs in the namespace (`kubectl get pods -l <selector> -o wide`), and that its node takes the sync pod: room, taints and `spec.agent.nodeSelector` |
| The application's pod stays in `ContainerCreating` with `Multi-Attach error` after it moved to another node | The sync pod is still on the node it was scheduled to, with the volume mounted. With `appSelector` the operator deletes it once no selected pod is left on that node and one has been on another node for 30 seconds, and the sync pod has run for 2 minutes; the event `SyncPodFollowsApplication` says so ([when the application moves](storage-support.md#when-the-application-moves)) | That no pod that `appSelector` selects is still on the node of the sync pod, terminating included: an old pod of a `RollingUpdate` waits for the new one, so give a Deployment with a `ReadWriteOnce` claim `strategy: type: Recreate`. Without `appSelector`, delete the sync pod (`kubectl delete pod <name>-sync-0`) |
| The pod is `Running`, or `Terminating`, on a node that is lost, and `Ready` is `False` with `SyncPodNodeNotReady` | The node of the sync pod is not ready, and the message names the node and the pod. The pod cannot end there, so it is not replaced. After 3 minutes `AgentUnreachable` is `True` with `ConnectionFailed`, and `Synced` is `Unknown` with `AgentUnreachable` | Bring the node back. If it is shut down, give it the taint `node.kubernetes.io/out-of-service` with the effect `NoExecute`: Kubernetes deletes the pod and makes a new one, which a claim that only that node can mount keeps `Pending` (`SyncPodUnschedulable`). Take the taint away once the node is back. Only for a node that is down: [a node that is lost](node-loss-and-drain.md#a-node-that-is-lost) says how to tell, and what else the taint does |

While the pod is not ready, `kubectl describe pod` shows the event `Readiness probe failed: HTTP probe failed with
statuscode: 503`. That is the probe doing its work and not a fault of its own. A repository that has no commit yet says
`BranchGone` with the words "has no branch ... any more", which is also what a branch that was deleted says.

## Large files

The sync container has a memory limit of 128 MiB unless `spec.agent.resources.limits.memory` sets another
([the overrides of the sync pod](pod-security.md#the-overrides-of-specagent)). Git streams a file larger than 16 MiB between the Git host and the
disk instead of holding it in memory, so a file that is new to the branch needs no more memory for being large: one of 200 MB
syncs with the default limit. A file larger than 16 MiB is not stored as a delta, so every change to it is sent whole on a
push. A change of a large file that a pull brings can need more memory: when the Git host sends the new version as a delta of
the old one, Git builds it in memory from the old one, with about four times the size of the file in all, so with the default limit
such a change works for a file of up to about 25 MB. A larger limit gives Git [more threads](checkout.md#memory), each of which
can be building such a file of its own. When Git needs more than the limit, the container is killed, every restart
is killed again on the same pull, and `Ready` is `False` with the reason `SyncPodOOMKilled` and a message that names the limit.
While no sync pod is ready the operator looks at the pod about every 30 seconds, so `Ready` says it within about half a minute
of the kill, and it names a kill that ended at most 10 minutes before for a container that runs again and is not ready. A later
commit that removes the file does not help, because a pull fetches every commit of the branch. What the first checkout of a
large repository needs, how to raise the limit and how to recognise a kill are in
[memory and room for a large repository](checkout.md#memory-and-room-for-a-large-repository).

## How the keys reach the agent

The agent checks the operator's token against the cluster's public signing keys. The
operator reads them from the API server and writes them to the ConfigMap
`<name>-sync-keys`, which the Treebind owns and which the sync pod mounts. It writes
the keys again when they change and every 10 minutes. When an agent refuses the
token, the operator reads the keys again at once, because that is what a rotation of
the cluster's keys looks like before the new keys have reached the pod. The kubelet
takes about a minute to show a changed ConfigMap in a running pod, so after a
rotation `PollFailing` for a short time is normal.

The same ConfigMap holds `pull-floor`, the least time between two pulls that the budget of
the Git host asks of this agent, `0s` for none. The agent reads it where it reads the keys,
and the operator writes it again when it changes
([ADR 0091](adr/0091-the-operator-gives-the-agents-of-a-git-host-a-floor-under-their-pull-interval.md)).

The operator may create and patch ConfigMaps in every namespace for this, and nothing
else: it reads no ConfigMap and changes only one that the Treebind owns. A ConfigMap
of the name `<name>-sync-keys` that someone else made is left alone, and the
condition says `KeysUnavailable` when that is why the agent refuses the token.

## What the report holds

The report lists the agent's checks, in the order the agent runs them, each with an outcome
(`Passed`, `Failed` or `Skipped`), a reason when it did not pass, and a message. A check that failed has `since` as well:
when it began to fail with its reason, by the agent's clock, over the results of the check that have all failed with that
reason since. It is absent for a check that did not fail and from an agent of an earlier release, and the operator measures it
against `time`, when the agent made the report, to hold a step that puts itself right for four intervals
([`Synced`](#synced)). `Writable`, `GitDir`, `Checkout`, `Pull`, `Commit`, `Push` and `Conflict` can each fail with
`InsufficientSpace`, for a volume with too little [room](git-directory.md#room-on-the-claim). Beside the checks, `fsType` is the type of the file system of the volume, from the
mount that the `Mount` check found, such as `ext4`, with nothing else of that mount. It is absent until the check has found the
mounted volume, and the operator copies it into [`status.volume.fsType`](#the-claim-in-statusvolume). For a Treebind that syncs in
both directions, `localChanges` says how the changes on the volume are found, `scanIntervalSeconds` and `fileEvents`, which the
operator copies into [`status.volume`](#the-claim-in-statusvolume) as `scanInterval` and `fileEvents`. `pullFloorSeconds` is the floor
under the pull interval that the operator gives the agent, in seconds, `0` when there is none, as the agent reads it when the
report is made: the agent waits at least this long between two pulls ([ADR 0091](adr/0091-the-operator-gives-the-agents-of-a-git-host-a-floor-under-their-pull-interval.md)).
It is absent from an agent of an earlier release, and from a pod that is given no floor to read. `leftOut` counts the
changed files that are left out of the commits, by reason ([`FilesLeftOut`](#filesleftout)), and `reachability` is a check
named `Reachability` that says whether the Git host answered, with what the probe found and the host and the address it tried,
and `since` when it failed, as a check has ([`GitHostReachable`](#githostreachable)). It is a field of its own and not one of
the checks, because it is no step of the sync: an operator of an earlier release would take it for a step that failed. `hook` is
such a field too, named `Hook`: how the last call of `spec.hooks.postPull` went, with the commit up to which the application has been
told when it went well, and in `answer` at most 1 KiB of what it answered to one that failed ([`HookFailed`](#hookfailed)). It is absent for a Treebind
that makes no call, and until the agent has come to it. `probe`
is what the agent measured of the volume at its start: `symlinks`, `executableBit`, `case`, `ownEvents` and `otherClientsEvents`
([what the agent measures](storage-support.md#what-the-agent-measures)); it is absent until the volume checks have passed, and
the operator does not read it. `volume` is what the agent measured of the claim
at its last pull, its `sizeBytes`, its `freeBytes` and the `gitDirBytes` of the objects of its Git directory, from which the
operator makes [`VolumeRoomLow`](#volumeroomlow) and the metrics. It is absent until the agent has measured, when the file
system says no size, and from an agent of an earlier release:

| Check | What it is | More |
| :-- | :-- | :-- |
| `Mount` | The claim is a mounted volume | [Pod security](pod-security.md) |
| `Writable` | The agent can write to it | [Pod security](pod-security.md) |
| `GitDir` | The directories where the agent keeps its Git directory are its own and private | [The Git directory](git-directory.md) |
| `Lock` | The agent holds the writer lock of the volume, so that no other agent writes to it. It waits while another holds it | [ADR 0023](adr/0023-the-agent-holds-the-writer-lock-from-before-the-checkout.md) |
| `Checkout` | The checkout of the repository, or of the directory of it that `spec.repository.path` names, is made, or the one that is there is opened, or why not, as `VerificationFailed` for a tip that no listed key signed | [The checkout](checkout.md), [the directory of the repository](repository-path.md) |
| `Pull` | The last pull of the commits that the repository gained: at the tip, advanced, a conflict that it resolved (the `Conflict` check says how), two sides that it brought together with no conflict (how many commits each had, the commit that was made and, when there is one, the ref under `refs/treebind/reconciled/` that keeps the commits of your directory), or why it did not work, for example `TooManyDeletions`, or `VerificationFailed` for an update whose tip no listed key signed. It is skipped until the first pull | [Pulling](pull.md), [the deletion guard](deletion-guard.md) |
| `Changes` | The last scan of your directory for what the application changed: how many files, how many have settled, what is left out, which databases are in use, and what the events of the file system cannot do. Only for a Treebind that syncs in both directions. It is skipped until the first scan | [Local changes](local-changes.md) |
| `Commit` | The last commit of the files that the scans found settled: how many and the short id, which files changed before they could be committed, that there was nothing to commit, or why it failed (`CommitFailed`, `SigningFailed` when the commit cannot be signed, `TooManyDeletions` when [the directory was emptied](deletion-guard.md#when-your-directory-is-emptied), or `TooManyCommits` when the limit of commits in an hour is reached). Only for a Treebind that syncs in both directions. It is skipped until a file settles, and while an update that was cut off waits for a pull to put it right | [Local changes](local-changes.md), [echo loops](echo-loops.md) |
| `PullRequest` | What became of the [pull request](pull-requests.md#what-the-status-says) of the agent's own branch, for a Treebind that makes them: open, merged, closed with no merge, or why a call of GitHub did not work |
| `Push` | The last push of the commits of the checkout: how many and the two ids, that there is nothing to push, or why it failed (`NonFastForward`, also when the Git host found the branch moved while it took the push, `PushRejected` with the words of the host, `PushOutOfScope` for a commit that changes a path that the Treebind does not sync, which the agent did not send, `PushFailed`, `AuthenticationFailed` for a token or a key that the host refused or that has no access to write, `HostKeyMismatch` or `HostKeyUnknown` for a [host key](host-keys.md) that the known hosts do not have). Only for a Treebind that syncs in both directions. It is skipped until the first scan | [Local changes](local-changes.md) |
| `Conflict` | What the last resolution of a conflict between your directory and the repository did: the policy, how many commits each side had, how many files had the winner's version, how many were kept from the other side, the commit that was made and, for `followRemote`, the ref that keeps the commits of the directory. It is `Passed` with the reason `ConflictResolved`, and stays so until the next resolution. A pull that brought the two sides together, with no file that both changed in different ways and none that could not be put on the winner's version, is no conflict: it leaves the check as it was, and the `Pull` check says what it did. Only for a Treebind that syncs in both directions. It is skipped, saying that no conflict has been resolved since the agent started, until a conflict has been resolved. A resolution that could not be made makes it `Failed`, with the reason of the update (`Blocked`, `TooManyDeletions`, `TooManyCommits`, `CaseCollision`, `Refused`, `InsufficientSpace`, `PullFailed`), and the `Pull` check fails with the same reason and a message that says that the conflict was not resolved. The next pull that passes without a conflict, one that brings the two sides together with no conflict included, puts the check back to what it said before: the last resolution, or `Skipped`. It does not change whether the agent is ready, and the operator derives the `Conflict` condition from it | [Conflicts](conflicts.md) |

A check that cannot be tried because one before it failed, or that waits, is `Skipped`, with the reason
`NotChecked` and the check that failed in the message. The operator shows what the checks say of the
sync as the conditions `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed` and `HookFailed` ([above](#what-synced-and-conflict-say)). The checks themselves,
with their messages, which name files and quote the Git host, are in the report and in the agent's log.
