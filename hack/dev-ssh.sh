#!/usr/bin/env bash
# Starts an ssh Git remote in the dev cluster and makes what a Treebind needs to reach it: a
# deploy key in a Secret, the host key of the remote in a ConfigMap, and a sample Treebind.
#
# Usage: hack/dev-ssh.sh [namespace]    (the namespace of the Treebind, "default" without one)
# KUBECTL names the kubectl to use, and CLAIM the claim the sample Treebind names. REMOTE_NAMESPACE is the namespace
# of the remote itself, treebind-dev when unset. A run that has to leave the remote of another run alone gives it a
# namespace of its own: the script makes a new key and restarts a remote that is running, which loses its repositories.
# REMOTE_HOST is the name that the host key goes in the known hosts under, and so the name that a Treebind has to reach the remote
# by. It is the name of the Service in its namespace with the domain of the cluster, cluster.local, when unset; a cluster that has
# another domain sets it, and the form that needs none is git-remote-ssh.<namespace>.svc.
set -euo pipefail

KUBECTL="${KUBECTL:-kubectl}"
NAMESPACE="${1:-default}"
CLAIM="${CLAIM:-dev-claim}"
REMOTE_NAMESPACE="${REMOTE_NAMESPACE:-treebind-dev}"
HOST="${REMOTE_HOST:-git-remote-ssh.$REMOTE_NAMESPACE.svc.cluster.local}"
# It goes into a sed expression and into names, so it has to be a DNS label.
[[ "$REMOTE_NAMESPACE" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "REMOTE_NAMESPACE is not a namespace name: $REMOTE_NAMESPACE" >&2; exit 1; }

dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT

ssh-keygen -q -t ed25519 -N "" -C treebind-dev -f "$dir/id_ed25519"

# The server reads the key it lets in when it starts, so the Secret comes first.
"$KUBECTL" get namespace "$REMOTE_NAMESPACE" >/dev/null 2>&1 || "$KUBECTL" create namespace "$REMOTE_NAMESPACE"
running="$("$KUBECTL" -n "$REMOTE_NAMESPACE" get deployment git-remote-ssh -o name 2>/dev/null || true)"
"$KUBECTL" -n "$REMOTE_NAMESPACE" create secret generic git-remote-ssh-authorized \
  --from-file=authorized_keys="$dir/id_ed25519.pub" --dry-run=client -o yaml | "$KUBECTL" apply -f -
# The objects name treebind-dev, and nothing else in them has that text.
"$KUBECTL" kustomize "$(dirname "$0")/../config/dev-ssh" | sed "s/treebind-dev/$REMOTE_NAMESPACE/g" | "$KUBECTL" apply -f -
# A new key means a new start of a server that is running, because the pod has copied the old one.
if [ -n "$running" ]; then
  "$KUBECTL" -n "$REMOTE_NAMESPACE" rollout restart deployment/git-remote-ssh
fi
"$KUBECTL" -n "$REMOTE_NAMESPACE" rollout status deployment/git-remote-ssh --timeout=240s

hostkey="$("$KUBECTL" -n "$REMOTE_NAMESPACE" exec deploy/git-remote-ssh -- cat /etc/ssh/ssh_host_ed25519_key.pub | cut -d' ' -f1,2)"
echo "$HOST $hostkey" >"$dir/known_hosts"

"$KUBECTL" -n "$NAMESPACE" create secret generic dev-deploy-key \
  --from-file=id_ed25519="$dir/id_ed25519" --dry-run=client -o yaml | "$KUBECTL" apply -f -
"$KUBECTL" -n "$NAMESPACE" create configmap dev-known-hosts \
  --from-file=known_hosts="$dir/known_hosts" --dry-run=client -o yaml | "$KUBECTL" apply -f -

cat <<TREEBIND
The ssh remote is ready. A Treebind that uses it, and a claim for it to sync:

---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: $CLAIM
  namespace: $NAMESPACE
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 100Mi
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: dev-ssh
  namespace: $NAMESPACE
spec:
  repository:
    url: ssh://git@$HOST/srv/sample.git
    branch: main
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: $CLAIM
    subPath: dashboards
  sync:
    direction: bidirectional
TREEBIND
