# Network policies and service meshes

A cluster that lets every pod talk to every other pod needs nothing from this page. In a namespace with a default-deny
NetworkPolicy, or in a service mesh that does not let a call through, a Treebind needs the connections below allowed,
and when one is not, the conditions say which. The examples are plain manifests that the owner of the namespace applies, with the
Git host and the namespaces of your cluster put in. The chart installs none of them ([why](#why-the-chart-installs-none-of-these)).

## What has to be allowed

| From | To | Port | When it is blocked |
| :-- | :-- | :-- | :-- |
| The sync pod | The cluster's DNS | 53, UDP and TCP | `Synced` is `False` with `FetchFailed`, and `GitHostReachable` is `False` with `HostNotResolved` |
| The sync pod | The Git host | 22 for ssh, 443 for https and for ssh over 443 | `Synced` is `False` with `FetchFailed`, and `GitHostReachable` is `False` with `ConnectionTimedOut` |
| The sync pod | The proxy of `spec.agent.network.httpsProxy`, instead of the Git host | The proxy's port | `Synced` is `False` with `FetchFailed`, and `GitHostReachable` is `False` with `ConnectionTimedOut`, in a message that says the proxy ([reaching a Git host](restricted-networks.md#a-proxy-to-the-git-host)) |
| The sync pod | The pods of the application, for a Treebind with `spec.hooks.postPull` | The port that the application listens on | `HookFailed` is `True` with `HookTimedOut`. The sync goes on ([the policy](#the-application-that-the-hook-calls)) |
| The operator | The sync pod | 8080, TCP | `AgentUnreachable` is `Unknown` with `PollFailing`, and `True` with `ConnectionFailed` after 3 minutes of failed polls |
| The operator | The pods of the application, for a Treebind with `spec.placement.mode: sidecar` | 18080, TCP | As above ([the sidecar](sidecar.md#the-network)) |

A blocked connection of the sync pod stops the sync, and the operator still reads the agent's report, which says what failed. A
Treebind that has synced before stays `Ready` while `Synced` is `False` with `FetchFailed`, and one that has never passed its first pull is
`Ready` `False` with `SyncPodNotReady` ([the status](agent-status.md#ready)). A blocked connection of the operator stops only the reading:
the sync goes on, and `Ready` does not change, but after the 3 minutes `Synced`, `Conflict`, `FilesLeftOut`, `GitHostReachable`, `VolumeRoomLow`, `PullsDelayed` and `HookFailed` are `Unknown` with the reason
`AgentUnreachable`, because the operator no longer knows ([the condition](agent-status.md#what-the-condition-says)). So a blocked Git
host is seen in `Synced` and `GitHostReachable`, and a blocked operator in `AgentUnreachable`.

Two more connections need no rule of yours. The kubelet's probes of the sync pod (`/readyz` and `/healthz` on port 8080) come from the
node, and the Kubernetes documentation says that traffic to and from the node that a Pod runs on is always allowed. The sync pod
makes no call to the Kubernetes API server, and has no token to make one with.

The policies below select the sync pods by their labels. The operator sets these on every sync pod, so one policy covers every
Treebind of the namespace:

```yaml
app.kubernetes.io/name: treebind
app.kubernetes.io/component: sync-agent
```

The operator's own pods have `app.kubernetes.io/name: treebind` too, so the `component` label is the one that tells the two
apart. `app.kubernetes.io/instance` is the name of the Treebind, for a policy of one Treebind. `spec.agent.labels` adds labels of your
own to the sync pod, which a policy may select instead.

A NetworkPolicy that selects a pod for egress, or for ingress, blocks every connection of that direction that no policy allows. So
`sync-agent-egress` below blocks all other egress of the sync pods and `sync-agent-allow-operator` all other ingress, with or without a
default-deny policy in the namespace: list in them everything that the Treebinds of the namespace need.

## The sync agent's egress

The agent runs `git` over ssh or https, and a Git command needs the DNS name of the host to resolve and the host to answer. The
policy below has a rule for each: the first for DNS and the second for the Git host.

### DNS

Cluster DNS answers on UDP and TCP port 53, from pods that carry the label `k8s-app: kube-dns` in `kube-system`, which is the label
that CoreDNS keeps. A cluster with NodeLocal DNSCache has its `node-local-dns` pods answer on an address of the node
([NodeLocal DNSCache](https://kubernetes.io/docs/tasks/administer-cluster/nodelocaldns/)), and the rule may have to name that address
as well; that is not tried here.

### The Git host

The host is an address outside the cluster, and the rule names it as an `ipBlock`. The ports are the ones of
`spec.repository.url`: 22 for `ssh://git@host/...` and 443 for `https://host/...`. A host that offers ssh over port 443, such as
`ssh.github.com`, is `ssh://git@ssh.github.com:443/<owner>/<repository>.git`, and needs port 443 only
([GitHub's page](https://docs.github.com/en/authentication/troubleshooting-ssh/using-ssh-over-the-https-port)).
A Treebind with `spec.agent.network.httpsProxy` connects to the proxy only, so the rule is for the proxy's address and port, and
none is needed for the Git host ([reaching a Git host](restricted-networks.md#a-proxy-to-the-git-host)).
A Treebind that authenticates as a [GitHub App](credentials.md#a-github-app) also calls the API of the host, to make its token, on
port 443: `api.github.com` for `github.com`, `api.<name>.ghe.com` for `<name>.ghe.com`, and the Git host itself, at `/api/v3`, for a
GitHub Enterprise Server. The rule names those addresses as well.
List only the ports that the Treebinds of the namespace use. The known hosts of a host on port 443 have the entry `[ssh.github.com]:443`,
which `ssh-keyscan -p 443` writes ([host keys](host-keys.md)).

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: sync-agent-egress
  namespace: apps
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: treebind
      app.kubernetes.io/component: sync-agent
  policyTypes: [Egress]
  egress:
  # DNS
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: kube-system
      podSelector:
        matchLabels:
          k8s-app: kube-dns
    ports:
    - {port: 53, protocol: UDP}
    - {port: 53, protocol: TCP}
  # The Git host: replace the address (203.0.113.10 is one that is kept for documentation)
  - to:
    - ipBlock:
        cidr: 203.0.113.10/32
    ports:
    - {port: 22, protocol: TCP}
    - {port: 443, protocol: TCP}
```

An address in the policy is a snapshot of the host's. GitHub says that it changes its addresses from time to time and does not
recommend allowing by IP address ([about GitHub's IP addresses](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/about-githubs-ip-addresses)),
and it publishes its ranges at `https://api.github.com/meta`. When the host gets a new address, the rule no longer lets the agent through, and
the sync fails with `Connection timed out` until someone changes the policy. For a host of that kind there are two ways:

- **Any public address, by port.** Allow the ports to every address that is not inside the cluster. It does not follow the host
  when it changes address, and it lets the sync pod open a connection on those ports to any host on the internet:

  ```yaml
    - to:
      - ipBlock:
          cidr: 0.0.0.0/0
          except: [10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16]
      ports:
      - {port: 22, protocol: TCP}
      - {port: 443, protocol: TCP}
  ```

  Put the ranges of your pods and services in `except` as well, when they are not inside the three that are private.
- **A policy by name.** A NetworkPolicy has no field for a host name, and a CNI that can match names does it with a resource of its
  own, so the example is not portable. Cilium has `toFQDNs` in a `CiliumNetworkPolicy`, which needs the DNS rule next to it so that
  Cilium sees the lookups ([Cilium's page](https://docs.cilium.io/en/stable/security/dns/)):

  ```yaml
  apiVersion: cilium.io/v2
  kind: CiliumNetworkPolicy
  metadata:
    name: sync-agent-egress
    namespace: apps
  spec:
    endpointSelector:
      matchLabels:
        app.kubernetes.io/name: treebind
        app.kubernetes.io/component: sync-agent
    egress:
    - toEndpoints:
      - matchLabels:
          "k8s:io.kubernetes.pod.namespace": kube-system
          "k8s:k8s-app": kube-dns
      toPorts:
      - ports:
        - {port: "53", protocol: ANY}
        rules:
          dns:
          - matchPattern: "*"
    - toFQDNs:
      - matchName: github.com
      toPorts:
      - ports:
        - {port: "22", protocol: TCP}
        - {port: "443", protocol: TCP}
  ```

  This one is put together from the example on Cilium's page and was not run for this page. Calico documents the same as
  `destination.domains` in an egress rule of its policy, in Calico Cloud and Calico Enterprise
  ([Calico's page](https://docs.tigera.io/calico-cloud/tutorials/applications/egress-controls)), and Antrea as `fqdn` in an egress rule of its
  ClusterNetworkPolicy ([Antrea's page](https://antrea.io/docs/main/docs/antrea-network-policy/)); the pages say what each needs and which
  version has it, and neither is tried here.

A Git server inside the cluster is a pod, and the rule names the pod, not an address. The port is the one that the pod listens on
and not the port of its Service: a NetworkPolicy cannot name a Service, it sees the pod that the Service chose. With the Git server of
[the quickstart](quickstart.md#2-start-a-git-server-in-the-cluster), a Service on port 22 in front of a pod on port 2222, a rule for port 22
lets nothing through and a rule for 2222 does, which a connection to the Service on port 22 showed on a kind cluster. Use this rule
in place of the second rule of `sync-agent-egress`:

```yaml
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: git-server
      podSelector:
        matchLabels:
          app: git-server
    ports:
    - {port: 2222, protocol: TCP}
```

### The application that the hook calls

A Treebind with [`spec.hooks.postPull`](reload-hook.md) calls a Service of its namespace after a pull. Policies add up, so the rule can be a policy
of its own next to `sync-agent-egress`, for the sync pod of the one Treebind:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: sync-agent-to-application
  namespace: home
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: treebind
      app.kubernetes.io/component: sync-agent
      app.kubernetes.io/instance: home-assistant   # the name of the Treebind
  policyTypes: [Egress]
  egress:
  - to:
    - podSelector:
        matchLabels:
          app: home-assistant                      # the labels of the application's pods
    ports:
    - {port: 8123, protocol: TCP}                  # the port of the pods
```

The policy names the pods and the port that they listen on, the `targetPort` of the Service, and not the Service. The lookup of the name
needs the rule for [DNS](#dns), and `HookFailed` says `HookUnreachable` without it. A policy for the ingress of the application has to let the sync
pod in as well, by the same three labels. With `spec.placement.mode: sidecar` the call comes from a pod of the application, which has none of
these labels.

### What the sync pod says when it is blocked

In each case that is blocked `Synced` is `False` with `FetchFailed` once the pulls have failed for four intervals, 2 minutes with the
default of 30 seconds, and its message says that the repository could not be asked. After the call to the Git
host failed, the agent probes the host once: it looks up the name and opens a connection to the port, with 5 seconds for each. The cause
that it finds is the reason of `GitHostReachable`, which `kubectl describe treebind <name>` shows next to `Synced`
([the condition](agent-status.md#githostreachable)). `Ready` does not change: a Treebind that has synced before stays `Ready`. On the kind
cluster of [the end of this page](#how-these-were-checked), with a Treebind of the Git server of `hack/dev-ssh.sh` over ssh:

| What the policy lets through | `GitHostReachable` | The log of the sync pod |
| :-- | :-- | :-- |
| Nothing | `False` with `HostNotResolved`, 49 seconds after the policy was applied: a pull, ssh's 20 seconds of DNS, 5 for the probe, and a poll | `ssh: Could not resolve hostname git-remote-ssh.treebind-dev.svc.cluster.local: Temporary failure in name resolution` |
| DNS, and not the Git host | `False` with `ConnectionTimedOut`, 80 seconds after: the wait of a pull that failed, ssh's connection timeout of 30 seconds, 5 for the probe, and a poll | `ssh: connect to host git-remote-ssh.treebind-dev.svc.cluster.local port 22: Connection timed out` |
| DNS and the Git host, with a port in `spec.repository.url` that nothing listens on | `False` with `ConnectionRefused`, at the first try. The policy lists only the port that the Git server listens on, and kindnet let the connection to the other port reach the pod, which refused it; a network plugin that drops it says `ConnectionTimedOut` | `ssh: connect to host 10.244.0.16 port 2223: Connection refused` |
| DNS and the Git host | `True` with `Reachable`, at the first call that got an answer, 59 seconds after the rule was added | |

The message of the condition names neither the host nor its address, because everyone who can read the Treebind reads it: the log of the sync
pod (`kubectl -n <namespace> logs <name>-sync-0`) has the words of Git, and a line that says what the probe found, with the address it tried:

```
msg=reachability check=Reachability outcome=Failed reason=ConnectionTimedOut message="the last call to the Git host failed, and a TCP connection to port 22 of git-remote-ssh.treebind-dev.svc.cluster.local (10.96.84.125) could not be opened within 5s: dial tcp 10.96.84.125:22: i/o timeout"
```

Over https a policy that drops the packets holds the call until its deadline, 2 minutes for the first question of a pull, because Git
waits longer than that for a connection; the probe follows it. A port that a Service does not have goes nowhere in the cluster, and on the
kind cluster here the probe said `ConnectionTimedOut` for it while ssh, after 21 seconds, said `Connection refused`, from outside the cluster.

The agent tries again by itself, and waits longer after each failure, up to ten
minutes ([pulling](pull.md)). To not wait for it, delete the sync pod after the policy is changed: `kubectl -n <namespace> delete pod <name>-sync-0`.
The state is on the claim, and the new pod pulls at once.

## The operator reaching the agent

Every 30 seconds the operator asks the agent of each Treebind for its report: `GET /status` on port 8080 of
`<name>-sync-0.<name>-sync.<namespace>.svc`, with a token of its own service account
([the status endpoint](adr/0011-the-agent-status-endpoint.md)). In a namespace with a default-deny policy for ingress, the call does not get
through. On a kind cluster the first failed poll made `AgentUnreachable` `Unknown` with `PollFailing`, and after the 3 minutes of failed
polls it was `True` with `ConnectionFailed`, about four and a half minutes after the policy was applied, with this message:

```
AgentUnreachable=True/ConnectionFailed: The operator cannot reach the sync agent: the sync pod did not answer in time. A network policy or a service mesh may be blocking it: the operator has to be allowed to reach port 8080 of the sync pod
```

The policy lets the operator's pods in, on that port. Because it selects the sync pods, it also keeps every other pod away from the port,
which ADR 0011 leaves to a NetworkPolicy:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: sync-agent-allow-operator
  namespace: apps
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: treebind
      app.kubernetes.io/component: sync-agent
  policyTypes: [Ingress]
  ingress:
  - from:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: treebind-system
      podSelector:
        matchLabels:
          control-plane: controller-manager
    ports:
    - {port: 8080, protocol: TCP}
```

`treebind-system` is the namespace that the chart installs the operator into by default. **If you installed the release into another
namespace, put that one here and in `operator-egress` below**; `kubectl get pods -A -l control-plane=controller-manager` shows it. A
policy that names the wrong namespace matches no pod, and the operator stays unable to reach the agent without a word of why.
`control-plane: controller-manager` is a label that the chart and the kustomize deployment both put on the operator's pods. The next poll after the policy is applied reads the report, and `AgentUnreachable` goes back to
`False` with `ReportReceived`, and `Synced` to what the agent says: that took about half a minute on the kind cluster, and a failed poll is
tried again after a minute at most.

### When the namespace of the operator is restricted too

The chart's `networkPolicy.enabled` restricts ingress of the operator to the metrics port, for scrapers from namespaces that carry
the label `metrics: enabled`. The operator serves nothing else that another pod calls, unless you turn on the receiver of the webhook of the Git host
(`receiver.enabled`, [the webhook](webhook.md#the-network)) or the admission webhook of the sidecar (`webhook.enabled`): the chart opens the port of each with a policy of its own when
`networkPolicy.enabled` is set, and a default-deny policy of yours needs a rule for each port that you use. The kubelet's probes come from the node.
Without those two, that value, or a default-deny policy for ingress, needs nothing more for Treebind.

A default-deny policy for egress in the operator's namespace needs three rules for it to work:

- **DNS**, as above: the operator finds a sync pod by the name `<name>-sync-0.<name>-sync.<namespace>.svc`.
- **The sync pods**, on port 8080, in every namespace that has a Treebind.
- **The Kubernetes API server**, which the operator watches and writes to all the time. The address that a policy has to name is the one of
  the API server's endpoints, not of the `kubernetes` Service, because the policy is checked after the Service is resolved
  (`kubectl get endpoints kubernetes`), and its port is the port that it shows, which is 6443 on the kind cluster tried here. The rule
  is an address like the one of the Git host, and has the same limit.

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: operator-egress
  namespace: treebind-system
spec:
  podSelector:
    matchLabels:
      control-plane: controller-manager
  policyTypes: [Egress]
  egress:
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: kube-system
      podSelector:
        matchLabels:
          k8s-app: kube-dns
    ports:
    - {port: 53, protocol: UDP}
    - {port: 53, protocol: TCP}
  - to:
    - namespaceSelector: {}
      podSelector:
        matchLabels:
          app.kubernetes.io/name: treebind
          app.kubernetes.io/component: sync-agent
    ports:
    - {port: 8080, protocol: TCP}
  # The API server: the address and port of `kubectl get endpoints kubernetes`
  - to:
    - ipBlock:
        cidr: 203.0.113.20/32
    ports:
    - {port: 6443, protocol: TCP}
```

## Service meshes

A mesh reads what it should do for a pod from the annotations of the pod, and the sync pod is made by the operator, so the annotations
below go into `spec.agent.annotations` of the Treebind ([RBAC](rbac.md) says what that field allows). A mutating webhook that injects a
proxy acts on the sync pod as on any pod.

The Istio settings were tried on a kind cluster, with Istio 1.30.8 in sidecar mode, as [the end of this page](#how-these-were-checked)
says. The Linkerd ones were not run: they are the annotations that Linkerd documents, with the page of each named, and what a setting does
is what that page says it does.

What can go wrong is in two places. The operator calls port 8080 in plain HTTP, from a pod that may not be in the mesh, and the sync
pod calls the Git host over ssh or https, which a mesh may only let out for hosts that it knows. With a network policy as well, the
egress rules of the sync pod have to let its proxy reach the mesh's control plane: Istio's page of ports names port 15012 of istiod
for its xDS and CA service over TLS
([Istio, ports](https://istio.io/latest/docs/ops/deployment/application-requirements/)). A policy that lets it, beside
`sync-agent-egress`, is below with the Istio settings; it was not run.

### Istio

The annotations are in [Istio's reference](https://istio.io/latest/docs/reference/config/annotations/):

```yaml
spec:
  agent:
    annotations:
      # The operator's call reaches the agent without the sidecar
      traffic.sidecar.istio.io/excludeInboundPorts: "8080"
      # The traffic to the Git host does not go through the sidecar either
      traffic.sidecar.istio.io/excludeOutboundPorts: "22,443"
```

With a NetworkPolicy that denies egress, the sidecar of the sync pod needs a way to istiod as well. This one allows port 15012 of
every pod of the namespace that istiod runs in, `istio-system` unless you installed it elsewhere, which is the port that Istio's page names.
It was not run with a policy on the sync pods:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: sync-agent-egress-istiod
  namespace: apps           # the namespace of the Treebinds
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: treebind
      app.kubernetes.io/component: sync-agent
  policyTypes: [Egress]
  egress:
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: istio-system
    ports:
    - {port: 15012, protocol: TCP}
```

- `excludeInboundPorts` is "a comma separated list of inbound ports to be excluded from redirection to Envoy". It is for a sync pod whose
  sidecar takes only mutual TLS on port 8080, which refuses the operator's plain call when the operator is not in the mesh: a
  `PeerAuthentication` in `STRICT` mode means "TLS with client cert must be presented"
  ([PeerAuthentication](https://istio.io/latest/docs/reference/config/security/peer_authentication/)). The polls then fail, and the
  condition is the one of a blocked call: `ConnectionFailed`. Port 8080 gets no mesh policy then, such as an `AuthorizationPolicy`: the
  agent still checks the token, and the NetworkPolicy above keeps other pods away. The other ways are to put the operator in the mesh as
  well, or to leave the port in the mesh and let a plain call in on it, with a `PeerAuthentication` for the sync pods. Istio says that
  `portLevelMtls` applies "only when a workload selector is specified" and names the port of the workload:

  ```yaml
  apiVersion: security.istio.io/v1
  kind: PeerAuthentication
  metadata:
    name: sync-agent-status
    namespace: apps
  spec:
    selector:
      matchLabels:
        app.kubernetes.io/component: sync-agent
    mtls:
      mode: STRICT
    portLevelMtls:
      8080:
        mode: PERMISSIVE
  ```

- `excludeOutboundPorts` is "a comma separated list of outbound ports to be excluded from redirection to Envoy". It is for a mesh with
  `outboundTrafficPolicy` `REGISTRY_ONLY`, in which the proxy "blocks any host without an HTTP service or service entry defined within
  the mesh", so the pull cannot reach the Git host: the ssh of Git says `kex_exchange_identification: read: Connection reset by peer`. The
  way that Istio recommends is a `ServiceEntry` for the host, and the default, `ALLOW_ANY`, lets a call to an unknown host pass
  ([Istio, egress](https://istio.io/latest/docs/tasks/traffic-management/egress/egress-control/)).

### Linkerd

The annotations are in [Linkerd's reference](https://linkerd.io/2/reference/proxy-configuration/):

```yaml
spec:
  agent:
    annotations:
      # The operator's call reaches the agent without the proxy
      config.linkerd.io/skip-inbound-ports: "8080"
      # The traffic to the Git host does not go through the proxy
      config.linkerd.io/skip-outbound-ports: "22,443"
```

- `skip-inbound-ports` is for "ports that should skip the proxy and send directly to the application", and `skip-outbound-ports` for
  "outbound ports that should skip the proxy", which Linkerd says is set on the source of the traffic, here the sync pod
  ([protocol detection](https://linkerd.io/2/features/protocol-detection/)).
- The inbound one is for a pod or a namespace with a stricter `config.linkerd.io/default-inbound-policy` than the default, which is
  `all-unauthenticated`: `all-authenticated` lists only meshed clients as allowed, so an operator outside the mesh is not among them,
  and `cluster-unauthenticated` lets in meshed and unmeshed clients of the same cluster
  ([authorization policy](https://linkerd.io/2/reference/authorization-policy/)).
- The outbound one is for a mesh that gets in the way of the traffic to the Git host. It is not needed when that traffic passes.

A service mesh that encrypts pod traffic also protects the report on its way, which
[ADR 0011](adr/0011-the-agent-status-endpoint.md) leaves to such a mesh. Skipping the proxy for port 8080 gives that up, and the token
and the network policy are what is left: the token reads only this agent's report and expires in minutes.

## Why the chart installs none of these

A policy of this page lives in the namespace of the Treebinds, which is not the namespace of the release, and its content is what the
owner of that namespace knows: the address of the Git host, the labels of the DNS pods, the address of the API server. A policy that
selects the sync pods blocks everything that it does not list, so a value of the chart that renders one with an address that is
wrong, or that is out of date, stops every sync of a namespace without a message of the chart's. The chart keeps to
what it already does, `networkPolicy.enabled` for the operator's own pod, and does not change a default install.

## How these were checked

The manifests were applied on a kind cluster, Kubernetes 1.37, whose own network plugin (kindnet) enforces NetworkPolicy for ingress and
for egress, which a pod that was denied by a policy and could not connect showed before anything else was tried. The Git server was the one of
`hack/dev-ssh.sh`, in another namespace. What was seen:

- With a default-deny policy for egress in the namespace and no rule, the Treebind said `FetchFailed` with `Could not resolve hostname`;
  with the DNS rule only, `Connection timed out`; with `sync-agent-egress` it synced, with the Git host given by an `ipBlock` of the pod's
  address and by the pod selectors of the rule for a Git server in the cluster.
- With `sync-agent-egress` on a Treebind of that Git server and its rules taken away one at a time, `GitHostReachable` said
  `HostNotResolved` without the DNS rule, `ConnectionTimedOut` with the DNS rule only, and `True` with `Reachable` again with the rule for
  the Git server; `spec.repository.url` with the address of the Git server's pod and a port that nothing listens on said
  `ConnectionRefused`. In the same pod, outside the agent, the probe and Git agreed for a name that does not exist (`HostNotResolved`
  at once), a closed port (`ConnectionRefused`) and an IPv6 address in the IPv4 cluster (`NetworkUnreachable`).
- With a default-deny policy for ingress and no rule, `AgentUnreachable` turned `True` with `ConnectionFailed` as shown above; with
  `sync-agent-allow-operator` it was `False` with `ReportReceived` again.
- With a default-deny policy for egress in the namespace of the operator and no rule, the polls failed, and the operator kept reading and
  writing the Treebinds through the API server; with `operator-egress` the polls worked.
- With Istio 1.30.8 installed from its Helm charts (`base` and `istiod`, with `outboundTrafficPolicy` `REGISTRY_ONLY`), in a namespace with
  sidecar injection: a Treebind of the in-cluster Git server synced, and the operator, which is not in the mesh, read its report with no
  setting and no `PeerAuthentication`. With a `PeerAuthentication` of `STRICT` for the namespace, `AgentUnreachable` was `True` with
  `ConnectionFailed` after 3 minutes. With `traffic.sidecar.istio.io/excludeInboundPorts: "8080"` in `spec.agent.annotations` it was `False`
  again within 90 seconds, and so it was with the annotation taken off and a `PeerAuthentication` with `selector` and
  `portLevelMtls: {8080: {mode: PERMISSIVE}}` next to the `STRICT` one. A Treebind of `ssh://git@github.com/...` failed with the reset
  of the connection quoted above, and with `traffic.sidecar.istio.io/excludeOutboundPorts: "22,443"` it reached GitHub, where the key was refused.
- Against GitHub, from the same cluster, the rule for the Git host, with the `git` ranges of `api.github.com/meta` as its addresses, let `https://github.com/...` sync, and
  let ssh reach `github.com` on port 22 and `ssh.github.com` on port 443, where the key was refused: before it, both ssh addresses said
  `Connection timed out`. The rule for any public address, with its three private ranges in `except`, let those two through and not
  port 80, and without the `except` it also let a pod of the cluster on port 443 through.

Not tried: the rule for the API server (the kind cluster has one node, the API server is on the node of the operator, and traffic to the
node is always allowed, so the operator kept its access without the rule), the Cilium manifest, Linkerd, Istio with the default
`ALLOW_ANY`, with its ambient mode or with its CNI plugin, NodeLocal DNSCache, and a cluster of IPv6.

## Try it before relying on it

A pod with the labels of the sync pod is selected by the same policies, so the rules can be tried without a Treebind and without
waiting for a pull. The `busybox` image has `nc`:

```sh
kubectl -n apps run probe --image=busybox --labels=app.kubernetes.io/name=treebind,app.kubernetes.io/component=sync-agent -- sleep 3600
kubectl -n apps exec probe -- nslookup github.com
kubectl -n apps exec probe -- nc -zv -w 5 github.com 22
kubectl -n apps delete pod probe
```
