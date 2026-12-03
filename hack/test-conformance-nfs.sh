#!/usr/bin/env bash
# Puts an NFS server and csi-driver-nfs on a kind cluster, which makes the ReadWriteMany class `nfs` (hack/nfs/nfs.yaml), and runs
# the storage conformance suite against it with hack/test-conformance.sh: it is the check that Treebind passes the suite on NFS, with
# its clients on two nodes.
#
# Usage: hack/test-conformance-nfs.sh      (make test-conformance-nfs makes the cluster, runs this and deletes it)
#
# It needs a Linux host, because the server is the one of the kernel of the machine. The kernel needs two modules, and a cluster of
# three nodes on one machine needs more inotify instances than many systems give:
#   sudo modprobe -a nfsd nfsv4
#   sudo sysctl -w fs.inotify.max_user_instances=512
# The cluster has to be fresh, as for hack/test-conformance.sh, and have the two workers of hack/nfs/kind.yaml.
# Environment: as for hack/test-conformance.sh. STORAGE_CLASS and ACCESS_MODE are set here, and CONFORMANCE_MINUTES is 20 when
# unset: the run takes about eight minutes on GitHub.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

CLUSTER="${KIND_CLUSTER:-treebind-test-e2e}"
KIND="${KIND:-kind}"
KUBECTL="${KUBECTL:-kubectl}"
# shellcheck source=hack/pinned-helm.sh
source "$root/hack/pinned-helm.sh"

# The chart of csi-driver-nfs, from the tag of its release, and what it has to hash to.
DRIVER_VERSION=4.13.6
DRIVER_SHA256=4b471fb134bfea4fcaa3dc3342a67acd646431b746c673c978327353db5d22da

step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

for module in nfsd nfsv4; do
  [ -d "/sys/module/$module" ] || fail "the kernel module $module is not loaded: sudo modprobe -a nfsd nfsv4"
done
instances="$(cat /proc/sys/fs/inotify/max_user_instances)"
[ "$instances" -ge 512 ] ||
  fail "fs.inotify.max_user_instances is $instances, and three nodes need 512: sudo sysctl -w fs.inotify.max_user_instances=512"

install_helm

scratch="$(mktemp -d)"
trap 'rm -rf "${scratch:-}"' EXIT
# A kubeconfig of its own, so that the server never goes to another cluster than the one of kind.
kubeconfig="$scratch/kubeconfig"
"$KIND" export kubeconfig --name "$CLUSTER" --kubeconfig "$kubeconfig"
kube() { "$KUBECTL" --kubeconfig "$kubeconfig" "$@"; }

workers="$(kube get nodes --selector '!node-role.kubernetes.io/control-plane' --output name | wc -l)"
[ "$workers" -ge 2 ] ||
  fail "the cluster $CLUSTER has $workers workers and not two: delete it (make cleanup-test-e2e) and run make test-conformance-nfs"

step "installing the NFS server"
kube apply -f hack/nfs/nfs.yaml
kube -n nfs rollout status deployment/nfs-server --timeout=180s

step "installing csi-driver-nfs $DRIVER_VERSION"
curl --retry 3 --retry-all-errors -fsSLo "$scratch/driver.tgz" \
  "https://raw.githubusercontent.com/kubernetes-csi/csi-driver-nfs/v$DRIVER_VERSION/charts/v$DRIVER_VERSION/csi-driver-nfs-$DRIVER_VERSION.tgz"
echo "$DRIVER_SHA256  $scratch/driver.tgz" | sha256sum -c -
"$HELM" upgrade --install csi-driver-nfs "$scratch/driver.tgz" --kubeconfig "$kubeconfig" --namespace kube-system --wait --timeout 300s

status=0
STORAGE_CLASS=nfs ACCESS_MODE=ReadWriteMany CONFORMANCE_MINUTES="${CONFORMANCE_MINUTES:-20}" hack/test-conformance.sh || status=$?
if [ "$status" -ne 0 ]; then
  echo
  echo "=== what the NFS server and the driver say"
  kube -n nfs logs deployment/nfs-server --tail=60 || true
  kube -n kube-system logs --selector app=csi-nfs-controller --all-containers --prefix --tail=40 || true
  kube -n kube-system logs --selector app=csi-nfs-node --container nfs --prefix --tail=40 || true
  exit "$status"
fi

# The server of the kernel has to be taken down by the programs that run it, while all of them run. A node that is removed with the
# server still in it kills them together, the kernel then waits for one that is gone, rpcbind, and the node may not stop, so that the
# cluster cannot be deleted. The run has left no volume, so nothing mounts the server any more.
step "stopping the NFS server"
kube -n nfs delete deployment nfs-server --cascade=foreground --timeout=120s
