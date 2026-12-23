# Pulling at once: the webhook of the Git host

By default the agent asks the repository at every `spec.sync.interval`, so a push is in the directory within about one interval (at most 1.2 times it,
or longer where [the budget of the Git host](pull.md#a-budget-for-each-git-host) raises it). With a
webhook the Git host says that something was pushed, and the agent pulls within seconds. The poll goes on as it was: a delivery that is
lost, refused or limited costs only the wait for the next poll. This page is for the person who runs the cluster and the repository:
what to switch on, what to put at the Git host, how to read what it answers, and what a caller that is not the Git host can do.

> **Not yet tried against a real Git host.** The tests send deliveries that are signed the way GitHub, GitLab and Gitea sign them
> (the test vector of GitHub's documentation is one of them), and the end-to-end test on kind sends a signed and a forged delivery
> through the Service. The first delivery of a real host needs a host that can reach your cluster.

## How it works

```
Git host --HTTPS--> ingress or gateway --HTTP--> receiver (in the operator) --> agent of the Treebind
                    (the TLS ends here)          limits, forwards              checks the signature, pulls
```

- **The receiver** is a server in the operator, off by default. It takes `POST /v1/webhooks/<namespace>/<name>`, where the name is the
  Treebind's. It finds the Treebind from the path, so nothing in the body is read to find out whom a delivery is for.
- **The operator never reads the secret of the webhook.** It cannot tell a genuine delivery from a forged one, so it only limits what it
  takes and hands the body and the two headers of the host to the agent, with its own token for that one Treebind ([ADR 0088](adr/0088-the-operator-receives-the-webhook-of-the-git-host-and-limits-what-it-forwards.md)).
- **The agent checks the signature** with the Secret that is mounted in its pod, and only a signed push asks for a pull. Nothing of what
  a delivery carries is applied: not a branch, not a commit, not a path. A delivery says that something changed, and the pull finds out
  what ([ADR 0087](adr/0087-the-agent-checks-the-webhook-of-the-git-host-and-asks-its-own-loop-for-a-pull.md)).
- **The pull is the same pull.** It keeps its checks, the writer lock and the wait after a failure: a delivery is ignored while the last
  pull failed, and it never brings a pull closer than 10 seconds to the end of the last one. A delivery that comes after the checkout and
  before the first pull brings that pull at once. Before the checkout, or while the agent waits for the writer lock, it has no pull
  loop to ask and answers `503`.
- **A Treebind in the mode `sidecar` takes it too.** The operator asks the pods of the application that run the agent, and the one that
  holds the writer lock takes the delivery ([the sidecar](sidecar.md)).

## What you need

1. [The receiver switched on](#1-switch-the-receiver-on), with a Service in the operator's namespace.
2. [An ingress or a gateway](#2-reach-it-over-tls) that takes the TLS and sends `/v1/webhooks/` to that Service.
3. [A Secret](#3-make-the-secret-and-name-it-in-the-treebind) that the Git host and the Treebind share, named in `spec.repository.webhook`.
4. [The webhook at the Git host](#4-make-the-webhook-at-the-git-host).

## 1. Switch the receiver on

With the chart:

```sh
helm upgrade --install treebind oci://ghcr.io/treebind/charts/treebind --version 0.1.0-beta.2 \
  --namespace treebind-system --create-namespace --set receiver.enabled=true
```

> **New in `v0.1.0-beta.1`.** The receiver and `spec.repository.webhook` are not in `v0.0.1-alpha.8` or any release before it. On a
> release that is already installed, keep the values that it was installed with (`--reset-then-reuse-values`, or the file of your
> values), or `helm upgrade` puts the defaults back.

`receiver.port` is the port that the operator serves it on, 8082 by default, and the chart makes a ClusterIP Service for it,
`treebind-receiver-service` with the release `treebind`, on port 80. The chart makes no Ingress and no route: which one your cluster
runs is for you to choose.

With kustomize, add the component to an overlay of `config/default`:

```yaml
components:
- ../components/webhook-receiver
```

It makes the same Service and sets `WEBHOOK_RECEIVER_BIND_ADDRESS` on the operator, which makes its pods roll. The overlay must not set a
`namePrefix` or a `namespace` of its own, which would rename the Service that the examples below name: change them in `config/default`
(the comment of the component says why). Every replica of the operator serves the receiver, leader or not, and the Service reaches all
of them.

Without it nothing listens, and the polls are as they were. With it, a Treebind that has no `spec.repository.webhook` is answered `404`
and polls as it did.

## 2. Reach it over TLS

The receiver speaks plain HTTP, so the TLS ends at the ingress or the gateway that your cluster has. **A Git host must reach it over
HTTPS:** GitLab sends its secret token in a header as it is, which anyone on the way reads without TLS, and the other two sign the body but
send it in the clear. Send only `/v1/webhooks/`: the receiver serves nothing else, and the operator's other ports are not on the Service.
The Ingress and the route are in the namespace of the Service, since they name it.

An Ingress, with a certificate that you have in the Secret `treebind-webhook-tls`:

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: treebind-webhook
  namespace: treebind-system
spec:
  ingressClassName: nginx
  tls:
  - hosts: [treebind.example.com]
    secretName: treebind-webhook-tls
  rules:
  - host: treebind.example.com
    http:
      paths:
      - path: /v1/webhooks/
        pathType: Prefix
        backend:
          service:
            name: treebind-receiver-service
            port:
              number: 80
```

A route of the Gateway API, on a Gateway of yours whose listener has the certificate:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: treebind-webhook
  namespace: treebind-system
spec:
  parentRefs:
  - name: public
    namespace: gateways
  hostnames: [treebind.example.com]
  rules:
  - matches:
    - path:
        type: PathPrefix
        value: /v1/webhooks/
    backendRefs:
    - name: treebind-receiver-service
      port: 80
```

The name of the class, of the Gateway and of the host are examples. The listener of the Gateway has to admit routes of the namespace of
the route (`allowedRoutes.namespaces`, which is `Same` by default, the namespace of the Gateway), or the route is not attached. The delivery is a body of at most 1 MiB, and an ingress that has
a smaller limit answers `413` before the receiver is reached.

## 3. Make the Secret, and name it in the Treebind

The secret is a value that you make, and it is the same at the Git host and in the Secret of the Treebind's namespace. The agent reads
the file of the Secret at every delivery, so a changed Secret is used as soon as the kubelet has updated the file, which takes up to a minute
or two, and the deliveries in between get `401`. A line break at the end of the value is not part of the secret.

```sh
openssl rand -hex 32 | tr -d '\n' | kubectl create secret generic grafana-webhook --namespace apps --from-file=secret=/dev/stdin
# when you paste it at the Git host, and nowhere else:
kubectl get secret grafana-webhook --namespace apps -o jsonpath='{.data.secret}' | base64 -d
```

```yaml
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: grafana
  namespace: apps
spec:
  repository:
    url: https://github.com/example/dashboards.git
    branch: main
    auth:
      tokenSecretRef: {name: dashboards-token, key: token}
    webhook:
      provider: GitHub
      secretRef: {name: grafana-webhook, key: secret}
  target:
    claimName: grafana-data
  sync:
    direction: pull
```

`provider` is `GitHub`, `GitLab` or `Gitea`. It is named and not guessed from the address of the repository, which a host that runs on its
own name does not give away. The Secret does not have to be there for the Treebind to sync: until it is, the agent cannot check a delivery
and the delivery gets `502`, and the polls go on.

## What each Git host sends

| Provider | The signature | The event | What starts a pull |
| :-- | :-- | :-- | :-- |
| `GitHub` | `X-Hub-Signature-256`, `sha256=` and the HMAC-SHA256 of the body | `X-GitHub-Event` | `push`. A `ping`, which GitHub sends when the webhook is made, is answered `200` |
| `Gitea` | `X-Gitea-Signature`, the HMAC-SHA256 of the body | `X-Gitea-Event` | `push` |
| `GitLab` | `X-Gitlab-Token`, the secret as it is | `X-Gitlab-Event` | `Push Hook` |

The agent checks the signature first, with a comparison that takes the same time whatever is right of it, and only then looks at the
event. An event that is not in the last column is answered `204` by the receiver, signed or not, and asks for nothing: an issue, a release,
the push of a tag at GitLab. A push of any branch or tag of GitHub or Gitea asks for a pull, and a pull of a branch that did not change does nothing.

## 4. Make the webhook at the Git host

The address is `https://<your host>/v1/webhooks/<namespace>/<name>`, for the Treebind `<name>` of the namespace `<namespace>`, and the
secret is the one of the step before. A repository that several Treebinds follow needs a webhook for each.

- **GitHub:** in the repository, Settings, Webhooks, Add webhook. *Payload URL* is the address, *Content type* `application/json`, *Secret*
  the secret, *SSL verification* enabled, and *Just the push event*. GitHub sends a `ping` at once: it is `200` in *Recent Deliveries*
  when the receiver, the Treebind and the secret are right.
- **GitLab:** in the project, Settings, Webhooks. *URL* is the address, *Secret token* the secret, the trigger *Push events*, and *Enable
  SSL verification*. A GitLab that runs in your own network may refuse an address of the local network until the administrator allows
  requests to it from webhooks. *Test*, and then *Push events*, sends a push.
- **Gitea:** in the repository, Settings, Webhooks, Add Webhook, Gitea. *Target URL* is the address, *HTTP Method* `POST`, *POST Content
  Type* `application/json`, *Secret* the secret, and the trigger *Push Events*. Gitea does not call a private address by
  default (`ALLOWED_HOST_LIST` under `[webhook]`), so an ingress that has one needs it allowed. Forgejo sends the same headers, and
  has not been tried here.

## What the answers mean

The delivery log of the Git host shows the status that the receiver answered, and the receiver gives back the answer of the agent, so
the status says why. The second column is how the receiver counts it ([below](#what-is-counted)).

| Status | Counted as | What it says | What to do |
| :-- | :-- | :-- | :-- |
| `202` | `accepted` | A push that was signed. The agent asked for a pull | Nothing |
| `200` | `accepted` | A `ping` that was signed. The secret is right | Nothing |
| `204` | `ignored` | An event that starts no pull, or a delivery whose event the receiver does not take | Choose *push events* at the host |
| `204` | `ignored` | The Treebind is [suspended](agent-status.md#a-suspended-treebind). The signature is not checked, because no agent runs that could, so a `ping` that gets it does not show that the secret is right | Nothing: the first pull after the pause gets what was pushed |
| `400` | `refused` | The body could not be read, as when the caller broke the connection | Nothing: the poll covers it |
| `401` | `refused` | No signature header, or a signature that is not right | Make the secret at the host and in the Secret the same, and check `provider` |
| `404` | `unknown` | No Treebind of that name takes a webhook, or the path is not of the form `/v1/webhooks/<namespace>/<name>`, or the operator does not watch the namespace. The answer is the same for all of them | Check the path, and `spec.repository.webhook` of the Treebind |
| `405` | `refused` | The method is not `POST` | Nothing: only the Git host posts |
| `413` | `refused` | The body is larger than 1 MiB | Nothing: the poll covers it |
| `429` | `limited` | The Treebind has had its share of deliveries, or the receiver all of its share. `Retry-After` says when to come back | Nothing: the poll covers it |
| `502` | `failed` | The operator could not give the delivery to the agent: it could not be reached, it could not read its Secret, it takes no webhook, or it refused the operator's token (the answer that the agent gives then carries `WWW-Authenticate: Bearer`, which says that the fault is not the caller's) | The log of the sync pod says if the secret cannot be read; the log of the operator says the rest |
| `503` | `limited` | The receiver holds as many deliveries as it can at once. `Retry-After` is 1 second | Nothing: the poll covers it |
| `503` | `failed` | The Treebind has no agent that syncs yet: the pod is not running, it has not made its checkout, or it waits for the writer lock. `Retry-After` is 30 seconds. An agent that is answering as many calls as it takes at once says `Retry-After` 1 | Wait, or see [the status of the Treebind](agent-status.md) |

The operator logs some of the `502`s and none of the `503`s. If the Git host sees `502` or `503` and `treebind_webhook_deliveries_total`
grew on no replica, the ingress answered: the receiver is off, or no pod of the operator is ready behind the Service.

A Git host does not always send a delivery again after a status that is not `2xx`, and one may stop calling a webhook that keeps
failing: GitLab disables such a webhook, and says so in its settings, until a person turns it on again. The poll covers what is lost
in the meantime.

The agent logs `a push of the Git host asked for a pull` for each push that asked, and warns `the secret of the webhook cannot be read`
when the Secret or its key is missing.

## What the receiver limits

The receiver is open to whoever can reach the path, and it cannot check a signature, so what it does before the agent has checked one
is bounded. The rates and the places are those of each replica of the operator: replicas count apart, and the Service sends a delivery to any of
them, so with two replicas, the default, a caller can have up to twice the rates and the places, and with N up to N times. The limits are
not settings.

| Limit | The number | Beyond it |
| :-- | :-- | :-- |
| A body | At most 1 MiB, by the length that the caller says and by what it sends | `413` |
| One Treebind | 1 delivery for each 10 seconds, with a burst of 3 | `429` |
| All Treebinds | 10 each second, with a burst of 50 | `429` |
| At once | 32 deliveries forwarded at the same time | `503` |
| Connections | 256 connections, with no keep-alive | The rest wait in the queue of the listener |
| Time | The headers within 5 seconds, the whole request within 15 seconds, the answer within 25 seconds | The connection is let go |

A delivery that is refused before the limits (an unknown path, a wrong method, no signature header, an event that starts nothing, a
body that says in its length that it is too large) takes nothing from them. One that has the headers of the provider takes a delivery of the Treebind, whether its
signature is right or not, because the operator cannot tell. A delivery that is turned away at the limit of all, or at the limit of
those at once, gives back what it took.

## What is counted

`treebind_webhook_deliveries_total{result}` counts every request that the receiver answers, by one of six results, which all start at 0.
No label names a Treebind or a namespace, since a caller could make any number of them with the path. Both replicas count, as the
[metrics page](metrics-and-events.md#metrics) says.

- `accepted`: the agent took it, a push or a ping.
- `ignored`: an event that starts nothing, or a delivery for a Treebind that is suspended.
- `refused`: a method, a missing signature, a body that could not be read or was too large, or a signature that the agent refused.
- `limited`: the Treebind or the receiver had no delivery left, or the receiver was full.
- `unknown`: a path that names no Treebind that takes a webhook.
- `failed`: the agent or the operator could not do it.

`refused` is the series that grows when someone tries a secret. None of the counts is of a genuine delivery until the agent says so.

## The network

The receiver needs one connection in and none that is new out.

- **In:** from the ingress or the gateway to the port of the receiver on the pods of the operator, 8082 by default. Where
  `networkPolicy.enabled` is set the chart makes a policy that opens that port, to every source, or to the peers that you list in
  `receiver.allowFrom`, which are the entries of `from` of a NetworkPolicy:

  ```yaml
  networkPolicy:
    enabled: true
  receiver:
    enabled: true
    allowFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: ingress-nginx
  ```

  With kustomize the policy is a component of its own, `config/components/webhook-receiver-network-policy`, for an overlay that has
  `config/network-policy` or policies of its own. A policy that selects the pods of the operator makes them deny every ingress that no policy
  allows, so added to an overlay that has none it would cut off the scraping of the metrics and, with the admission webhook of the
  sidecar, the calls of the API server to it.
- **Out:** the receiver calls the agent on the port of its status, 8080 (18080 in the pods of a sidecar), which is the call that
  the operator already makes for the status. A namespace that lets the operator read the status lets it deliver
  ([network policies](network-policies.md)).

## What a caller that is not the Git host can do

Without the secret, or a signed delivery to send again, a caller cannot ask for a pull: the agent refuses its signature. A caller that
has captured a signed delivery (on the plain HTTP between the ingress and the operator, in the logs of the ingress, or in the list of
recent deliveries that a Git host shows to the people who administer the repository) can send it again, and gets a pull every 10 seconds at
most, which is one question to the Git host and applies nothing of the delivery: nothing in a delivery is bound to a time. A caller that
knows the path of a Treebind and sets the headers of its provider can use up the deliveries that the receiver gives that Treebind, one in
10 seconds, and the genuine deliveries of those seconds then wait for the poll. A caller that floods the receiver does the same for all
Treebinds. Where the Git host disables a webhook that keeps failing, such a flood can turn it off until a person turns it on again, and
the Treebind pulls at its interval until then. That is what keeping the secret away from the operator costs, and the poll is what covers it. To narrow it, let the ingress take only the addresses that the Git host calls
from (GitHub publishes them in the `hooks` of its `meta` API), and the policy only the ingress. The [threat model](threat-model.md#a-caller-of-the-receiver-8)
lists the rows.

## What it does not do

- It does not match a delivery to a Treebind by the address of the repository: the path says which Treebind.
- It writes no condition, no event and no field of the status for a delivery, so the delivery log of the Git host is where to look.
- It does not push to the Git host: a webhook of a Git host only says that something changed there.
- It does not change the polls. `spec.sync.interval` stays the fallback, and may be longer than it was when deliveries arrive.

[Credentials](credentials.md) say how the agent signs in to the repository, which is another secret than this one.
