#!/usr/bin/env bash
# Deletes the kind cluster of the soak test, the one that SOAK_CLUSTER names, without asking, and no other cluster. It takes no
# argument, and it refuses a SOAK_CLUSTER that is not the name of a soak cluster: treebind-soak, or treebind-soak- and more.
# Everything in the cluster goes with it, the claims and the logs of the pods included. What is in $SOAK_DIR stays: the record,
# the reports of the comparisons, the logs that hack/soak/logs.sh kept and the settings, except the kubeconfig of the cluster,
# which is of no use any more.
#
# Usage: hack/soak/down.sh
# Environment: SOAK_CLUSTER (treebind-soak), SOAK_DIR (./soak-data), KIND.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=hack/soak/lib.sh
source "$here/lib.sh"

[ "$#" -eq 0 ] || soak_fail "down.sh takes no argument: the cluster it deletes is the one that SOAK_CLUSTER names, $SOAK_CLUSTER"
[[ "$SOAK_CLUSTER" =~ ^treebind-soak(-[a-z0-9-]+)?$ ]] ||
  soak_fail "SOAK_CLUSTER is '$SOAK_CLUSTER', which is not the name of a soak cluster (treebind-soak, or treebind-soak-<something>): this script deletes no other cluster"
if "$KIND" get clusters 2>/dev/null | grep -qx "$SOAK_CLUSTER"; then
  if [ -z "$(find "$SOAK_DIR" -maxdepth 1 -type d -name 'pod-logs-*' -print -quit)" ]; then
    echo "The logs of the pods are deleted with the cluster, and $SOAK_DIR has none: hack/soak/logs.sh keeps them."
  fi
  "$KIND" delete cluster --name "$SOAK_CLUSTER"
else
  echo "The kind cluster $SOAK_CLUSTER does not exist: nothing to delete."
fi
rm -f "$SOAK_KUBECONFIG"
