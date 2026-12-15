# Reaching a Git host

This page is for a Git host that the sync agent cannot reach, or does not trust, as it is.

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
