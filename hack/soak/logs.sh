#!/usr/bin/env bash
# Keeps the logs of the pods of the soak cluster, which the cluster does not keep. The kubelet rotates the log of a container when
# it is 10 MiB and `kubectl logs` shows the newest file only, so after days it shows hours. The log of a pod is deleted with the
# pod, as the remote writer's is when compare.sh scales it to 0, and all of them are deleted with the cluster by down.sh. The
# files in /var/log/pods of the node have the rotated ones too, so this copies that directory out of every node.
#
# Usage: hack/soak/logs.sh
# It copies /var/log/pods of each node of the kind cluster SOAK_CLUSTER with docker cp, into
#   $SOAK_DIR/pod-logs-<time>/<node>/
# where <time> is UTC, as 20261220T150405Z, and writes beside them what kubectl says of the cluster, which is small:
#   treebind.yaml   the Treebind objects of every namespace
#   pods.json       the pods of every namespace
#   events.txt      the events of every namespace, as kubectl get events -A -o wide prints them
# No Secret is read: the deploy key is in one, and this directory is copied and handed on. The address of the repository is in the
# directory, though: treebind.yaml, pods.json (the environment of the remote writer's pod) and the logs of the agent and of the
# remote writer name it, so read them before they are handed on.
# It prints, for each node and each file, its path and its size, and one line for all of it. A node that cannot be copied is reported
# and the others are still copied. It exits 0 only when everything was kept, and 1, with the line that says why, when docker, kind
# or the node is not there, or when something was not kept. A run keeps the logs as they are at that time: run it again for later
# ones. hack/soak/compare.sh runs it before it stops the writers.
#
# Environment: those of lib.sh (SOAK_CLUSTER, SOAK_DIR, KIND, KUBECTL). It needs Docker, as kind does: with another runtime for
# kind, copy /var/log/pods of the node by hand.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=hack/soak/lib.sh
source "$here/lib.sh"

[ "$#" -eq 0 ] || soak_fail "logs.sh takes no argument: the cluster is the one that SOAK_CLUSTER names, $SOAK_CLUSTER"
command -v docker >/dev/null 2>&1 ||
  soak_fail "docker is not installed or not on the PATH: this copies /var/log/pods out of the kind node with docker cp. With another runtime, copy that directory of the node by hand"
command -v "$KIND" >/dev/null 2>&1 || soak_fail "$KIND is not installed or not on the PATH"
nodes_text="$("$KIND" get nodes --name "$SOAK_CLUSTER" 2>/dev/null)" || nodes_text=""
[ -n "$nodes_text" ] || soak_fail "the kind cluster $SOAK_CLUSTER has no nodes: it is not there, or it is not a kind cluster of this Docker"
nodes=()
while IFS= read -r node; do
  [ -z "$node" ] || nodes+=("$node")
done <<<"$nodes_text"

dir="$SOAK_DIR/pod-logs-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir "$dir" 2>/dev/null || soak_fail "could not make $dir: it is there already, or $SOAK_DIR cannot be written"
failed=()

# size PATH prints the size of a file or of a directory, as du -h says it.
size() { du -sh "$1" | cut -f1; }

# keep FILE KUBECTL-ARGUMENT... writes what kubectl prints to a file of the directory, or notes why it could not.
keep() {
  local file="$1" err
  shift
  if err="$(k --request-timeout=30s "$@" 2>&1 >"$dir/$file")"; then
    echo "  $dir/$file  $(size "$dir/$file")"
  else
    err="${err//$'\n'/ }"
    echo "WARNING: could not write $file: ${err:0:300}" >&2
    rm -f "$dir/$file"
    failed+=("$file")
  fi
}

echo "Keeping the logs of the pods of the cluster $SOAK_CLUSTER, from ${#nodes[@]} node(s), in $dir"
for node in "${nodes[@]}"; do
  mkdir "$dir/$node"
  if err="$(docker cp "$node:/var/log/pods/." "$dir/$node" 2>&1)"; then
    echo "  $dir/$node  $(size "$dir/$node")"
  else
    err="${err//$'\n'/ }"
    echo "WARNING: could not copy /var/log/pods of the node $node, so what is in $dir/$node may be partial: ${err:0:300}" >&2
    failed+=("the node $node")
  fi
done

if soak_connect; then
  keep treebind.yaml get treebind -A -o yaml
  keep pods.json get pods -A -o json
  keep events.txt get events -A -o wide
else
  echo "WARNING: could not get the kubeconfig of the cluster $SOAK_CLUSTER from kind, so what kubectl says of it is not kept" >&2
  failed+=(treebind.yaml pods.json events.txt)
fi

if [ "${#failed[@]}" -gt 0 ]; then
  printf -v list '%s, ' "${failed[@]}"
  soak_fail "the logs are in $dir, but not all of them: ${list%, } not kept"
fi
echo "Kept the logs of ${#nodes[@]} node(s) and what kubectl says of the cluster in $dir, $(size "$dir") in all."
