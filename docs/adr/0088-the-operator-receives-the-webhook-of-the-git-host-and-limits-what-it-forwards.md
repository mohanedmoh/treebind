# 0088. The operator receives the webhook of the Git host and limits what it forwards

- Status: accepted
- Date: 2026-12-20
- Issue: #61
- Extends: [0087](0087-the-agent-checks-the-webhook-of-the-git-host-and-asks-its-own-loop-for-a-pull.md), whose endpoint on the agent the receiver calls
- Extends: [0011](0011-the-agent-status-endpoint.md), whose token and port the call uses, and which keeps the operator away from every Secret

## Context

ADR 0087 made the agent the one that checks a delivery, because only it has the secret. Something still has to take the delivery from the Git host and
bring it to the agent of the right Treebind: the agent has no address that the Git host can call, and the sync pod of a Treebind is not meant to be
reached from outside the cluster. That is the receiver. It stands where anyone on the network can reach it (R-41), so what it does before it knows that a
delivery is genuine has to cost little and has to be bounded, and it must not become a way to make the agents or the Git host do more work than the poll.

## Decision

**The receiver is a server in the operator process, off by default.** `--webhook-receiver-bind-address` (or `WEBHOOK_RECEIVER_BIND_ADDRESS`) names the
address it listens on; empty or `0` means that it is not started. The chart sets it with `receiver.enabled`, the component
`config/components/webhook-receiver` with the variable. It speaks plain HTTP: the TLS ends at the ingress or the gateway that the cluster has, and the
chart and the component make a ClusterIP Service for it (port 80 to the port `receiver` of the pods). The chart also makes, when `networkPolicy.enabled`
is set, a policy that opens that one port, to the peers of `receiver.allowFrom` or to every source; the policy of kustomize is a component of its own,
`config/components/webhook-receiver-network-policy`, because a policy that selects the pods of the operator makes them deny every ingress that no policy
allows (except the traffic of their own node), which would cut off the metrics of an overlay that has no other policy: it is for an overlay that has
`config/network-policy` or policies of its own. They make no Ingress or Gateway, since which one a cluster runs is not for the chart to choose. Every
replica serves the receiver, leader or not (it is not bound to leader election), because the Service reaches all of them and a delivery needs nothing that
only the leader has. The container port `receiver` is declared in every case, as the port `webhook` is, and nothing listens on it while the receiver is off.

**The server holds few connections.** At most 256 at once, the others wait in the queue of the listener; no keep-alive, so that a connection ends with
its answer, an idle one holds no place, and a proxy in front does not meet a connection that the receiver closed; headers of at most 16 KiB within 5
seconds, the request within 15, and the answer within 25 (the time to read, and the budget of the call to the agent). The operator has little memory
and the receiver is open to every pod that the policy lets in.

**One path for each Treebind: `POST /v1/webhooks/{namespace}/{name}`.** The Treebind is found from the path, so no payload is read to find out whom a
delivery is for. The Treebind is read from the cache of the manager, and it has to have `spec.repository.webhook` with a provider that is known. A path that
is not of this form, a Treebind that does not exist, one that has no webhook, and a namespace that the operator does not watch all get the same `404`, so
that a caller cannot tell these apart. A Treebind that takes a webhook can be told from them: it answers `401` to a request with no signature header and
`204` or the answer of the agent to one that has it, since the operator has no secret to check a signature with. That is the price of keeping the secret out of the
operator, and it tells a caller nothing but that a Treebind of that name takes a webhook; the same holds for the choice of the provider, whose headers a caller can try.
The question of ADR 0087 whether a caller that cannot sign learns which events are taken is answered the same way: a `204` for an event that the provider does not take
is given before the agent is asked.

**The checks run in an order that costs nothing before it costs something.**

1. the path, then the method (`405` with `Allow: POST`);
2. the Treebind and its webhook (`404`);
3. the signature header of the provider, exactly one and not empty (`401`, without being forwarded). It is not checked here, since the operator has no secret
   to check it with; it only keeps out the caller that did not even try to sign;
4. the event header of the provider (`X-GitHub-Event`, `X-Gitea-Event`, `X-Gitlab-Event`): an event that the agent would not take is answered `204` and
   is not forwarded. The list of events is the one of the agent (`webhook.Takes`), so the two cannot differ;
5. the length that the caller declares, at most 1 MiB (`413`);
6. the limits: a bucket for each Treebind, one delivery for each 10 seconds with a burst of 3, and one for all deliveries together, 10 for each second with a
   burst of 50 (`429` with `Retry-After`); and at most 32 deliveries in flight at once (`503` with `Retry-After: 1`). A delivery that is refused before this
   point costs no token, but one that has the headers of the provider costs one, whether its signature is right or not, because the operator cannot tell.
   A delivery that is turned away here (the receiver is full, or holds as many as it can at once) gives back what it took, so that a Treebind is not charged for
   what the others did. The buckets of Treebinds that have been quiet for a while are dropped;
7. the body is read (at most 1 MiB again, as the declared length can lie) and forwarded.

**Only what the agent needs is forwarded.** The call to the agent carries the body, the signature header and the event header of the provider, and nothing
else of what the caller sent: no other header, no cookie, and not the `Authorization` that a caller may have set, which the call replaces with the token of the
operator for the Treebind (audience `treebind.example.org/<namespace>/<name>`, as for the status). The operator never reads the secret of the webhook and
cannot tell a genuine delivery from a forged one; it relies on the answer of the agent.

**The answer of the agent is given back.** `202`, `200`, `204`, `401`, `413` and `503` (with its `Retry-After`) are the answers of the agent and
are relayed as they are, so that the delivery log of the Git host shows a real reason. A `401` of the agent has two meanings: a signature that is wrong (relayed
as `401`) and a token of the operator that it refused, which carries `WWW-Authenticate: Bearer` and is a failure of the operator and not of the caller: it is
answered `502`, and the cached token is dropped so that the next call asks for a new one. Every other answer, an error of the network or a timeout is `502`.
A Treebind with no running agent (its pod is not there or not ready) is `503` with `Retry-After: 30`, as the agent says for a pull loop that is not yet
running.

**A sidecar Treebind asks every running pod.** In the mode `sidecar` the agent runs in the pods of an application, and the operator cannot tell which of them
holds the writer lock. It asks the running pods of the Treebind, at most 16 at the same time, within the 5 seconds of the budget of a status call, and stops at
the first `202`. Of the answers it gives the best by the order `202`, `200`, `204`, `401`, `413`, `503`, and then a failure, so a standby pod that answers `503` does not
hide the pod that took the delivery. The pods are listed with the reader of the API that is not the cache, as for the status poll.

**What is counted.** `treebind_webhook_deliveries_total{result}` counts every request that the receiver answers, by `result`:
`accepted` (the agent took it: `202` or `200`), `ignored` (an event that is not a push: `204`), `refused` (a method, a missing signature, a body that cannot be read, a signature that
the agent refused, a body that is too large), `limited` (`429` and `503` from the receiver itself), `unknown` (`404`) and `failed` (everything else that the
agent or the operator could not do). All six series exist from the start with the value 0. No label names a Treebind or a namespace, since a caller could
make any number of them with the path, and none of the counts is of a delivery that is genuine until the agent says so.

**Nothing in the API or the status changes.** The receiver adds no condition and no event. A delivery that is lost or refused costs nothing but the wait for the next poll,
as in ADR 0087.

## Consequences

A cluster that does not turn the receiver on has no new listener, Service or policy, and the operator behaves as before; its Deployment declares one more container
port, which is why the pods of the operator are replaced by an upgrade of the chart, as any change of the template does. With it on, the operator listens on one
more port, and what a caller can reach there is bounded by the limits above and by the agent, which asks for a pull only for a signed push.

A caller that floods the path of one Treebind is held to one delivery in 10 seconds with a burst of 3 and cannot starve the other Treebinds. The cost of
keeping the secret away from the operator is that the limits cannot tell a genuine delivery from a forged one: a caller that knows the path of a Treebind and
sets the headers of its provider can use up the tokens of that Treebind, and the genuine deliveries of those seconds wait for the poll, which was the price of
the push before this. A flood that fills the global bucket does the same for all Treebinds. What the agent does with a delivery that passed is bounded as well: it checks a
signature, and only a signed push asks for a pull, which comes no more often than the floor of 10 seconds of ADR 0087. The limits are not settings. If a
cluster needs other numbers, it is a new decision. The limits are those of each replica of the operator, which count apart, and the Service sends a delivery to any
of them: with the two replicas of the default a caller can have up to twice the numbers above, which is still no more than a pull for each 10 seconds at the agent.

The `Service` is of type ClusterIP and reached through an ingress or a gateway of the cluster; the page of the guide that shows an example of each, and the
policy that limits the ingress to the namespace of the controller, are the next piece of #61, with the end-to-end test of a signed and a forged
delivery. A body of more than 1 MiB (a push of very many commits on some hosts) is refused with `413`, and the poll covers it.

Matching a delivery to a Treebind by the address of the repository, a status field that says when the last delivery came, and a limit that is set for each Treebind
are not done.
