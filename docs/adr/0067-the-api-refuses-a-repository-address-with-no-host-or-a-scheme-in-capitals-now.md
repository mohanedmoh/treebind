# 0067. The API refuses a repository address with no host or a scheme in capitals now

- Status: accepted
- Date: 2026-12-08
- Issue: #298
- Extends: [ADR 0041](0041-what-the-breaking-release-before-beta-changes-in-the-api.md), of whose changes the rule for a
  repository URL comes into the API before the breaking release

## Context

ADR 0041 puts a rule for `spec.repository.url` into the breaking release: the address needs a host, and its scheme in lower
case followed by `//`. It is there with every other rule that refuses what is accepted today, and the changes of that release
are not to come before the group changes, so that users are broken once and not twice.

Until then the API accepts such an address, and the Treebind ends as `FetchFailed`. One of them does harm as well. The rule
that refuses a user in an `https://` or `http://` address reads the scheme in lower case only, so
`HTTPS://<token>@host/repo.git` is admitted, and the token is stored in the object, which whoever may read a Treebind reads.

A new validation rule does not have to reach what is stored. The API server does not apply a rule to a value that an update
leaves as it was (CRD validation ratcheting, stable since Kubernetes 1.33), and the support window starts at 1.35
([Kubernetes support](../kubernetes-support.md)).

## Decision

**The CRD gets the rule now.** The address starts with `ssh://`, `https://` or `http://` in lower case and names a host:

```
!isURL(self) || (self.matches('^(ssh|https|http)://') && url(self).getHostname() != '')
```

A value that is no URL at all is refused by the rule that was there already. `http://` stays admitted, and the operator goes
on refusing it in `Ready` (#268 is not decided here).

**The agent and the operator do not change.** The agent gets its rule with the breaking release, as ADR 0041 says. An agent
that refused the address at start would turn the `FetchFailed` of a stored Treebind into a sync pod that exits for ever. Until
then the API is stricter than the agent about the form of the address, and a test holds that difference. At the move to the new
group every Treebind is created again, so none is stored with such an address after it.

## Consequences

- A new Treebind, or a new address of one, that breaks the rule is refused when it is written.
- **The upgrade changes nothing for a Treebind that is stored.** Its sync pod gets the same address, the operator writes its
  status, and its other fields can be changed while `url` stays as it is. This was tried in the test environment, on Kubernetes
  1.35.0 and 1.37.0, with the CRD from before upgraded to this one. For stored addresses in capitals, with no host and with no
  `//`, the status, `sync.interval`, `repository.branch`, labels, finalizers and a server-side apply with the same `url` were
  all accepted, and a change of `url` to another address that breaks the rule was refused. A test keeps the operator's write of
  the status, a change of other fields and that refusal.
- **What is left for a stored Treebind.** It stays as it was. A token in its address stays in the object until `url` is changed,
  so whoever has one revokes it and gives the new one through `auth.tokenSecretRef`. Nothing says at the upgrade that an object
  breaks the rule. The rule applies when the address is written again: when the object is deleted and applied again, restored
  from a backup or applied to another cluster, and when `url` was changed and is set back.
- **Not every address that is refused fails today.**
  - `https:///host/repo.git` has no host for the API server, and curl, with which Git talks https, reads it as
    `https://host/repo.git`. Git 2.56.1 of the agent image lists and clones it. It can only work with no token, because the
    agent finds no host to give a token to.
  - `ssh:path`, `ssh:/path`, `https:path` and `https:/path` are for Git the short form `host:path`, over ssh, with `ssh` or
    `https` as the name of the host. They work where a host of that name answers and the Treebind has the key and the known
    hosts for it.

  A stored one goes on syncing, since neither the agent nor the operator changed. A new one is refused, and the address to
  write is the one that names the host after `//`. [ADR 0068](0068-api-compatibility-is-promised-from-v1beta1-and-removal-takes-a-new-version.md)
  lets a rule become stricter within a version only for a value that could never have worked, which these are not.
  `v1alpha1` may still break ([API versioning](../api-versioning.md#stages)), and the release notes say what to write instead.
- The rule is about the scheme and the host. Other addresses that cannot work are still admitted, such as an `ssh://` address
  with no path.
