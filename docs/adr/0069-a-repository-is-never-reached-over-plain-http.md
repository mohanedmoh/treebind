# 0069. A repository is never reached over plain http

- Status: accepted
- Date: 2026-12-08
- Issue: #268
- Decides: the question that [ADR 0041](0041-what-the-breaking-release-before-beta-changes-in-the-api.md) left open under
  "Plain `http://`"
- Supersedes: the part of [ADR 0018](0018-the-operator-tells-the-agent-which-repository-to-sync-with.md) in which the CRD
  admits `http://` and the agent is stricter than it

## Context

The agent runs Git with only `ssh` and `https` allowed (NFR-15, ADR 0013), and refuses an `http://` address at start. The
CRD admits one, and the operator makes no sync pod for it and says so in `Ready` with `UnsupportedRepositoryScheme`
(ADR 0039). So an `http://` Treebind has never synced.

Teams that run a Git server inside their own network sometimes reach it over plain http (#268). The options were to keep
refusing it, to allow it with an opt-in, or to allow it by default.

## Decision

**Plain `http://` is never allowed**, with no opt-in. Git over plain http sends the files, and a token when there is one,
in the clear, and whoever is on the network path can change what is written to the volume. A server inside the network is
reached over `ssh://`, or over `https://` with a certificate of its own CA when #116 lets the agent trust one.

**The API refuses it now**, with a rule of its own on `spec.repository.url`:

```
!isURL(self) || url(self).getScheme() != 'http'
```

Its message says why and what to use instead. The other two rules on the form of the address no longer name `http://` in
their messages. Their expressions still let it through, so that an `http://` address gets the one message that says why it is
refused, and a test environment can serve the CRD from before by leaving out this one rule.

This is the one case in which a rule may become stricter within a version
([ADR 0068](0068-api-compatibility-is-promised-from-v1beta1-and-removal-takes-a-new-version.md)): it refuses only a value that
could never sync. It does not wait for the breaking release.

**The agent and the operator do not change.** The agent goes on refusing the address at start. The operator goes on making
no sync pod for a Treebind that was stored with one, which the API server keeps as it is while `url` stays the same (CRD
validation ratcheting, as in [ADR 0067](0067-the-api-refuses-a-repository-address-with-no-host-or-a-scheme-in-capitals-now.md)).

## Consequences

- A Treebind with an `http://` address is refused when it is written, with a message that says to use `ssh://` or `https://`,
  where until now it was accepted and then stayed not `Ready`.
- A Treebind that is stored with one keeps it, gets no sync pod, and `Ready` says `UnsupportedRepositoryScheme`, as before.
  Its other fields can still be changed. A test environment that serves the CRD from before this rule holds that.
- The API and the agent now agree on every address that the API takes, and a test holds that for a list of addresses that
  covers the rules of both.
- An opt-in can still be added later as a new optional field, which is a compatible change, if a case comes up that `ssh://`
  and `https://` cannot serve.
