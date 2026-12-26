# The agent in the pods of the application (`placement.mode: sidecar`)

By default Treebind runs one sync pod beside the application ([where it runs](storage-support.md#access-modes-and-where-the-sync-pod-runs)).
With `spec.placement.mode: sidecar` it makes no sync pod at all: the agent runs as a container in the pods of the application, and
a webhook of the operator puts it there when the pod is made. This page says when to choose it, what you write, what the
operator adds to the pod, what happens with several pods, and what to do when a pod gets no agent.

## When to use it

- **The claim is `ReadWriteOncePod`.** Only one pod of the cluster can use such a claim, so a sync pod and the application cannot
  both. The sync container has to be in the pod that uses the claim ([ReadWriteOncePod](storage-support.md#readwriteoncepod)).
- **The sync should live and die with the application's pod**, as for a Job, or when you would rather not have a pod of the
  operator's making beside yours.

Otherwise the standalone mode is simpler: nothing in your pods changes, and the operator replaces the sync pod itself when
it upgrades. In sidecar mode the agent is part of the pod from the day that it is made, so a new agent image reaches a pod
only when the pod is made again.

## What you write

The Treebind changes in one field. Everything else is as for any Treebind, and `spec.target.claimName` is the claim that the pods
mount:

```yaml
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: dashboards, namespace: apps}
spec:
  repository:
    url: ssh://git@git.example.com/acme/dashboards.git
    branch: main
    auth:
      sshKeySecretRef: {name: dashboards-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: git-known-hosts, key: known_hosts}
  target:
    claimName: dashboards-data
    subPath: dashboards
  sync:
    direction: bidirectional
  placement:
    mode: sidecar
```

The author of the pod asks for the agent with a label on the pod template, whose value is the name of the Treebind, and mounts
the claim as the application does. A Deployment:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata: {name: dashboards, namespace: apps}
spec:
  replicas: 1
  strategy: {type: Recreate}      # a ReadWriteOncePod claim is used by one pod, so the new pod waits for the old one to go
  selector:
    matchLabels: {app: dashboards}
  template:
    metadata:
      labels:
        app: dashboards
        treebind.example.org/treebind: dashboards     # the name of the Treebind
    spec:
      containers:
      - name: app
        image: registry.example.com/dashboards:1.4
        volumeMounts:
        - {name: data, mountPath: /var/lib/dashboards, subPath: dashboards}
      volumes:
      - name: data
        persistentVolumeClaim: {claimName: dashboards-data}
```

A Job is the same, with the label on the pod template of the Job:

```yaml
apiVersion: batch/v1
kind: Job
metadata: {name: import, namespace: apps}
spec:
  template:
    metadata:
      labels:
        treebind.example.org/treebind: dashboards
    spec:
      restartPolicy: Never
      containers:
      - name: import
        image: registry.example.com/importer:1.0
        volumeMounts:
        - {name: data, mountPath: /var/lib/dashboards, subPath: dashboards}
      volumes:
      - name: data
        persistentVolumeClaim: {claimName: dashboards-data}
```

The label is how the pod asks, and nothing in the Treebind picks pods: someone who may create a Treebind cannot put a container
into the pods of other people. The webhook looks for the Treebind of that name **in the namespace of the pod**, and does
nothing for a pod whose Treebind is not in sidecar mode. A pod names one Treebind, and a second label is not looked at.
A pod that is not in a namespace that the webhook is called for gets nothing and no warning: not the namespace of the operator, and not `kube-system`,
and with an operator that is limited to namespaces, only the ones it serves ([installing the webhook](#installing-the-webhook)).

The operator has to be installed with the webhook, which is off by default ([installing the webhook](#installing-the-webhook)).

## What the operator adds to the pod

When the pod is made, the webhook adds:

- An init container `treebind-passwd`, which writes the passwd entry for the user that the pod runs as, because ssh refuses to run for a
  user that has none ([ADR 0042](adr/0042-the-sync-pod-can-write-a-passwd-entry-for-its-user-in-an-init-container.md)).
- An init container `treebind-agent` with `restartPolicy: Always`, which is what Kubernetes calls a native sidecar. Both go
  before the init containers that the pod has, so the agent runs while they do. It starts before the application and does not
  wait for the sync, it is stopped after the application's containers, and it does not keep the pod of a Job from completing.
  Kubernetes 1.35 to 1.37, the versions that Treebind supports, all have it.
- Volumes whose names begin with `treebind-`, for the keys and the files that the agent needs. The claim is mounted from the
  volume that the pod has for it.

The webhook is built never to deny a pod and never to wait for the sync, but the pod does wait for two things of the agent: its image has to
be pulled, with the pull secrets of the pod, since `spec.agent.imagePullSecrets` is the pod's and not used (a pod that cannot pull it stays in
`Init:ImagePullBackOff`), and `treebind-passwd` has to finish. And the admission that comes after the webhook sees the pod with the agent in it: a
ResourceQuota on `limits.cpu` or on ephemeral storage refuses a container that sets no such limit, and the agent sets only a memory limit; a LimitRange, and
a policy of Kyverno or Gatekeeper, may refuse it too. Set `spec.agent.resources` if your namespace has such a quota.

The agent is the same container, with the same environment, as the sync pod would have, so every field of the Treebind that sets
what the agent does works as it does there. A few things differ, on purpose:

- It has **no readiness and no startup probe**, so it never makes the pod unready: the application does not wait for its sync
  (R-45). A liveness probe restarts the agent alone. A pod can be ready while the agent has not synced yet. The condition
  `Ready` of the Treebind is where that shows ([What you see](#what-you-see)).
- It never has the service account of the pod. An empty directory is mounted over the place of the token, whatever the pod says of
  its service account, so the agent holds no Kubernetes credential ([credentials](credentials.md)).
- The Secrets and ConfigMaps that it mounts are optional, so a name that is wrong or a Secret that was deleted does not hold the pod in
  `ContainerCreating`. The agent says in its report what failed.
- It listens on port **18080**, named `treebind-status`, and not on 8080, which applications use most.
- Of what `spec.agent` says about the pod, only `runAsUser`, `runAsGroup` and `resources` are the agent's. Where the pod runs, its labels
  and annotations, its priority, its tolerations, its pull secrets, its SELinux settings and its `fsGroup` are the pod's, because the pod is the
  application's, and `spec.placement.appSelector` picks no pods, since the label does. The operator says so in `SpecSupported`
  (`NotImplemented`), which names each of these that the Treebind sets, except the `fsGroup`, which has to be the pod's.
  What `spec.agent` says about the agent itself, such as its network settings, applies as it does for a sync pod.
- **Without `spec.agent.runAsUser` the agent runs as the user that the pod gives its containers**, and as the user of the image, 65532, when the pod
  gives none. Give the agent a user of its own: it is what keeps the application's containers from reading what the agent keeps ([what it costs](#what-it-costs)).

The container runs as a non-root user with a read-only root file system, no privilege escalation, every capability dropped and the
runtime's default seccomp profile, so it passes the `restricted` Pod Security level that your pod does ([pod security](pod-security.md)).
It asks for 10m of CPU, 32Mi of memory and 128Mi of ephemeral storage, and is limited to 128Mi of memory, unless
`spec.agent.resources` says otherwise.

## Several pods and ReadWriteOncePod

Every pod that has the label gets an agent, and every agent goes to the writer lock of the claim ([ADR 0012](adr/0012-the-writer-lock-is-a-chain-of-exclusively-created-slots.md)).
One agent holds it and syncs. The others wait, and one of them takes over when the holder gives the lock up, as it does
when its pod stops, or 30 seconds after it went silent, as when its node was lost. The loop of the agent is the same in the two modes.

- **A `ReadWriteOncePod` claim** is used by one pod, so one agent. A rolling update would need two pods at once, and the new pod would
  stay `Pending` for as long as the old one has the claim: use `strategy: {type: Recreate}` for a Deployment.
- **A `ReadWriteMany` claim** may be mounted by as many pods as you like.
- **A `ReadWriteOnce` claim** may be mounted by several pods of one node, so that every replica has to be scheduled on the same node.
  Nothing in Treebind places them, so use pod affinity of your own, or a `ReadWriteMany` claim.

The writer lock is a file of the claim, so several pods on several nodes need storage that gives every one of them the same view of it:
run [the conformance suite](conformance.md) on the storage class first. Nothing of the sidecar mode has been tried on a cloud.

## Changing the mode

From `standalone` to `sidecar`, the operator scales the StatefulSet of the sync pod to no pod, because a sync pod that stays holds the writer lock, and for a
`ReadWriteOncePod` claim the claim itself. It keeps the StatefulSet and its Service, and deletes nothing. Pods made before have no agent until they are made
again, and `Ready` says `PodsWithoutSidecar` for those that carry the label. From `sidecar` back to `standalone` the operator puts the replica back and the sync pod
runs again; take the label off your pod templates, because the agents of pods that exist keep running until the pods are made again, and share the lock of the claim
with the sync pod.

## Pausing the sync

`spec.suspend: true` is refused with `mode: sidecar`. The agent is a container of the pods of the application, and the operator cannot
take it out of a pod that runs. To free the claim, scale the application to no pod: its agents end with it.

Changing the mode to `standalone` and setting `suspend: true` at once is taken, and does not stop the agents of the pods that exist either.
`Ready` says `Suspending` and names those pods until they are made again.

## What you see

`kubectl get treebind` shows `Ready`, `Synced`, `Conflict` and what is wrong, as always. The report that they come from is the one of the agent that
holds the lock: the operator asks the running agents, 16 at once and in the order of the names of the pods, takes the report of the holder, and, when none holds it yet, the one of the first
pod by name. The other agents say that they wait, in the check `Lock` of their report.

| `Ready` | Reason | Means | What to do |
| :-- | :-- | :-- | :-- |
| `False` | `NoAgentPod` | No pod that has the label is alive: none exists, or the pods that did are done or being deleted, as those of a Job that ended | Start the application. Nothing is wrong with the Treebind |
| `False` | `PodsWithoutSidecar` | A live pod that has the label has no agent. Either it was made while the webhook was down, or while the operator was installed without it, or the webhook **declined** it ([when a pod gets no agent](#when-a-pod-gets-no-agent)) | Look at `kubectl get pod <pod> -o jsonpath='{.metadata.annotations}'` for `treebind.example.org/sidecar-declined` first: a pod that was declined has the same fault when it is made again. Otherwise restart the pods: `kubectl rollout restart deployment/dashboards`. The message names them |
| `False` | `SyncPodNotReady` | The pods have the agent and no agent runs yet, or none has synced yet | Wait; `kubectl logs <pod> -c treebind-agent` says what it does |
| `False` | `NotSynced` | `Synced` is `False` for a reason that a person puts right, as for a sync pod ([Ready](agent-status.md#ready)) | The reason that the message names |
| `True` | `SyncPodReady` | At least one agent runs and the Treebind has synced once, which the status records in `lastSyncedCommit`. It goes back to `False` for the reasons above, and for no other, which is how it differs from the readiness of a sync pod | Nothing |

Other reasons take the place of these. `VolumeNotReady` replaces `NoAgentPod` and `SyncPodNotReady` while `VolumeReady` is `False`, and a claim that the operator
refuses (`ClaimNotFound`, `BlockVolume`, `ReadOnlyClaim`) replaces any of them. A Treebind that the operator refuses for its spec, as for a repository address that the agent
cannot use (`UnsupportedRepositoryScheme`), has the reason of the refusal, and `ReconcileFailed` says that the operator could not read or write something. The message of each
says what to put right.

`Synced` is `Unknown` with `AgentOutdated` when the report that is taken says that the agent was made for another spec, another agent image or another setting of the
operator than the ones that apply now: the agent of a pod is what the webhook added when the pod was made, and the operator cannot replace it. Only the report that is taken is
compared, so another pod can have an older agent without it showing, and every agent keeps syncing with the spec that it was made with until its pod is made again.
Restart the pods.

`Synced` says `AgentUnreachable` after 3 minutes without a report (`PollFailing` while the polls fail before that), and only when the operator cannot call the holder, or does not reach it within the 15 seconds of a poll, or cannot call
any pod when none holds the lock.

The status names a pod only when it says that a pod lacks the agent. To see which pod holds the lock, read the logs of the agents: the one that holds it says so
in its log, as `this agent holds the writer lock of the volume as <pod>-<hex>, from epoch <n>`, with a suffix after the name of its pod, and the report of the others
has the check `Lock` waiting. The agents that wait do not log their wait.

## When a pod gets no agent

The webhook never refuses a pod, whatever is wrong: the application starts first (R-45). A pod that has the label and gets no agent is
let in as it was, with a warning that `kubectl` shows when the pod is made, and with the reason in the annotation
`treebind.example.org/sidecar-declined` of the pod. The reasons:

| Reason in the warning | What to do |
| :-- | :-- |
| There is no Treebind of that name in the namespace, or it is not in the mode `sidecar` | The name in the label, the mode, the namespace |
| The operator refuses the Treebind (the message of its `Ready` says why) | Put the Treebind right, then restart the pod |
| The pod does not mount the claim of the Treebind in a volume | `spec.target.claimName` and the claim of the pod |
| The volume of the claim is `persistentVolumeClaim.readOnly`, or a container takes it as a block device (`volumeDevices`) | The agent writes to the claim and needs a file system. A mount that is `readOnly` in a container is not looked at |
| The pod uses `hostNetwork`, or is a Windows pod | Not supported: the operator cannot call an agent on the node's network, and the agent is a Linux container |
| The pod runs as user 0 and nothing gives the agent another user | Set `spec.agent.runAsUser`, or `runAsUser` of the pod. The agent never runs as root |
| `spec.agent.fsGroup` is set and is not the `fsGroup` of the pod | The group of the volumes is the pod's, so set the same one, or leave `spec.agent.fsGroup` out |
| A container or an init container declares the port 18080 (`containerPort`), or a container, an init container or a volume has a name that the agent adds: `treebind-agent`, `treebind-passwd`, or `treebind-` and the name of one of its volumes | Change your port or your name |
| The sidecar could not be made: the message says why | A fault of the operator that the message names; the operator's log has the rest |

A pod that has the agent already, as when it is copied with `kubectl debug` or applied again, is left as it is.

The warning shows when you make the pod with `kubectl` or an API call. For the pods of a Deployment or a Job it is the controller that makes the pod, so the warning
goes to it and not to you: look at the annotation, or at `PodsWithoutSidecar`.

When the operator is down or the API server cannot reach the webhook, the webhook is ignored (`failurePolicy: Ignore`), the pod starts without the agent, and
the Treebind says `PodsWithoutSidecar`. This is the choice that keeps the operator's outage from stopping your applications: `Fail` would.

## The network

The operator calls port **18080** of each running agent, with a token that only that Treebind's agents accept, as it calls port 8080 of a sync pod
([the cluster has to allow the call](agent-status.md#the-cluster-has-to-allow-the-call)). With a NetworkPolicy that denies ingress to the application's pods, allow it from the operator's pods to the pods
with the label:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: allow-treebind-status, namespace: apps}
spec:
  podSelector:
    matchExpressions:
    - {key: treebind.example.org/treebind, operator: Exists}
  policyTypes: [Ingress]
  ingress:
  - from:
    - namespaceSelector:
        matchLabels: {kubernetes.io/metadata.name: treebind-system}
      podSelector:
        matchLabels: {control-plane: controller-manager}
    ports:
    - {port: 18080, protocol: TCP}
```

A policy that denies egress has to let the agent reach the Git host: the same rules as for a sync pod ([network policies](network-policies.md)),
for the pods of the application. A pod that cannot be called is not broken: `Synced` says `AgentUnreachable` once the polls have failed for 3 minutes.

## Installing the webhook

The webhook is off by default, and so is the right that goes with it: the operator may get and update **one** `MutatingWebhookConfiguration`, by its name,
to put the certificate authority of its webhook into it. It makes the certificate itself, in memory, in every replica, and keeps no Secret
([RBAC](rbac.md#the-webhook-of-the-sidecar-optional), [ADR 0085](adr/0085-the-operator-makes-the-certificate-of-its-webhook-in-memory-and-may-update-one-configuration.md)).
With the chart:

```sh
helm upgrade treebind oci://ghcr.io/treebind/charts/treebind --version <version> \
  --namespace treebind-system --reuse-values --set webhook.enabled=true
```

With kustomize, add `config/components/sidecar-webhook` in an overlay of `config/default`. [RBAC](rbac.md#the-webhook-of-the-sidecar-optional) says how, and what to
mind: a private cluster whose control plane is outside the nodes needs port 9443 open, and the webhook is never called for the namespace of the operator or for `kube-system`, so a Treebind
there never gets an agent in its pods. With the chart and `rbac.namespaced`, it is called only for the namespaces in `rbac.namespaces`, and the chart refuses the webhook when there is none besides its own.

Neither manifest sets the path the API server calls: the operator writes one that holds a random key into the one `MutatingWebhookConfiguration`, in the
same round that puts its certificate authority there, so that a pod cannot reach the webhook just by knowing it exists ([ADR 0092](adr/0092-the-webhook-of-the-sidecar-answers-only-a-path-that-holds-a-key.md)).
To rotate the key, remove the path:

```sh
kubectl patch mutatingwebhookconfiguration treebind-sidecar --type=json \
  -p '[{"op":"remove","path":"/webhooks/0/clientConfig/service/path"}]'
```

The next round of every replica writes a new one. Upgrading to the release that brings this (from one where the manifest still set the path itself) has a short
window where the replicas that have not rolled yet answer with no agent, since they still serve the path the old manifest set: a pod made in that window has no
agent, and the Treebind says `PodsWithoutSidecar` until it is made again.

Rolling back does **not** heal itself the way the upgrade does. The release before this one has no issuer that manages the path: if its
manifest sets `path: /mutate-pods` while a replica of this release is still running (the chart's rollout keeps one Ready before it
replaces the next), that replica's next round can write a key back before it is replaced. The old release never matches a keyed path, so
every call then gets `404` until the path is set back by hand:

```sh
kubectl patch mutatingwebhookconfiguration treebind-sidecar --type=json \
  -p '[{"op":"add","path":"/webhooks/0/clientConfig/service/path","value":"/mutate-pods"}]'
```

Scaling the operator to 0 before the rollback avoids the window. An install that supplies its own certificate (`--webhook-cert-path`) has
no issuer either, and the manifests set no path for it to find: such an install has to add `path: /mutate-pods` to its own copy of the
configuration, since it no longer comes from the chart or the kustomize component.

## What it costs

- **The credentials of the Treebind are in the pod of the application.** The key or the token is mounted into the container of the agent, but whoever may `exec` into the pod,
  or reads its volumes, can read them, which for a sync pod only the administrators of the namespace could. So can a container of the pod that runs as the same user as the agent, as all
  of them do when the pod sets one `runAsUser` and `spec.agent.runAsUser` is not set, or that mounts a volume of the agent by its name, which a pod can ask for before the webhook adds it, or that shares the
  process namespace (`shareProcessNamespace: true`) and reads the agent's files through `/proc`. Give the agent its own user, give the right to `exec`
  into these pods as you give the right to read the Secret, and do not share the process namespace ([credentials](credentials.md), [threat model](threat-model.md#a-pod-that-asks-for-the-agent-and-the-webhook-7)).
- **A pod made while the webhook was down has no agent**, and stays so until it is made again.
- **The pod needs the image of the agent and a quota that has room for it.** See the start of this page: pull secrets, quotas and admission policies apply to the agent as to the rest of the pod.
- **An upgrade of Treebind reaches a pod only when the pod is made again.** The operator cannot replace a container of a pod. `Synced` says `AgentOutdated` for a pod
  whose agent is not of the current spec, and the pods are restarted at a time that suits the application.
- **A file written just before the pod stops may not be committed by that pod.** The agent commits a file after it has been quiet for `spec.sync.settleTime`.
  When its pod stops it makes no final commit: it finishes an update that it is applying, which takes up to about 22 seconds, and gives the lock up. A native sidecar gets its
  signal only after the application's containers have ended, and inside the same `terminationGracePeriodSeconds`, so raise it by about 25 seconds from what the application needs.
  What the application wrote after that stays on the claim, and the next agent that gets the lock commits it, if there is a next agent: with a Deployment of one replica there is,
  and for a Job there may never be. A Job whose last write must reach the repository has to stay up for `spec.sync.settleTime` and the scan and the push that follow, or check the
  remote before it ends.
- **Only one Treebind in a pod, and only pods that are made.** A pod that exists is not changed, and a second label is not looked at.
- **A pod that fakes the agent can delay the status, within limits.** The operator asks 16 pods at once, in the order of their names, and a poll is over within 15 seconds, so a pod
  that has the label and a container named `treebind-agent` and never answers costs a call of up to 5 seconds and no more. With 48 or more such pods named before the one that holds the
  lock, the poll ends before it has asked the holder, and `Synced` says `AgentUnreachable` after 3 minutes ([threat model](threat-model.md#a-pod-that-asks-for-the-agent-and-the-webhook-7), W-7).
  Whoever may create pods in the namespace can do it, as they can make the status say what they like.
