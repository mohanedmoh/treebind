# 0094. The agent calls a Service of the namespace after a pull

- Status: accepted
- Date: 2026-12-22
- Issue: #479
- Extends: [0004](0004-treebind-status-conditions.md), with a condition for a Treebind that asks for the call
- Extends: [0086](0086-the-loop-of-the-agent-has-two-named-points-for-code-that-is-not-its-own.md) and
  [0093](0093-what-the-hooks-of-a-pull-are-owed-is-kept-and-is-tried-again-on-a-schedule-of-its-own.md), with the first hook of
  `AfterPull`
- Extends: [0011](0011-the-agent-status-endpoint.md), with a field of the report

## Context

Many applications read their files at their start and when they are asked to, and not when a file changes: Node-RED, Home Assistant,
Prometheus. A pull that changes their files does nothing for them until somebody restarts or reloads them.

ADR 0086 made the point in the loop where they can be told, and refused that a Treebind or the application names a command: the loop
runs in a container that holds the credential of the Git host. Nearly all of these applications have an HTTP call that makes them read their
files again.

## Decision

**A Treebind may name one HTTP request, which the agent makes after a pull that changed files.** It is still no code. The request is made as the
hook `postPull` of `AfterPull`, so all of ADR 0093 holds for it: it is made in the turn of the loop, never while a pull writes files, only by
the holder of the writer lock, again until it goes well, and also after a restart.

**It names a Service and a port, and no address.** The agent calls `http://<service>.<namespace>.svc:<port><path>`. It takes a name with no
dot, follows no redirect and uses no proxy. A Treebind can use the Secrets of its namespace, so an address of its choice would be a way to
send one of them out of the cluster. A Service can still lead elsewhere when whoever may create one makes it so (an `ExternalName`, or
endpoints of their own), which is a right of its own.

**The name is looked up in the domain of the cluster and nowhere else.** The resolver of a pod goes through the search domains of its node too, and a
domain there that has a wildcard answers for a Service that is not in the namespace, so a name that is misspelt would send the credential to
that host. The agent takes the domain of the cluster from `<namespace>.svc.<domain>`, the first search domain that the kubelet gives a pod, and asks for
`<service>.<namespace>.svc.<domain>.` with the dot that ends a full name. A pod without that search domain, as one with a `dnsConfig` in place of
the cluster's, makes no call, and the message says why.

**Any 2xx is success, and everything else is a failure,** with one of these reasons:

| Reason | When |
| :-- | :-- |
| `HookSucceeded` | The last call was answered with 2xx, or there was none to make |
| `HookUnreachable` | The name does not resolve or the DNS does not answer, nothing listens, or what came back is not HTTP |
| `HookTimedOut` | No answer within the timeout, 10 seconds unless the Treebind says otherwise and at most 50 |
| `HookUnauthorized` | The answer was 401 or 403, or the Secret is not there or cannot be used, and nothing was sent |
| `HookRefused` | Any other answer |
| `HookNotRun` | The agent could not come to the call, as when what is owed cannot be read or written, or the writer lock cannot be checked |

**The credential is read from its file at each call,** a bearer token or a user and a password, so a Secret that is changed is used without a
restart. A Secret that is not there fails the call and not the sync. A header of the Treebind's own cannot be `Authorization`, whose value belongs in
the Secret. Whether another header holds a credential, the agent cannot tell.

**The request says what it is about in headers**: `Treebind-Commit`, the commit on the Git host that the files are of, and `Treebind-Name`. It
has no body unless the Treebind asks for the names of the files that changed, because Home Assistant takes a body as arguments of the
call. The list is `null`, for every file, when the files are not known, are more than 1,000, or have a name that JSON cannot hold, and when
the application was called for a commit before this one and did not answer well.
With patterns, a change of other files is no call. They ignore case on a volume that does, as those of `spec.paths` do.

**How it went is a field of the report, `hook`, and not a check.** An operator of an earlier release makes `Synced` `False` from every check that
failed, and a sync that did its work is not to look broken because an application is restarting. The Pull check no longer says it.

**What the application answers is kept apart from the message.** It is text that somebody else wrote. At most 1 KiB of its printable characters
goes into the log and the field `answer` of the report, for a person who looks for the cause. Nothing is kept of an answer that went well, which is
not read at all. An answer that holds the credential of the call, as a page made for finding faults may, is left out, and so is one that
holds eight characters in a row of it: a page can cut it, or write it with the escapes of JSON, HTML or a URL. A shorter piece is kept, and so is
a credential that the page encodes, as base64 does. The operator does not put any of it into the status.

**The field is `spec.hooks.postPull`,** and the CRD refuses what the agent would refuse, so a setting that is wrong is said when it is applied and
not by a sync pod that does not start. The operator puts the settings into the environment of the agent and mounts the Secret without reading it
(NFR-21). A Treebind without the field keeps its pod template, so an upgrade replaces no sync pod for it.

**The operator says how it went in a condition of its own, `HookFailed`,** with the reasons of the table, `OtherReason` for one that it does not
know, an event and the metrics that every condition has. Only a Treebind with the field has it. It changes neither `Synced` nor `Ready`. Its message
is a fixed sentence for the reason and holds nothing that the agent wrote or the application answered.

## Consequences

- A call holds the loop for as long as its timeout. An application that is down costs that once every five minutes.
- The connection is closed when the status of a success has come. An application that ties its work to the connection, and answers before it is
  done, sees it close.
- The token goes over the network of the cluster in the clear, because the call is plain HTTP.
- One request reaches one pod of the Service.
- An application that saves its old version between the pull and the call puts it back, and the agent commits it like any edit. The call makes
  that time short and does not end it.

## Alternatives considered

- **A URL.** It would also reach an application outside the cluster, and any host with a Secret of the namespace.
- **A command in the container of the application.** It needs `pods/exec`, which lets whoever holds it do anything in that container, and
  the agent has no connection to the Kubernetes API (NFR-16).
- **HTTPS.** It needs a setting for the authority of a certificate that most of these applications do not have. It can come later as a
  field of its own.
- **Calling every pod of the Service.** The agent would have to resolve the addresses and keep what each was told. It can come later.
