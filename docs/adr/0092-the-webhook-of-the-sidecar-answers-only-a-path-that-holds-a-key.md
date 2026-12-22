# 0092. The webhook of the sidecar answers only a path that holds a key

- Status: accepted
- Date: 2026-12-22
- Issue: #452
- Extends: [0085](0085-the-operator-makes-the-certificate-of-its-webhook-in-memory-and-may-update-one-configuration.md), whose configuration keeps the key beside the
  authorities
- Extends: [0032](0032-the-operator-may-do-what-it-does-and-can-be-limited-to-namespaces.md), which this adds no new right to

## Context

The webhook of the sidecar (`/mutate-pods`) answers any pod that reaches its port, for any Treebind of any namespace, with the whole patch that
adds the agent (finding F-7, row W-6 of the threat model). A Kubernetes webhook is called by the API server, which authenticates to it only where
the cluster is told to, with `--admission-control-config-file` and a kubeconfig for the webhook. Amazon EKS and Azure AKS do not let an
administrator set that flag. [KEP-6060](https://www.kubernetes.dev/resources/keps/6060/) would let the API server present a token the webhook
can check on every cluster, but it is alpha in Kubernetes 1.37 and Treebind supports 1.35 to 1.37, so it answers nothing for years yet.

## Decision

**The path holds a key, and the operator keeps it.** `clientConfig.service.path` of the one webhook is `/mutate-pods/<64 lowercase hex
characters>`, 32 bytes of `crypto/rand`. The manifests stop setting `path` (as they already leave `caBundle` unset): a field that is not in the
manifest is left alone by `kubectl apply`, by Helm once nothing else declares it, and by server-side apply, which [a run on a kind cluster
confirmed](https://github.com/mohanedmoh/treebind/issues/452) for all three. The `Issuer` of ADR 0085 already reads and writes that one
configuration on a schedule; it now also reads the live path of each webhook, and where it is not `/mutate-pods/` followed by 64 lowercase hex
characters, writes a new key in the same update that trusts its authority. Every replica reads the same object, so they agree on one key without
talking to each other.

**The handler is registered at `/mutate-pods/{key}`**, Go's own wildcard route. A wrapper around the admission handler compares the key of the
request with the one the issuer currently holds, `subtle.ConstantTimeCompare`, and answers `404` for a key that is missing, wrong, or not known
yet, **before it reads the request**, and then reads no more of it than an admission review for a pod needs. The server's own metric labels a
webhook by the pattern it was registered with, `/mutate-pods/{key}`, not by the path of the request, so the key is not in a metric. A replica is
ready, by the same probe as ADR 0085, only once it holds a key.

**To rotate the key, remove the path.** The next round of the issuer sees no key and writes a new one. There is no other way to ask for a new one,
since nothing but the configuration tells a replica what the key is.

## Not taken

- **The API server authenticates to the webhook.** The general fix, and the only one with no cost to an upgrade, but a setting of the cluster
  that the chart cannot make and that two of the three clouds the project runs on do not let an administrator set. Documented as an opt-in for the
  clusters where it is possible, not built.
- **A `NetworkPolicy` with no key.** A cloud's control plane calls a webhook from addresses that differ between clusters and that change on an
  upgrade of the cluster, and traffic from a pod's own node is let through regardless of a `NetworkPolicy`. Narrows the hole; does not close it.
  Kept as the opt-in `webhook.allowFrom`, the shape `receiver.allowFrom` already has.
- **A Secret with the key.** The operator may never read a Secret (R-16), so nothing could check the key it would hold. The configuration the
  issuer already updates needs no new right.

## Consequences

- **An upgrade that brings this has a short window with no sidecar.** The release that ships it is the one upgrade where the manifest *stops*
  declaring `path`: whoever owns that field from the install that still set it (Helm, on a kind cluster) removes it then, and the replicas of the
  old release that are still running answer `404` to the new, keyed path until they roll. A pod made in that window gets no agent, and the
  Treebind says `PodsWithoutSidecar` until the next one. A release note says so.
- **A rollback does not heal itself.** The release before this one puts `path: /mutate-pods` back in the manifest, but has no issuer that
  manages it: a replica of *this* release, still running in the window the rollout keeps one Ready before replacing the next, can write a
  key back into that bare path before it is replaced. The old release never matches a keyed path, so the webhook then answers nothing
  until the path is set back by hand, or the operator is scaled to 0 before the rollback starts.
- **A GitOps tool that sets `path` itself** makes the operator write a new key at every sync that notices the change, which is a key that rotates
  constantly and a webhook that is as open as before this ADR. The chart's template is the one place `path` is set from now on, and it sets none.
- **An install with its own certificate** (`--webhook-cert-path`, which `cmd/operator/main.go` refuses together with the issuer's own
  certificate) has no issuer and so no loop to keep a key in, and the manifests set no path for it to find either: such an install has to
  set `path: /mutate-pods` on its own copy of the configuration. Before this ADR the shipped manifest did that for it; now it does not.
- **Anyone who can read the configuration, or an audit log at `Request` level or higher, reads the key.** By default that is `cluster-admin` and
  `system:kube-controller-manager` (W-3 already covers who can change the configuration). `failurePolicy: Ignore` means a `404` never reaches the
  log of whoever created the pod.
