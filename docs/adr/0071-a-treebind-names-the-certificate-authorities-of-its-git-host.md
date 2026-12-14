# 0071. A Treebind names the certificate authorities of its Git host

- Status: accepted
- Date: 2026-12-14
- Issue: #116

## Context

Over `https://` the agent trusts the certificate authorities of its image only (ADR 0013, ADR 0049), so it cannot sync
with a Git host whose certificate a company's own authority signed (FR-29).
[ADR 0069](0069-a-repository-is-never-reached-over-plain-http.md) sends such a host here rather than to plain `http://`.
The Runner of Git already takes a CA file, which it hands to Git as `GIT_SSL_CAINFO`, which beats a repository config.

## Decision

**`spec.agent.network.caBundleConfigMapRef` names a key of a ConfigMap in the Treebind's namespace, and its certificates
take the place of the system's authorities** for that Treebind. The operator mounts the key and does not read it. The API
server takes the field only with an `https://` url.

A certificate that Git refuses is the reason `CertificateNotTrusted` of the checkout, the pull and the push. It counts as
an answer of the host, as a refused host key does, so no probe follows. The reason is read from the words of Git, which
differ with the TLS library of libcurl, so `hack/check-agent-image.sh` checks it against the agent image.

Not chosen:

- **Adding to the system's authorities.** The agent would have to write a file that holds both. A Treebind has one host,
  and what it has to trust is what signed that host's certificate.
- **One setting of the chart for every Treebind.** A pod mounts ConfigMaps of its own namespace only, so the operator
  would have to copy the file into each.
- **A default of the chart that a Treebind overrides.** It can be added later without breaking the field.

## Consequences

- A changed ConfigMap is read at the next Git command after the kubelet has updated the file, with no restart.
- A missing ConfigMap or key keeps the sync pod from starting, as with `known_hosts`.
- Whoever writes the ConfigMap decides which server the agent trusts under the host's name, and so who can get the token.
  It is the trust that writing `known_hosts` already carries over `ssh://`.
- A new base image of the agent can change the words that Git says about a certificate. The check of the image fails then.
