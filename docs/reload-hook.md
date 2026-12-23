# Tell your application to reload after a pull

Many applications read their files when they start and when they are asked to, and not when a file changes. With `spec.hooks.postPull` the
agent makes one HTTP request to your application after each pull that changed files, so that it reads them again. This page says what the
request is, how to set it up, which calls some applications have for it, and what it cannot do.

> **New in the release after `v0.1.0-beta.1`.** `spec.hooks` is not in `v0.1.0-beta.1` or any release before it.

## Set it up

You need a Service in the namespace of the Treebind that reaches the application, the path that makes it reload, and a credential if it
asks for one. For [Home Assistant](https://www.home-assistant.io/), with a token in the Secret `home-assistant-reload`:

```yaml
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: home-assistant
  namespace: home
spec:
  repository:
    url: https://github.com/example/home-assistant-config.git
    branch: main
    auth:
      tokenSecretRef: {name: home-assistant-git, key: token}
  target:
    claimName: home-assistant-config
  sync:
    direction: pull
  hooks:
    postPull:
      service: {name: home-assistant, port: 8123}
      path: /api/services/homeassistant/reload_all
      auth:
        bearerTokenSecretRef: {name: home-assistant-reload, key: token}
      paths: ["**/*.yaml"]
      timeout: 30s
```

Only `service` and `path` are needed:

| Field | What it is | Without it |
| :-- | :-- | :-- |
| `service` | The name and the port number of a Service of the same namespace. It is not an address, and names no other namespace | |
| `path` | What is asked of the application, from the slash on, with a query if it needs one. Everyone who can read the Treebind reads it, so put no key in it | |
| `method` | `POST` or `PUT` | `POST` |
| `headers` | Up to 16 headers of your own. Everyone who can read the Treebind reads them, so put no key in one. `Authorization` is not one of them: use `auth` | None |
| `auth` | `bearerTokenSecretRef`, a key of a Secret that holds a token, or `basicSecretRef`, a Secret with the keys `username` and `password` | No credential |
| `paths` | Patterns, written as those of [`spec.paths`](api-reference.md#specpathsinclude). Only a pull that changed one of these files makes the call | Every change makes it |
| `payload` | `ChangedPaths` sends [the names of the files that changed](#what-is-sent) | `None`: no body |
| `timeout` | How long the application may take to answer, from 1 to 50 seconds. The agent pulls and commits nothing meanwhile | 10 seconds |

The [API reference](api-reference.md#spechookspostpull) has the rules of each. A change of them replaces the sync pod. With
[`spec.placement.mode: sidecar`](sidecar.md) the agent is in the pods of the application, which you make again after a change.

The Secret does not have to be there for the Treebind to sync. The agent reads it at each call. A token that you replace reaches the agent
within a minute or two, and the next call uses it. The operator never reads it.

## Calls that some applications have

These are from the documentation of each application. [Home Assistant](recipes/home-assistant.md), [Node-RED](recipes/node-red.md)
and [Prometheus](recipes/prometheus-rules.md) have a recipe whose commands are tested. Grafana has not been tried with Treebind:

| Application | `path` | Also needed |
| :-- | :-- | :-- |
| [Home Assistant](https://www.home-assistant.io/integrations/homeassistant/) | `/api/services/homeassistant/reload_all` | A long-lived access token of an administrator as `bearerTokenSecretRef`: another user gets a 401. It reloads the YAML that can be reloaded without a restart. Leave `payload` out, because the body is the data of the action |
| [Node-RED](https://nodered.org/docs/api/admin/methods/post/flows/) | `/flows` | The header `Node-RED-Deployment-Type` with the value `reload`, which reads the flows from the disk and restarts all nodes. When `adminAuth` is set, a token of a user who may write flows. One from the login of Node-RED ends after 7 days, unless `sessionExpiryTime` says otherwise, and the call is `HookUnauthorized` from then on: give the hook a token of its own with [the function `tokens`](https://nodered.org/docs/user-guide/runtime/securing-node-red) of `adminAuth`. It answers a 204 for a file that is not valid JSON too, and then runs no flow, so `HookFailed` does not say it |
| [Prometheus](https://prometheus.io/docs/prometheus/latest/management_api/) | `/-/reload` | Prometheus started with `--web.enable-lifecycle` |
| [Grafana](https://grafana.com/docs/grafana/latest/developers/http_api/admin/) | `/api/admin/provisioning/alerting/reload`, and the same with `datasources`, `dashboards`, `plugins` or `access-control` | `basicSecretRef` with a Grafana server administrator, or in Grafana Enterprise a user with the permission `provisioning:reload`. The admin API takes no token of a service account |

## What is sent

One request, over plain HTTP, to `<service>.<namespace>.svc` in the domain of the cluster, which the agent takes from the DNS settings that
Kubernetes gives a pod:

```
POST /api/services/homeassistant/reload_all HTTP/1.1
Host: home-assistant.home.svc:8123
Connection: close
Authorization: Bearer <the token>
Treebind-Commit: 5f44e1b7ce8b0c5a4b3d2e1f0a9b8c7d6e5f4a3b
Treebind-Name: home/home-assistant
User-Agent: treebind-agent
```

`Treebind-Commit` is the commit on the Git host that the files are of, and is left out when the agent does not know it. With
`payload: ChangedPaths` the body is a JSON object:

```json
{"treebind":"home/home-assistant","commit":"5f44e1b7ce8b0c5a4b3d2e1f0a9b8c7d6e5f4a3b","changedPaths":["automations.yaml","packages/lights.yaml"]}
```

The names are relative to the synced directory, and only those that `paths` matches are there. A file that was removed is one of them.
`changedPaths` is `null` when every file may have changed: after a call for an earlier commit that failed, when there are more than 1,000 names
or one that is not UTF-8, and when the agent cannot tell. An application that reads the list has to take `null` as "read everything".

## When it is sent

- **After a pull that changed a file on the volume,** and after the first checkout. A pull that brought a commit with the same files, such as
  the merge of the pull request that Treebind itself opened, makes no call. Neither does a commit of the application's own edits.
- **Between two pulls,** so no file changes while the application reads them, as long as it answers when it has read them.
- **Again until it goes well.** Any status from 200 to 299 is a success. After anything else the agent waits 10 seconds, then twice as long
  each time, up to 5 minutes. The next pull that changes a file makes the call at once.
- **Also after a restart.** What the application has not been told is kept on the volume, so the call is made when the sync pod comes back.
- **More than once for the same files,** now and then: when the agent is stopped just after the call. The reload has to be one that can
  be made twice.

## See whether it works

The condition `HookFailed` says how the last call went. It is there only for a Treebind that has the hook, and it changes neither `Synced` nor
`Ready`, because the files are on the volume all the same:

```sh
kubectl -n home get treebind home-assistant -o jsonpath='{.status.conditions[?(@.type=="HookFailed")]}'
```

A new Treebind makes its first call after the first checkout, so a Service or a Secret with a wrong name shows at once. When you add the hook to a
Treebind that has synced already, no call is made before a pull changes a file that `paths` matches, and until then the condition is `False`
with `HookSucceeded`, whatever the names are. Push such a change to try it.

[The status page](agent-status.md#hookfailed) lists the reasons and what to check for each. The condition never says what the application
answered, since everyone who can read the Treebind reads it. The log of the agent has the first 1 KiB of the answer:

```sh
kubectl -n home logs home-assistant-sync-0 | grep "a hook of the loop failed"
```

With the agent in the pods of the application it is `kubectl -n home logs <pod> -c treebind-agent`.

An answer that holds the credential, or eight characters in a row of it, is left out there too. The agent cannot recognise one that is
encoded, so do not let the application print its request headers in an error page.

In a namespace with a default-deny NetworkPolicy, let the sync pod reach the application: [the policy](network-policies.md#the-application-that-the-hook-calls).

## What it does not do

- **It does not stop the application from saving an old version.** The application may write a file between the pull and the reload, from
  what it read before. With `direction: bidirectional` that version is committed like any other edit, over the one from Git. With
  `direction: pull` it stays on the volume, and holds back the next update of that file ([pulling](pull.md)). The call makes that time short.
- **It reaches one pod.** A Service sends one request to one of its pods, so with several replicas the others keep the old files. Restart
  them, or use an application that tells its replicas itself.
- **It does not encrypt.** The request is plain HTTP inside the cluster, so whoever can read that traffic reads the credential. Where the
  application has a user or a token that can do little more than the reload, use that. Home Assistant and Grafana have none: theirs is an
  administrator's. A service mesh with mutual TLS encrypts the call.
- **It does not leave the namespace.** There is no field for a URL, because the agent would send a Secret of the namespace to it. Whoever may
  create Services can still point one elsewhere (`ExternalName`, or endpoints of its own), which is why that is a right of its own. The
  [threat model](threat-model.md#the-call-after-a-pull-1-3-and-5) has the rows.
- **It does not restart a pod or run a command.** The agent has no access to the Kubernetes API.
- **It says nothing to people.** For alerts, use [the metrics and events](metrics-and-events.md).

The reasons for all of this are in [ADR 0094](adr/0094-the-agent-calls-a-service-of-the-namespace-after-a-pull.md).
