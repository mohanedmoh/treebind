# Reaching a Git host

This page is for a Git host that the sync agent cannot reach, or does not trust, as it is: a certificate of your own
authority, a proxy that the cluster has to go through, and a host that is reached over port 443.

## A certificate of your own authority

Over `https://` the sync agent trusts the public certificate authorities of its image. A host whose certificate another
authority signed, such as your company's own, or a self-signed certificate, is refused: `Synced` is `False` with
`CertificateNotTrusted`, and nothing is sent to the host, no token either.

Put the certificate of the authority, in PEM form, in a ConfigMap in the namespace of the Treebind, and name it:

```shell
kubectl create configmap git-ca --namespace demo --from-file=ca.crt=company-root-ca.pem
```

```yaml
spec:
  agent:
    network:
      caBundleConfigMapRef: {name: git-ca, key: ca.crt}
```

- **The file takes the place of the public authorities** for this Treebind. A Treebind has one host, so put in it what
  signed the certificate of that host, or the self-signed certificate itself. One key can hold several certificates, one
  after the other. A host with a certificate of a public authority needs no field, and setting one for another authority
  makes it refused.
- **The certificate has to name the host** of `spec.repository.url`, and not be expired.
- **A file that holds no certificate in PEM form** (a DER file, a key, an empty file) gets the same reason, and the log of
  the sync pod says that the file holds no certificate that Git can read.
- **A change of the ConfigMap** is read at the next try, with no restart, once the kubelet has updated the file. A missing
  ConfigMap or key keeps the sync pod from starting, as for the known hosts.
- **Only for `https://`.** Over `ssh://` the agent checks the host key instead ([host keys](host-keys.md)), and the API
  server refuses the field. Verification cannot be turned off.
- **You trust the authority with the token.** Whoever holds a certificate of it for the name of your host can take the
  host's place. A proxy that inspects TLS is one: with its authority here, it reads the token and the files.

## A proxy to the Git host

A cluster whose pods may reach the proxy of the company and nothing else on the internet needs the proxy named:

```yaml
spec:
  agent:
    network:
      httpsProxy: http://proxy.corp.example:3128
```

Git asks the proxy to open a connection to the host, with `CONNECT host:port`, and TLS then runs from the agent to the Git
host through it. So the proxy sees the name of the host and how much is sent, and not the token, the path of the
repository or the files.

- **The address is `http://host:port`**, with a port, and nothing else: no user, no password, no path. The host is a name,
  an IPv4 address or an IPv6 address in brackets. The API server refuses any other form, and so does the agent.
- **Only for `https://`.** Over `ssh://` there is no proxy: use [port 443](#ssh-over-port-443), or an `https://` url with a
  token. The API server refuses the field with an `ssh://` url.
- **Only this proxy.** The agent ignores `HTTPS_PROXY` and the like in its environment. A proxy that the config of the
  repository names is never used either: the agent refuses a config with a setting that it did not write, before Git
  runs ([the threat model](threat-model.md)). There is no list of hosts that skip the proxy: a Treebind has one host.
- **The host is an IPv4 address of four plain numbers, a name or an IPv6 address in brackets.** A name ends in a part that
  begins with a letter. Other forms of numbers, such as `010.0.0.1` or `127.1`, are refused, because libcurl would read
  them as other addresses than the ones they look like.
- **A proxy that asks for a login is not supported.** Its `407` is `ProxyRefused` below. Nor is a proxy that is spoken to
  over TLS (`https://` as the proxy's address), nor SOCKS.
- **A proxy that looks into TLS** presents a certificate of its own authority for the Git host. Put that authority in
  `caBundleConfigMapRef`, and know that the proxy then reads the token and the files, as the section above says.
- **What the network has to allow** is the cluster's DNS and the proxy's port, from the sync pod to the proxy. No rule for
  the Git host's address is needed, because the pod connects to the proxy only ([network policies](network-policies.md)).

### What the conditions say

When a call to the host fails and Git does not say why, the agent probes. With a proxy it connects to the proxy, asks it
for the host with the same `CONNECT`, reads the first line of its answer, and sends nothing more. A probe that only
connected to the proxy would call the host reachable while the proxy answers `403` or `502`.

| `GitHostReachable` | What happened | What to check |
| :-- | :-- | :-- |
| `True`, `Reachable` | The proxy opened a connection to the host | `Synced` says whether the sync works |
| `False`, `ProxyRefused` | The proxy answered the request to open a connection with anything but success: `403` for a host or port that it does not allow, `407` for a login, `502` or `503` for a host that it does not reach, or a connection that it closed with no answer | The proxy's own log and rules. The log of the sync pod has the line that it answered |
| `False`, `ConnectionTimedOut` | The proxy did not answer in 5 seconds, to the connection or to the request | The network between the sync pod and the proxy, and a proxy that is slow to reach the host |
| `False`, `ConnectionRefused` | Nothing listens at the proxy's port | The port in `httpsProxy` |
| `False`, `HostNotResolved` | The name of the proxy did not resolve | The name in `httpsProxy`, and the DNS rule |
| `False`, `NetworkUnreachable` | The pod has no route to the proxy's address | The address of the proxy |

For a Treebind with a proxy, the message of each reason says "the proxy". `Synced` is `False` with `FetchFailed` for a
proxy that refuses, once the pulls have failed for four intervals, and the log of the sync pod has Git's words, such as
`CONNECT tunnel failed, response 403`.

## SSH over port 443

A network that lets only port 443 out can still reach GitHub and GitLab over ssh, because both answer ssh on port 443 at a
host of their own. The Treebind needs no field: the port is in the url, and the known hosts have the key under that name
and port.

| Host | `spec.repository.url` | Entry in the known hosts |
| :-- | :-- | :-- |
| GitHub | `ssh://git@ssh.github.com:443/<owner>/<repository>.git` | `[ssh.github.com]:443 ssh-ed25519 ...` |
| GitLab | `ssh://git@altssh.gitlab.com:443/<group>/<project>.git` | `[altssh.gitlab.com]:443 ssh-ed25519 ...` |

`ssh-keyscan -p 443 <host>` writes the entries in that form ([host keys](host-keys.md)). It believes whatever answers, so
compare what it printed with what the host's owner publishes before you trust it:

```shell
ssh-keyscan -p 443 ssh.github.com > known_hosts
ssh-keygen -lf known_hosts
```

On 2026-12-15 the keys that `ssh.github.com` and `altssh.gitlab.com` offered on port 443 were the ones that the same
owners publish for `github.com` and `gitlab.com` ([GitHub](https://api.github.com/meta),
[GitLab](https://docs.gitlab.com/user/gitlab_com/), which also names `altssh.gitlab.com` and port 443), with these fingerprints:

| Host | Key | SHA-256 fingerprint |
| :-- | :-- | :-- |
| `ssh.github.com` | ED25519 | `+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU` |
| `ssh.github.com` | ECDSA | `p2QAMXNIC1TJYWeIOttrVc98/R1BUFWu3/LiyKgUfQM` |
| `ssh.github.com` | RSA | `uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s` |
| `altssh.gitlab.com` | ED25519 | `eUXGGm1YGsMAS7vkcx6JOJdOGHPem5gQp4taiCfCLB8` |
| `altssh.gitlab.com` | ECDSA | `HbW3g8zUjNSksFbqTiUWPWg2Bq1x8xdGUrliXFzSnUw` |
| `altssh.gitlab.com` | RSA | `ROQFvPThGrW4RuWLoL9tq9I9zJ42fK4XywyRtbOz/EQ` |

The network has to allow port 443 to the host, and nothing else for the Git host ([network policies](network-policies.md#the-git-host)).
