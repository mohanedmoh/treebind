# 0056. The agent says that ssh refused a host key, and whether the key changed or the host is unknown

- Status: accepted
- Date: 2026-11-30
- Issue: #80
- Extends: [0005](0005-ssh-repositories-require-known-hosts.md), [0004](0004-treebind-status-conditions.md),
  [0049](0049-the-agent-gives-an-https-token-through-a-credential-helper-and-reports-authentication-failed.md)

## Context

ADR 0005 has the agent check an ssh host strictly against the mounted known hosts, and stop with a clear error and a condition
when the host has no entry or the key does not match. The check was there, and the reason was not: a host that rotated its key
showed as `FetchFailed` or `PushFailed`, as a host that is down does, which keeps `Ready` `True` while no try can pass until a
person has changed the known hosts (R-38).

What OpenSSH 10.6p2, the ssh of the agent image, says with `StrictHostKeyChecking=yes` was taken from connections to a real
sshd:

| `known_hosts` | The verdict of ssh | Then |
| :-- | :-- | :-- |
| Keys for the host, none of them the one that was offered, also when they are all of other types | `Host key for <host> has changed and you have requested strict checking.`, after a warning that has the type and the SHA256 fingerprint of the offered key | `Host key verification failed.` |
| No key for the host | `No <type> host key is known for <host> and you have requested strict checking.`, with no fingerprint | the same |
| The offered key marked `@revoked` | `<type> host key for <host> was revoked and you have requested strict checking.` | the same |

`<host>` is the host of the address in lower case, and `[host]:port` for a port other than 22.

## Decision

### Two reasons

`HostKeyMismatch` is the first row and `HostKeyUnknown` the second, in the `Checkout`, `Pull` and `Push` checks and in
`Synced`. They are two causes (ADR 0004). The first says that
something changed at the other end, which can be a rotation and can be someone answering in the host's place, and what a person
does is verify a new key. The second says that the configuration never had a key for this host, as for a new Treebind with the
wrong ConfigMap, a changed `url` or a line without the port, and what a person does is correct the known hosts. An alert on a
changed key should not fire for a typing mistake. The line between them is ssh's: a file that lists only another key type for
the host is `HostKeyMismatch`, although the message of ssh for the second row names a type.

ssh's line does not always follow the cause. It says that it knows no key when the key changed in two cases: on a port
other than 22, where the known hosts list the host without the port, which ssh accepts only while the key matches; and
where the host is trusted through a `@cert-authority` line and its certificate is of another authority. Both are
`HostKeyUnknown`. Telling them apart would take reading the known hosts file, hashed names among it, and a second opinion
beside ssh's. The message of `HostKeyUnknown` and the runbook say instead that a changed key can read this way, and tell
the reader to verify every key before adding it. An alert for someone answering in the host's place has to include
`HostKeyUnknown` in those two setups.

Both wait for a person, so `Ready` is `False` with `NotSynced`, as for `AuthenticationFailed`: no later try passes unless the
known hosts change or the host goes back to a key that they have. The agent still asks again with the wait that grows to ten
minutes, and in the checkout step, at the start of the sync pod, at least every minute. ssh reads the file at every connection and the ConfigMap is
mounted as a directory, so the first try after the kubelet has updated it clears the reason, with no restart.

### Where the details go

The message of the condition is fixed (ADR 0037) and says to compare the fingerprint that the log has with what the host
publishes. The check, which the agent logs, ends with the host of the address, the type of the offered key and, for a changed
key, its fingerprint as ssh prints it. They are public. The type and the fingerprint are taken only when they have the shape of
one, and the host is compared with the one of the address, so that nothing else of what the connection said gets into the
sentence. What Git and ssh wrote stays in the check as for every failure.

### Reading the words of ssh

A remote writes part of the standard error that the words are in. They are read only:

- for a command whose address is `ssh://`;
- when the verdict is a whole line that names the host of that address, and the two lines after it are
  `Host key verification failed.` and Git's `fatal: Could not read from remote repository.`;
- when no line starts with `remote:` or `fatal: remote error:`, which the repository sends and only after ssh let it speak;
- when no line says that a login was refused, which also comes after the key was accepted.

So a hook of the repository, and a host that relays what its own ssh said to a backend, do not turn another failure into
these. A host whose key ssh accepted can still write exactly these lines to its error stream, which ssh passes on unmarked.
It gains little: the reason asks a person to verify the host's key against what the host publishes, it changes nothing that
the known hosts hold, and that host already decides what the repository holds. Someone on the network who is not accepted
can cause a real mismatch by offering another key, so there is nothing to forge there.

An ssh that words a verdict differently gives `FetchFailed` or `PushFailed` as before, and the connection is refused all the
same. The ssh command of the Runner is unchanged: strict checking, one known hosts file, no trust on first use.

### Not taken

- **One reason for both**, for what the two paragraphs above say.
- **A reason for a revoked key.** It needs a user who marks keys `@revoked`, and it stays `FetchFailed` or `PushFailed`, with
  ssh's warning in the log. It can get a reason of its own later without changing these two.
- **Telling ssh's own words from the host's** with a log file of ssh's (`-E`) or with `LogLevel=VERBOSE`, whose line on a
  successful login would mark what comes after it. Either changes every connection, for a forger who gains the little above.
- **The fingerprint of an unknown host**, which ssh only says in its debug output.
- **The fingerprint in the condition**, which ADR 0037 rules out.

## Consequences

- `HostKeyMismatch` and `HostKeyUnknown` are new reasons of the API. A tool that matched `FetchFailed` or `PushFailed` for a
  host key no longer sees them for it, and `Ready` turns `False` where it stayed `True`.
- An operator of the release before writes `SyncFailed` for them.
- A rotation is put right within the kubelet's delay and up to ten minutes. [Host keys](../host-keys.md) is the runbook.
- The words are those of OpenSSH. The tests hold what ssh 10.6p2 wrote as text, and run a real sshd with the ssh of the
  machine that tests. `hack/check-agent-image.sh`, which CI runs, starts the agent image against a throwaway sshd with a
  changed and with an unknown host key and expects the two reasons, so that an update of the base image that changed the
  words fails there.
