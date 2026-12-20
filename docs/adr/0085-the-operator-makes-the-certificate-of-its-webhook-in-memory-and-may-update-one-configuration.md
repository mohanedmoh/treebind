# 0085. The operator makes the certificate of its webhook in memory, and may update one configuration

- Status: accepted
- Date: 2026-12-20
- Issue: #63
- Extends: [0084](0084-the-agent-runs-in-the-pods-of-an-application-that-asks-for-it-with-a-label.md), whose webhook it serves
- Extends: [0032](0032-the-operator-may-do-what-it-does-and-can-be-limited-to-namespaces.md), whose list of what the operator may do it adds one right to

## Context

The API server calls a webhook over TLS and has to trust its certificate, which the `caBundle` of the `MutatingWebhookConfiguration` says. Someone
has to make the certificate and put its authority there, and the operator may never read a Secret (R-16), so no role names one, and the
certificate cannot be kept in one. Every replica of the operator has to serve the webhook, since a pod is made whichever replica holds the lease
([ADR 0014](0014-operator-replicas-and-their-placement.md)). An application must never wait for a webhook that is down (R-45).

## Decision

**Each replica makes its own certificate authority and serving certificate, in memory, and keeps nothing.** An authority of P-256 and a
certificate for the names of the Service, valid for two days, with an hour of margin backwards for the clocks of the nodes. The key of the
authority is not kept once the certificate is signed. The replica serves with it through the certificate that the TLS server asks for at each
handshake, and makes a new pair at half of its life, one day. No cert-manager and no new dependency. The replicas share nothing: no Secret, no
ConfigMap, no lease.

**The caBundle holds the authorities of all replicas.** Each replica reads the one configuration, adds its authority to the `caBundle` of every
webhook in it, and writes it back with the resource version it read, again after a conflict. It writes the configuration as an unstructured object,
so that a field that this release does not know survives. It puts the authority of a new certificate there first, and serves the certificate after
5 seconds, so that the API servers have seen it. It adds its authority again every 30 seconds, in case something put the field back, takes out the
authorities that have expired, and keeps at most 32 of them, dropping the oldest. It takes its own out of nothing at shutdown: a replica that
withdrew its authority while a call to it was on the way would fail that call.

**A replica is ready once it serves a certificate that the API server trusts.** That is after its authority has been in the configuration for the 5 seconds
above, and until the certificate has expired, which it does not reach, since a new one is made at half of its life. The probe of readiness says
so, so that a rollout waits for a replica that the API server would not trust yet. The issuer starts after the caches have synced, so the webhook does not
answer before the Treebinds can be read.

**The operator may get and update that one configuration, by its name, and nothing else of its kind.** A ClusterRole and its binding, with
`resourceNames` of the one configuration of the manifests, `get` and `update`, no `list`, `watch`, `create`, `delete` or `patch`. A configuration has no
namespace, so the right is cluster-wide whatever `rbac.namespaced` says. It is part of the optional webhook: the chart's `webhook.enabled` and the
kustomize component `sidecar-webhook` add it, and without them the operator has no right to a configuration and serves no webhook.
The right of ADR 0032, that no role of the operator reaches a Secret, holds: `TestNoRoleOfTheOperatorReachesSecrets` reads the new role too.

## Not taken

- **A Secret that holds one certificate for all replicas**, with one replica making it, as the approach of #114 first said. It needs the right
  to write a Secret, and the right to read it, which R-16 refuses. Nothing stored is also nothing to leak, to rotate by hand, or to lose.
- **cert-manager.** A dependency that not every cluster has, and one more thing that has to be running before an application can start.
- **One authority for all replicas, kept in the configuration itself.** The key would have to be kept somewhere.

## Consequences

- **The update right is more than the `caBundle`.** A role cannot allow the change of one field, so whoever holds the token of the operator can
  point that one configuration at a server of their choice, for any kind of object and any namespace, and so reach every Secret that is written
  afterwards and change what is created. This is an indirect way to Secrets that no role names, and it is why the webhook is off by default and the
  page says so ([RBAC](../rbac.md#the-webhook-of-the-sidecar-optional), the threat model row W-3). A ValidatingAdmissionPolicy that let the operator
  change nothing but the `caBundle` would close it; it is not made, and has to be tried on each supported version first.
- **A tool that keeps the cluster equal to a repository sees the `caBundle` as a difference**, and has to ignore `/webhooks/*/clientConfig/caBundle`. A replacement that
  empties it is put back within 30 seconds, and pods made in that time get no agent and the Treebind says so.
- **The bundle grows with the replicas that came and went**, by one authority each day of a replica's life, up to 32, and loses the expired ones. A replica that restarts
  adds its new authority and leaves the old one until it expires.
- **A replica is ready a few seconds later than it would be without the webhook**, 5 of them held back on purpose, and a rollout takes that much longer.
