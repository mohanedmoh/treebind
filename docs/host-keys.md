# Host keys of an ssh repository

The sync agent checks the key of an `ssh://` Git host against the known hosts in the ConfigMap that
`spec.repository.auth.knownHostsConfigMapRef` names, and against nothing else. The check is strict: no key is trusted on
first use, no other known hosts file is read, and no setting turns the check off
([ADR 0005](adr/0005-ssh-repositories-require-known-hosts.md)). A host that changes its key stops the sync until you put
the new key in the ConfigMap. This page says how to do that safely. The [threat model](threat-model.md#the-network-and-the-git-host-5)
lists the tests that hold the check.

## What the status says

| Reason of `Synced` `False` | What ssh found | What to do |
| :-- | :-- | :-- |
| `HostKeyMismatch` | `known_hosts` has keys for the host, and the key that the host offered is none of them: the host changed its key, or something else answers in its place | [Rotate the host key](#rotate-a-host-key), after you have verified the new one |
| `HostKeyUnknown` | `known_hosts` has no key at all for the host, under [the name that ssh looks up](#the-name-in-known_hosts): a new Treebind with the wrong ConfigMap or key, or a changed `spec.repository.url`. It can also be a [key that changed](#the-name-in-known_hosts) | [Verify the keys of the host](#rotate-a-host-key) and add them |

`Ready` is `False` with `NotSynced` for both. ssh ends the connection before it logs in, so the host gets no signature of
your deploy key, and nothing is fetched or pushed. The reason can come from the `Checkout`, `Pull` or `Push` check, and the
agent asks again by itself. A `bidirectional` Treebind whose sync pod keeps running goes on committing, and pushes the
commits once the host is accepted. A sync pod that starts meanwhile asks the host before anything else, so it commits
nothing until then; the files stay on the volume.

A key that `known_hosts` marks `@revoked` is not one of these two: it is `FetchFailed`, or `PushFailed` for a push, and the
log has ssh's warning `REVOKED HOST KEY DETECTED`. Find out why the host still offers it before you change anything.

## See what the host offered

The message of the condition is fixed. The log of the sync pod names the host, the type of the key and, for a changed key,
its SHA256 fingerprint as ssh prints it:

```sh
kubectl -n <namespace> logs <name>-sync-0 | grep 'reason=HostKey'
```

The line holds what Git and ssh wrote, and ends with a summary such as this one:

```text
the host key of git.example.com is not accepted: the host offered a key of type ED25519 with the fingerprint SHA256:...,
which is none of the keys that known_hosts lists for it.
```

ssh does not say the fingerprint of a host that it has no key for (`HostKeyUnknown`). It also names an `Offending` line of
`known_hosts`, which is not always the one that is out of date: [replace every line of the host](#rotate-a-host-key).

## Rotate a host key

**1. Find what the host publishes.** Get the fingerprints from a source that is not the connection that failed. GitHub,
GitLab and Bitbucket publish theirs in their documentation, and announce a change. For a server of your own, read them on
the server, over a channel that you already trust:

```sh
for key in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$key"; done
```

**2. See the keys that the host offers now.** Leave `-p` out for port 22:

```sh
ssh-keyscan -p <port> <host> > known_hosts.new
ssh-keygen -lf known_hosts.new
```

`ssh-keyscan` asks over the network and believes whatever answers, so its output proves nothing by itself.

**3. Compare.** Every fingerprint that `ssh-keygen -lf known_hosts.new` prints has to be one that the host publishes, and so
has the one in the log of the sync pod. If one is not, or if no change was announced and you cannot explain it, **stop and
change nothing**: something else may be answering for the host, and the Treebind is right to refuse it.

**4. Put the new keys in the ConfigMap**, in place of every line that the host had. Keep the lines of other hosts. Use the
name of the ConfigMap and of its key as `knownHostsConfigMapRef` has them, here `git-known-hosts` and `known_hosts`:

```sh
kubectl -n <namespace> get configmap git-known-hosts -o jsonpath='{.data.known_hosts}' > known_hosts
ssh-keygen -R <host> -f known_hosts          # '[<host>]:<port>' for a port other than 22
echo >> known_hosts                          # or a value without a last newline takes the first new key into its last line
cat known_hosts.new >> known_hosts
kubectl -n <namespace> create configmap git-known-hosts --from-file=known_hosts=known_hosts \
  --dry-run=client -o yaml | kubectl apply -f -
```

If the ConfigMap holds other keys than this one, edit it with `kubectl edit` instead. Every Treebind that names the
ConfigMap gets the change.

**5. Wait**, or restart the sync pod ([below](#how-long-it-takes)).

**6. Check** that `Synced` is `True` again:

```sh
kubectl -n <namespace> get treebind <name> -o jsonpath='{.status.conditions[?(@.type=="Synced")].reason}{"\n"}'
```

## How long it takes

Nothing has to be restarted. The ConfigMap is mounted as a directory, without a `subPath`, so the kubelet updates the file
in the running pod, and ssh reads that file at every connection. Two waits add up:

- **The kubelet**, by its sync period and how long it caches the ConfigMap: usually a minute or two with its defaults, and
  five minutes cover them ([Kubernetes
  documentation](https://kubernetes.io/docs/concepts/configuration/configmap/#mounted-configmaps-are-updated-automatically)).
- **The next try of the agent.** A pull or a push that failed waits longer each time, up to ten minutes; with a
  `sync.interval` of more than ten minutes it waits the interval, give or take a fifth. A sync pod that is still starting,
  in the `Checkout` check, tries again at least every minute.

The operator then reads the report within about 30 seconds. To skip both waits, delete the sync pod. The new pod mounts the
ConfigMap as it is now, and asks the host within one `sync.interval`:

```sh
kubectl -n <namespace> delete pod <name>-sync-0
```

## Avoid the failure

**Add the new key before the host switches.** When a change is announced with the new key, add its line beside the old one:
ssh accepts either. Remove the old line once the host has switched. This is the one way to have no interruption when the
host replaces the key that ssh uses.

**Pin every key type that the host publishes.** `ssh-keyscan <host>`, without `-t`, returns them all; verify each. ssh and
the host agree on one type before ssh sees a key: the first in ssh's order of preference, ED25519 first, among the types that
`known_hosts` lists and the host has. So with every type listed:

| The host | The sync |
| :-- | :-- |
| Changes or drops a key of a type that ssh does not pick, such as its RSA key while it has an ED25519 one | Goes on |
| Drops the type that ssh picks | Goes on, with another type that is listed |
| Replaces the key of the type that ssh picks with a new one | Stops with `HostKeyMismatch`: ssh does not go on to another type |

With one type listed, any change or removal of that key stops the sync.

## The name in known_hosts

ssh looks a host up by the name in `spec.repository.url`:

| `url` | The line starts with |
| :-- | :-- |
| `ssh://git@git.example.com/acme/dashboards.git`, or with `:22` | `git.example.com` (not `[git.example.com]:22`, which ssh does not match) |
| `ssh://git@git.example.com:2222/acme/dashboards.git` | `[git.example.com]:2222` |

A name and an IP address are different hosts: the line has to name what the `url` names. `ssh-keyscan` writes the right form
for the host and port that you give it.

**A changed key can read as `HostKeyUnknown`.** Check every key before you add it, whatever the reason says:

- On a port other than 22, ssh also accepts a line with the host alone while the key matches. Once the key changes it does
  not say that it changed: it says that it knows no key for `[host]:port`. `ssh-keygen -R '[<host>]:<port>'` leaves the line
  without the port, so remove it too, with `ssh-keygen -R <host>`.
- A host that you trust through a `@cert-authority` line reads the same way when its certificate is of another authority.
