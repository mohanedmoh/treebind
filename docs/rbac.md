# What the operator may do

The operator's permissions are the calls its code makes, and no more. This page lists them, says what it can
never do, and says how to install it so that it works in the namespaces you choose and not in all of them.
[ADR 0032](adr/0032-the-operator-may-do-what-it-does-and-can-be-limited-to-namespaces.md) has the reasons.

## What it may do

| Resource | Verbs | Why |
| :-- | :-- | :-- |
| `treebinds` | get, list, watch | It reads your Treebinds. It never creates, changes or deletes one |
| `treebinds/status` | update | It writes the conditions of the Treebind |
| `treebinds/finalizers` | update | What it creates names the Treebind as its owner, and that needs this on clusters that enforce owner references |
| `statefulsets`, `services` | get, list, watch, create, update | The one-replica StatefulSet and the headless Service of each Treebind |
| `configmaps` | create, patch | The public keys that the sync agent checks the operator's token against ([ADR 0015](adr/0015-the-operator-reads-the-agents-status.md)). It never reads one |
| `events` of `events.k8s.io` | create, patch | An event on the Treebind for changes of `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed` and `HookFailed` ([metrics and events](metrics-and-events.md)). It reads none |
| `pods` | get, list, delete | **get**: the sync pod of a Treebind, while its StatefulSet has no ready pod, to say in `Ready` why ([large files](agent-status.md#large-files)), the sync pod of a Treebind whose sync pod has the affinity of `spec.placement.appSelector`, and the sync pod of a [suspended](agent-status.md#a-suspended-treebind) Treebind, to say in `Ready` whether it is gone. **list**: for such a Treebind, the pods that `appSelector` selects in its namespace, from the API server and about every 30 seconds, to see whether the application has moved to another node, and, for a Treebind in the mode `sidecar`, the pods that carry its label in its namespace, from the API server, at each reconcile and each poll of the agents, about every 30 seconds, to know which agents to call ([the sidecar](sidecar.md#what-you-see)), and for a suspended Treebind the same pods at each reconcile, to know whether one still has the agent. **delete**: the sync pod of such a Treebind, and only a pod that its StatefulSet controls, by its name and UID and with its grace period, once the application has moved ([when the application moves](storage-support.md#when-the-application-moves)). The role cannot name the sync pods or the application's pods, so it may get, list and delete any pod where the role applies: in every namespace with the ClusterRole of a cluster-wide install, and only in the namespaces of `rbac.namespaces` (the release namespace when it is empty) with the Roles of `rbac.namespaced=true`. So the operator can see the spec and the status of every pod there, the values that a pod spec writes into its environment included, where it could before read only a pod whose name it knew. It watches no pod and keeps no cache of them |
| `persistentvolumeclaims` | get | The claim of every Treebind, for its access modes and its volume mode: to refuse one that the sync pod cannot use ([storage that is refused](storage-support.md#storage-that-is-refused)), to describe it in `status.volume` ([the claim in `status.volume`](agent-status.md#the-claim-in-statusvolume)), and, with `spec.placement.appSelector`, to place the sync pod ([where the sync pod runs](storage-support.md#access-modes-and-where-the-sync-pod-runs)). As for pods, the role may get any claim where it applies. It lists and watches none, and writes none |
| `leases` (its own namespace) | get, create, update | Leader election ([operator replicas](operator-replicas.md)) |
| `events` of the core group (its own namespace) | create, patch | The events that leader election records |
| `serviceaccounts/token` (its own namespace) | create, for its own account only | The token that it calls the sync agents with |

It deletes nothing but the sync pod of a Treebind whose application moved, which its StatefulSet makes again. The
StatefulSet, the Service and the ConfigMap of a Treebind carry it as their owner, and the garbage collector removes them
when you delete the Treebind. Your claim and its data are not owned by anything
the operator makes, and stay (see [deleting a Treebind](deleting-a-treebind.md)).

## What it can never do

- **Read a Secret.** No role of the operator reaches Secrets, by name or through a wildcard. The SSH key or the https
  token of a repository is mounted into the sync pod by the pod spec, and the operator never sees it
  ([credentials](credentials.md)). Whoever writes the Treebind chooses which Secret that is
  ([what the right to create a Treebind gives](#what-the-right-to-create-a-treebind-gives)).
- **Write a claim or a volume.** The most that any role gives on them is a read.
- **Mint a token for any account but its own.**
- **Change an object that it did not make.** The StatefulSet and the Service of a Treebind are named `<name>-sync`. When an
  object of that name is there and the Treebind is not its controller, the operator leaves it as it is, does not become its
  owner, and `Ready` says `ReconcileFailed` with the name of the object. Rename or delete it, or give the Treebind another name.

Tests hold each of these on every role that the repository ships, in the kustomize base and in the chart, and
hold each list above exactly, so a verb cannot be added by accident.

## What the right to create a Treebind gives

A Treebind names Secrets and a claim of its own namespace, and nothing checks them against the rights of the person who wrote
it. Whoever may create a Treebind in a namespace gets the use of its Secrets and claims through the sync pod, without the
right to read a Secret or to create a pod. Whoever may only change one chooses its repository, its Secret and its direction
anew, and its claim stays. **Give these rights only to people and accounts that you would let read the Secrets of the
namespace and mount its claims.**

- **The value of a Secret can be sent to a server of their choice.** `auth.tokenSecretRef` may name any key of any Secret of
  the namespace, the Git token of another Treebind too, and the agent gives its value as a password to the host of
  `repository.url`, which the same person writes. Any value of one line without spaces, up to 16 KiB, goes that way: a
  password, an API key, the token of a service account.
- **A Secret can be sent to a Service of the namespace, and a request made there.** `hooks.postPull` names a Service and a Secret of the
  namespace, and the sync pod sends a POST or a PUT with that credential to a path that the writer chooses. A Service can lead out of the
  namespace, and a NetworkPolicy sees the sync pod and not the writer ([threat model](threat-model.md#the-call-after-a-pull-1-3-and-5), H-1 and H-7).
- **The key of a GitHub App can be used.** `auth.githubApp.privateKeySecretRef` may name any key of any Secret of the namespace.
  The agent signs a JWT with it, which GitHub trades for a token of any installation of the App, with every permission that the
  installation was granted and on every repository of it. The JWT goes only to GitHub's own hosts, and to the hosts that the
  installation of the operator names in `agent.githubAppHosts`, and a Treebind that names both a proxy and certificate authorities
  of its own gets no sync pod with an App, so the JWT cannot be sent to a server of the writer's choice; the sync
  can still read, and write where the App may, any repository that the App is installed on, with the key of an App of the
  namespace. A sync pod that already runs when a host is taken off the list is not stopped by the operator. Where
  `agent.githubAppHosts` holds `*`, the JWT goes to any host that the writer names, and that reach is open: keep
  an App for one purpose, give it the permissions that its Treebinds need and no more (*Contents*, and *Pull requests* only on an
  App of its own for Treebinds that make them), and install it on the repositories that Treebinds of the namespace need and on no
  others ([a GitHub App](credentials.md#a-github-app)).
- **Pull requests can be opened.** With an App of the namespace that has *Pull requests: write*, `sync.pullRequest` opens pull
  requests, with a fixed title and text, into any branch of the repositories that the App is installed on: reviewers are asked and
  the workflows of pull requests run. Pushing to those branches was possible already. Whoever can run a command in the sync pod
  has a token that can also comment on and review the pull requests of that repository, so do not let a review of the App count for
  a protection rule.
- **A deploy key can be used.** `auth.sshKeySecretRef` may name any SSH key that a Secret of the namespace holds. The key is
  not sent to the server, but the sync reads, and writes where the key may, a repository of their choice that the key opens.
- **A signing key can sign their commits.** `commit.signing.sshKeySecretRef` may name any SSH key with no passphrase that a
  Secret of the namespace holds. The key is not sent anywhere, but the commits of their Treebind are signed with it under the
  author that they choose, and a Git host shows them as verified when that is an address of the key's owner.
- **The files of a claim can be copied out and changed.** `target.claimName` may name any claim of the namespace. With a
  repository that has no commits, a `bidirectional` Treebind commits what its directory of the claim holds and pushes it
  there, and later commits of that repository can change and delete those files. A Treebind that is there already can be
  pointed at an empty repository of theirs, and the sync can push its history and files there. With a repository that has
  commits, the first checkout writes its files into an empty directory, and changes nothing in one that holds other files
  ([ADR 0017](adr/0017-the-first-checkout-never-writes-over-data-it-did-not-put-there.md)). What the sync
  [leaves out of a commit](local-changes.md), such as `.env` and a file with a new secret, is there against mistakes and is
  not an access control.

The limit is the namespace: a Treebind cannot name a Secret or a claim of another one. Keep what the users of Treebinds must
not reach in a namespace where they may neither create nor change one. The built-in `edit` and `admin` roles of Kubernetes
already read Secrets and create pods, so [adding Treebinds to them](#treebinds-in-the-built-in-edit-and-view-roles-optional)
changes nothing of this. The helper editor and admin roles, those of the chart and those of the kustomize base and
`install.yaml`, bound by themselves, give it to someone who holds neither.

## What a Treebind chooses for its sync pod

The operator makes the sync pod, so a person who may create or change a Treebind chooses, through
`spec.agent`, some of what a person who may create a pod chooses, for that one pod in the namespace of the Treebind,
even without the right to create pods
([the overrides](pod-security.md#the-overrides-of-specagent),
[ADR 0044](adr/0044-the-operator-applies-spec-agent-to-the-sync-pod-except-fsgroup.md)):

- **`priorityClassName`**: any priority class of the cluster, so the sync pod may preempt pods of a lower priority. A
  ResourceQuota with a `scopeSelector` on `PriorityClass` in the namespace limits which classes it may use, as it does
  for any pod.
- **`tolerations` and `nodeSelector`**: the nodes it may run on, tainted ones included. A taint keeps the sync pod away
  only when nobody who may create a Treebind there should get past it.
- **`labels`**: any label but the ones that the operator sets, so a NetworkPolicy, a Service or a PodDisruptionBudget
  that selects pods by label may select the sync pod.
- **`annotations`**: any annotation but the ones that the operator sets and those of the deprecated AppArmor and seccomp
  fields, which the operator leaves out. A mutating webhook that acts on annotations, such as a service mesh or a secret
  injector, acts on the sync pod too, and may add containers or volumes to it.
- **`imagePullSecrets`**: any Secret of the namespace, which the kubelet uses to pull the agent image. The image is the
  one the operator names, and the Secret is not mounted into the pod.
- **`runAsUser` and `runAsGroup`**: any user and group but user 0. The pod stays non-root, keeps its seccomp profile
  and drops every capability, so the pod security admission of the namespace sees the same pod but for the IDs.
- **`fsGroup`**: any group, 0 too, as a supplementary group of the sync pod. On a volume to which Kubernetes applies
  `fsGroup`, the kubelet gives every file of the claim that group with group read and write, which opens the files to every
  other pod that runs in that group and mounts the claim
  ([ADR 0061](adr/0061-the-operator-applies-spec-agent-fsgroup-and-every-sync-pod-says-onrootmismatch.md)).
- **`seLinuxOptions` and `seLinuxChangePolicy`**: the SELinux level of the sync pod and a type of `container_t`,
  `container_init_t`, `container_kvm_t` or `container_engine_t`, which is what the `baseline` Pod Security level allows, and
  the change policy `MountOption` or `Recursive`. The CRD refuses a user, a role and any other type in every namespace, also
  one that enforces no Pod Security level, so a Treebind cannot give the sync pod a type that SELinux lets read files of any
  label, such as `spc_t`, the type of a privileged container. The level of another pod gives the sync pod access to what
  SELinux keeps for that pod on the volumes that both mount
  ([ADR 0063](adr/0063-the-sync-pod-takes-its-selinux-options-and-change-policy-from-spec-agent.md)).
- **`resources`**: requests and limits, within the quotas and LimitRanges of the namespace.

`spec.target.mountPath`, where the sync container mounts the claim, is theirs to choose within limits: the API refuses `/`, a
path with `//` or a `.` segment, and a path on or above a directory of the agent image (`/bin`, `/dev`, `/etc`, `/home`,
`/ko-app`, `/lib`, `/lib64`, `/proc`, `/root`, `/run`, `/sbin`, `/sys`, `/tmp`, `/usr`, `/var` and `/var/run`). The files of
the claim would otherwise take the place of the programs, the certificates and the credentials of the sync container.

The pod security admission and quotas of the namespace hold for the sync pod as for any other: it is made in that
namespace, by the StatefulSet controller. What else a person who may create a Treebind can reach through it is in the
[threat model](threat-model.md#a-person-who-may-create-or-change-a-treebind-3).

## Treebinds in the built-in edit and view roles (optional)

The built-in `admin`, `edit` and `view` ClusterRoles of Kubernetes have no rules for Treebinds, so holding one of them in a
namespace does not let you create or read a Treebind there. The chart can add its helper roles to them, which is off by
default:

```sh
# the chart, at a version that has the value rbac.helpers.aggregate
helm upgrade treebind oci://ghcr.io/mohanedmoh/charts/treebind --version <version> \
  --namespace treebind-system --reuse-values --set rbac.helpers.enabled=true --set rbac.helpers.aggregate=true
```

A version other than the installed one (the APP VERSION of `helm list --namespace treebind-system`) upgrades the whole
operator, not only these roles: read [upgrading the operator](agent-status.md#upgrading-the-operator) first.

It puts on two of the helper roles the labels by which Kubernetes
[aggregates ClusterRoles](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#aggregated-clusterroles):

| Whoever holds | May then, with Treebinds |
| :-- | :-- |
| `view` | Get, list and watch them, their status included |
| `edit`, or `admin`, which includes it | The same, and create, change and delete them, one at a time: the editor role has no `deletecollection` |

- **For `edit` it opens no new way to the Secrets.** The `edit` role, as Kubernetes ships it, already lets its holders read
  the Secrets of the namespace and create pods in it.
- **`view` gets no write.** It still reads no Secret, and the API refuses a password in the url of a repository.
- **It is for the whole cluster.** It holds in every namespace in which someone holds one of these roles, and in all of them
  for someone who holds one through a ClusterRoleBinding.
- **The chart refuses it** without `rbac.helpers.enabled`, and with `rbac.namespaced`, where the helper roles are Roles,
  which Kubernetes does not aggregate.
- The kustomize base and the `install.yaml` of a release have the helper roles without the labels.

## Install in some namespaces only

By default the operator serves the Treebinds of every namespace, and its role is a ClusterRole. With the chart
you can limit it to the namespaces you name. `<version>` is the version of the release, without the leading `v`, as in
[the quickstart](quickstart.md#1-install-the-operator):

```sh
helm install treebind oci://ghcr.io/mohanedmoh/charts/treebind --version <version> \
  --namespace treebind-system --create-namespace \
  --set rbac.namespaced=true \
  --set 'rbac.namespaces={apps,tools}'
```

The namespaces have to exist before you install: the chart makes a Role in each, and Helm stops with the error of
the API server for one that is not there. The chart then makes a Role and a RoleBinding in each of those
namespaces, and starts the operator with `--watch-namespaces=apps,tools`, which makes it read only there. Both come from the same list, so the operator
cannot watch a namespace that it has no Role in. With `rbac.namespaced=true` and no list, it is the namespace of
the release.

The chart checks the list and fails the install, with a message that names the entry, for a list without
`rbac.namespaced=true`, because the operator would otherwise get a ClusterRole where you expected Roles; for an
entry that is not the name of a namespace (lowercase letters, digits and dashes, at most 63 characters, and no
blanks); for an empty entry; and for a namespace that comes twice. The operator checks the names too, and stops
at its start for one that is not a name, so a list that passes the install is a list that it takes.

The chart passes `--watch-namespaces` after the arguments of `manager.args`, and a flag that comes twice takes
the last, so the namespaces of the Roles win over a `--watch-namespaces` of your own. In a cluster-wide install
the chart passes no such flag, and one in `manager.args` is used as it is.

What this costs, and what stays cluster-wide:

- **A Treebind in another namespace is not looked at.** The operator never sees it, so its status stays empty and
  no condition says why. If a Treebind does nothing, check that its namespace is in the list.
- **Adding a namespace is an upgrade of the release.** It makes a new Role, and it restarts the operator, because
  its arguments change.
- **The person who installs the chart needs the right to create Roles in each of the namespaces.**
- **The CRD is cluster-scoped.** So are the two APIs that the authentication of the metrics endpoint calls
  (TokenReview and SubjectAccessReview). The ClusterRole for those stays while `metrics.secure` is on, and it
  reaches nothing else.
- **The helper roles** for people (`rbac.helpers.enabled`) follow `rbac.namespaced` in the release namespace only, and
  cannot be [added to the built-in roles](#treebinds-in-the-built-in-edit-and-view-roles-optional).

The kustomize base is cluster-wide, and so is `make deploy`. It has the narrowed verbs of the table above, and no
namespaced variant yet.

## Read volumes and storage classes (optional)

A ClusterRole that gets `persistentvolumes` and `storageclasses`, and nothing else. With it the operator names the
driver of the volume of a Treebind in `status.volume.driver`
([the claim in `status.volume`](agent-status.md#the-claim-in-statusvolume)): it gets the PersistentVolume that a bound
claim names, for its CSI driver or the kind of a volume of a plugin that is built into Kubernetes, or the StorageClass of
a claim that is not bound yet, for its provisioner
([ADR 0065](adr/0065-status-volume-names-the-driver-of-the-volume-and-the-optional-role-that-reads-it-only-gets.md)).

- **Only the name of the driver is copied into the status.** Whoever may read a Treebind reads its status, the built-in
  `view` role too when the chart aggregates its helper roles. So no volume handle, attributes, server, path or node
  affinity of the volume, and no parameters of the class, which can name the servers and the paths of the storage and the
  Secrets that it uses, get there.
- **`get` alone.** The operator gets each object by its name, from the API server, and lists and watches none. It
  remembers what it read, the driver of a volume for an hour and the provisioner of a class for 5 minutes, so that a pass
  of a Treebind whose claim stays bound makes no call more than the read of the claim.
- **Without the role** the operator works as before, and `status.volume` has the fields of the claim and no `driver`.
  The API server answers that the read is forbidden, and the operator takes that to mean that the role is not there: it
  sets no condition, records no event and logs it only at a higher level of detail, and asks again after 5 minutes. A role
  that is added later shows at the first pass of each Treebind after that wait.

It is off by default:

```sh
# the chart, at the version that is installed (the APP VERSION of helm list --namespace treebind-system)
helm upgrade treebind oci://ghcr.io/mohanedmoh/charts/treebind --version <version> \
  --namespace treebind-system --reuse-values --set rbac.volumeRead.enabled=true
```

For kustomize, add `config/components/volume-read` in an overlay of `config/default`, with `components:` in its
`kustomization.yaml` (`test/e2e/testdata/volume-read` is one). It is a ClusterRole in both, whatever `rbac.namespaced`
says, because volumes and storage classes have no namespace.

## The webhook of the sidecar (optional)

With `spec.placement.mode: sidecar` the agent runs in the pods of the application ([the sidecar](sidecar.md)), which a mutating webhook of the
operator puts it into. It is off by default, and with it the operator may **get and update one
`MutatingWebhookConfiguration`, by its name**, and nothing else of its kind: not list, watch, create or delete, and not
another configuration. The operator makes the certificate of its webhook itself, in memory, and puts its authority into
the `caBundle` of that configuration, so that the API server trusts it. Every replica does, and the bundle holds the
authorities of them all. The certificate is not kept in a Secret, and the role still reaches no Secret.

- **The right is cluster-wide.** A configuration has no namespace, so it is a ClusterRole and its binding whatever
  `rbac.namespaced` says.
- **It is more than the `caBundle`, and it is not small.** A role cannot allow the change of one field. Whoever holds the
  token of the operator can change that one configuration to send the API server's calls to a server of their choice,
  for any kind of object and any namespace: every Secret that is then created or changed, and every pod, would be
  shown to that server, which could also change them (give a pod in `kube-system` another service account, say) or, with
  `failurePolicy: Fail`, stop the cluster from creating anything. No role of the operator names a Secret, but this
  right is a way to reach one, indirectly and from then on. The operator can already create pods where it serves
  Treebinds, which is less than that. Keep the token of the operator to the operator, and leave the webhook off where
  that is not enough for you.
- **The configuration never keeps a pod from starting.** `failurePolicy` is `Ignore` and the configuration is called only
  for pods that carry the label `treebind.example.org/treebind`, outside the namespace of the operator and `kube-system`:
  with the operator down, a pod starts without the agent and the Treebind says `PodsWithoutSidecar`. For the same reason a
  Treebind in the namespace of the operator cannot use the mode sidecar.

```sh
# the chart
helm upgrade treebind oci://ghcr.io/mohanedmoh/charts/treebind --version <version> \
  --namespace treebind-system --reuse-values --set webhook.enabled=true
```

With `rbac.namespaced` the configuration is called for the namespaces of `rbac.namespaces`, so that two operators that
serve other namespaces do not see the pods of each other, and the chart refuses `webhook.enabled` when there is none but
the namespace of the operator.

For kustomize, add `config/components/sidecar-webhook` in an overlay of `config/default`, with `components:` in its
`kustomization.yaml` (`test/e2e/testdata/sidecar-webhook` is one). Do not set a `namePrefix` or a `namespace` in that
overlay: they would rename the Service and the configuration without changing the names that the operator is told, and
no replica would become ready. Change them in `config/default`.

The API server calls the operator on port 9443, from the control plane. Where the control plane is outside the nodes and
a firewall stands between (a private GKE cluster, for one), the port has to be open, or every pod with the label waits 5
seconds for the call and then starts without the agent. A tool that keeps a cluster the same as a repository (Argo CD, for
one) sees the `caBundle` that the operator writes as a difference: tell it to ignore `/webhooks/*/clientConfig/caBundle`, and also
`/webhooks/*/clientConfig/service/path`, which the operator writes a key into for the same reason the manifests leave it out
([ADR 0092](adr/0092-the-webhook-of-the-sidecar-answers-only-a-path-that-holds-a-key.md), [the sidecar](sidecar.md#installing-the-webhook)).

## Checking what it can do

```sh
OPERATOR=system:serviceaccount:treebind-system:treebind-controller-manager
kubectl auth can-i list treebinds --as=$OPERATOR -n apps      # yes, if apps is served
kubectl auth can-i list treebinds --as=$OPERATOR -n other     # no, in a namespaced install
kubectl auth can-i get secrets --as=$OPERATOR -n apps         # no, always
kubectl auth can-i create events.events.k8s.io --as=$OPERATOR -n apps   # yes, if apps is served
kubectl auth can-i get persistentvolumes --as=$OPERATOR       # yes, with the optional role to read volumes
kubectl auth can-i list persistentvolumes --as=$OPERATOR      # no, always
kubectl auth can-i update mutatingwebhookconfigurations/treebind-sidecar --as=$OPERATOR   # yes, with the webhook of the sidecar
kubectl auth can-i update mutatingwebhookconfigurations/other --as=$OPERATOR              # no, always
```

The log of the operator says which namespaces it serves, in one line at its start: `Serving only the Treebinds of
these namespaces`. With no such line, it serves all of them.

## When it says forbidden

An error of the cache in the log of the operator, such as `treebinds.treebind.example.org is forbidden: User
"system:serviceaccount:..." cannot list resource "treebinds" in API group "treebind.example.org" at the cluster
scope`, means that the operator reads at cluster scope with only Roles. It happens when the roles of a namespaced
install are applied without `--watch-namespaces`, for example in a hand-made manifest. The probes of the pod do
not look at the cache, so the pod stays `Running` and ready while its cache lists nothing: look at the log and
not only at the pod. A namespace that the flag names
and that has no Role gives the same error for that namespace.
