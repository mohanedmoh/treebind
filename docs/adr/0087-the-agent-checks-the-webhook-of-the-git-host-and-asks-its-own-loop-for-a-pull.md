# 0087. The agent checks the webhook of the Git host and asks its own loop for a pull

- Status: accepted
- Date: 2026-12-20
- Issue: #61
- Extends: [0011](0011-the-agent-status-endpoint.md), whose port and whose service-account token the delivery uses
- Extends: [0020](0020-the-agent-pulls-by-fast-forward-and-never-writes-over-a-local-edit.md), whose pull is the one that a delivery brings forward

## Context

The agent polls its repository at `spec.sync.interval`, so a push is seen at the next poll. FR-11 asks that the Git host can say that something changed and
that the agent pulls then, with the poll kept as the fallback. R-41 is the other side: whoever can reach the place that takes deliveries can forge one or
flood it.

An HMAC cannot be checked without the secret, and the operator never reads a Secret (R-16, NFR-21, ADR 0011). So the operator cannot be the one that
verifies a delivery. The agent can: it has its credentials mounted already, and the operator already calls it on its status port with a token that names the
Treebind.

## Decision

**The agent verifies, and the operator only receives and forwards.** A delivery goes from the Git host to the operator, which limits it and passes it to
the agent of the Treebind on `POST /v1/webhook` of the status port, with the same service-account token as for the status. The agent checks the token first
(ADR 0011), then the signature, and only then looks at the event. The receiver of the operator and its limits are the next piece of the work of #61 and
have their own part of the guide; what this record fixes of it is the shape of the call and the questions that were decided with the owner: the receiver is
in the operator process and is off by default; one path for each Treebind, `/v1/webhooks/{namespace}/{name}`, so that no payload is read to find which
Treebind a delivery is for; and TLS ends at the ingress or the gateway of the cluster, so that the receiver speaks plain HTTP on a ClusterIP Service and
the chart makes no Ingress.

**A webhook is `spec.repository.webhook`, with a `provider` and a `secretRef`.** The provider is named, `GitHub`, `GitLab` or `Gitea`, because a host that
runs on its own name cannot be told from the address of the repository. `secretRef` is a key of a Secret in the namespace of the Treebind, as the other
credentials are. The operator mounts the Secret in the pod of the agent as a directory, without a `subPath`, so that the kubelet updates the file when the
Secret changes, and gives the agent the path and the provider in `TREEBIND_WEBHOOK_PROVIDER` and `TREEBIND_WEBHOOK_SECRET_FILE`. Both are set or neither
is, and the path is absolute. The same function builds this for the pod of a StatefulSet and for the sidecar of an application (ADR 0084). The volume is
optional in both: of the Secrets of the agent this is the only one that it can sync without, and a Secret that is mistyped, or is made after the Treebind,
must not keep the pod from starting and the polls from running, which a delivery that is lost does not cost either. The operator cannot see that the Secret
is missing, since it never reads one, so the agent answers `500` to a delivery that it cannot check and says why in its log, and the kubelet fills the file
when the Secret appears. The agent reads the file at each delivery, so a secret that is changed is used at once, and a line break at the end of the value
(any run of carriage returns and newlines) is not part of the secret.

**What each provider sends, and what the agent checks.**

| Provider | Signature | Event |
|---|---|---|
| GitHub | `X-Hub-Signature-256: sha256=<hex>`, the HMAC-SHA256 of the raw body | `X-GitHub-Event`: `push`, and `ping` |
| Gitea | `X-Gitea-Signature: <hex>`, the HMAC-SHA256 of the raw body | `X-Gitea-Event`: `push` |
| GitLab | `X-Gitlab-Token`, the secret as it is | `X-Gitlab-Event`: `Push Hook` |

The HMAC is compared with `hmac.Equal`, and the GitLab token in constant time on the digests of the two values. A header that is missing or repeated, a
signature that is not hex, and a secret that is empty are refusals. The signature comes before the event, so a caller that cannot sign learns nothing of
which events are taken. A signed event that is not a push (a tag push of GitLab, an issue, a release) is not an error and asks for nothing: it is answered
`204`. A `ping` of GitHub, the delivery that the host sends when the webhook is made, is answered `200` and asks for nothing. GitLab sends its token in the
clear and not as a signature, which is why the guide says that TLS is required for it. The test vector of the GitHub documentation (secret `It's a Secret
to Everybody`, body `Hello, World!`) is in the tests.

**A delivery says that something changed, and nothing of it is applied.** The body is read only to check the signature: no branch, commit or path in it is
looked at, so a delivery cannot carry a change, and a replay of a signed body is one more request for a pull, which costs one `ls-remote`. There is no
replay window to keep. The body is at most 1 MiB (`413`), which is read into memory before it is checked, after the token of the operator is. A push of
very many commits can be larger, and its delivery is refused: the poll covers it, and the delivery log of the Git host shows `413`. The agent does not give
the token of the operator to the function that checks the delivery.

**The agent answers with the code that says what happened.** `202` for a push that asked for a pull, `200` for a ping, `204` for an event that is not
taken, `401` for a signature that is wrong, `404` where the agent has no webhook, `405` for a method that is not `POST`, `413` for a body that is too
large, and `503` with `Retry-After` for a push that comes while the agent has no pull loop (it waits for the lock, or has not yet made its first checkout). `500` says that the
secret could not be read, with the reason in the log and not in the answer. The operator gives the answer back, so that the delivery log of the Git host
shows a real reason.

**A nudge is a pull that comes early, and no more.** The pull loop takes a channel that holds at most one nudge, so that deliveries that come together are
one. The pull that follows is the same pull, with its check of the remote, the writer lock, and the backoff after failures (ADR 0024). Two things keep a
nudge from being a way to hit the Git host harder than the poll would. A nudge does not skip the wait that a failing host has earned: it is ignored while
the last pull failed, and the backoff stands (R-19). And a nudge never brings a pull closer than `NudgeFloor` to the end of the last pull of the loop, 10
seconds by default: a nudge that comes earlier makes the pull come at the floor. The loop has made no pull before its first, so a delivery that comes
before it brings the first pull at once, which is the pull that the push is owed; the poll is not held to the floor, and an interval shorter than it is the
user's to choose. The poll goes on at its interval as it was, whatever comes, so a delivery that is lost costs
nothing but the wait. A loop with no nudge channel is the loop as it was.

**No status or condition changes.** `Synced` keeps saying what the pulls say. The agent logs one line for each push that asked for a pull.

## Consequences

A Treebind that sets no `webhook` is as it was: no volume, no environment, and a status port that answers `404` on the new path. A Git host reaches the
agent only through the operator, so no pod of the application and no address of the cluster can send a delivery that the agent takes without the token of
the operator and the secret of the Git host.

The secret of the webhook is mounted in the container of the agent, which holds the credential of the Git host already, and not in the containers of the
application, as a sidecar's volume is mounted only there. It is one more Secret in the namespace of the Treebind, and what can read it is what can read
the other credentials of the Treebind.

Matching by the address of the repository (one webhook of an organisation for several Treebinds), filtering by branch or by path, Bitbucket and Azure
DevOps, and a field in the status that says when the last delivery came are not done. The first needs a payload to be read before it is verified, which the
design avoids on purpose.

Until the global cap on the calls to one Git host exists (#249), the floor of 10 seconds is what limits the nudges of the agents of one host.
