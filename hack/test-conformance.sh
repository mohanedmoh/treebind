#!/usr/bin/env bash
# Installs the Helm chart on a kind cluster, with the operator and the agent image built from the checkout by ko, and runs the storage
# conformance suite (make conformance, test/conformance) against a class of the cluster, standard when unset, which is the local-path
# of kind. It is the check that the suite runs on a cluster, and that Treebind passes it on that class: the report has to say that
# all checks passed and that the class is Supported, and the run has to leave nothing in the cluster. hack/test-conformance-nfs.sh
# runs it against NFS.
#
# Usage: hack/test-conformance.sh      (make test-conformance makes the cluster, runs this and deletes it)
#
# The cluster has to be fresh: no Treebind CRD and no namespace treebind-system, so that what the chart makes is all that there is.
# Environment:
#   KIND_CLUSTER   the kind cluster, treebind-test-e2e when unset
#   KIND, KO, KUBECTL  the programs, `kind`, bin/ko and `kubectl` when unset
#   HELM, HELM_DIR     as for hack/pinned-helm.sh
#   STORAGE_CLASS  the class to run the suite against, standard when unset
#   ACCESS_MODE    the access mode of the claim of the run, ReadWriteOnce when unset
#   REPORT_DIR     where the report goes, conformance-report/ of the checkout when unset
#   CONFORMANCE_MINUTES  how long the suite has before it is ended and says so, 12 when unset: on local-path it takes a few
#                  minutes, and the job that runs this has 30 minutes for the cluster, the images, the chart and the cleanup as well
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

CLUSTER="${KIND_CLUSTER:-treebind-test-e2e}"
KIND="${KIND:-kind}"
KO="${KO:-$root/bin/ko}"
KUBECTL="${KUBECTL:-kubectl}"
export KUBECTL
STORAGE_CLASS="${STORAGE_CLASS:-standard}"
ACCESS_MODE="${ACCESS_MODE:-ReadWriteOnce}"
REPORT_DIR="${REPORT_DIR:-$root/conformance-report}"
# shellcheck source=hack/pinned-helm.sh
source "$root/hack/pinned-helm.sh"
# shellcheck source=hack/kind-images.sh
source "$root/hack/kind-images.sh"

RELEASE=treebind
NAMESPACE=treebind-system
CRD=treebinds.treebind.example.org
# The label that every namespace of a run of the suite has (test/conformance/facts).
RUN_LABEL=treebind.example.org/conformance-run
# Which images the cluster has, and what the chart passes them as, is set by build_images.
OPERATOR_IMAGE=
AGENT_IMAGE=

started=$SECONDS
step() { printf '\n=== [%ss] %s\n' "$((SECONDS - started))" "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

# What the cluster says on a failure: the chart, the operator and its logs, what is left of the run, and the events.
diagnose() {
  echo
  echo "=== what the cluster says"
  "$HELM" status "$RELEASE" -n "$NAMESPACE" || true
  "$KUBECTL" -n "$NAMESPACE" get all,pdb -o wide || true
  "$KUBECTL" -n "$NAMESPACE" logs -l control-plane=controller-manager --prefix --tail=60 || true
  "$KUBECTL" get namespace -l "$RUN_LABEL" || true
  "$KUBECTL" get pv,storageclass || true
  "$KUBECTL" get events -A --sort-by=.lastTimestamp | tail -40 || true
}

# Takes away what a run leaves in the cluster, so that the script can run on the same cluster again. A cluster that the target
# made is deleted afterwards.
cleanup() {
  local status=$?
  set +e
  [ "$status" -eq 0 ] || diagnose
  "$HELM" uninstall "$RELEASE" -n "$NAMESPACE" --wait --timeout 120s >/dev/null 2>&1
  "$KUBECTL" delete namespace -l "$RUN_LABEL" --timeout=180s >/dev/null 2>&1
  "$KUBECTL" delete crd "$CRD" --ignore-not-found --timeout=120s >/dev/null 2>&1
  "$KUBECTL" delete namespace "$NAMESPACE" --ignore-not-found --timeout=180s >/dev/null 2>&1
  rm -rf "${scratch:-}"
  exit "$status"
}

install_helm

scratch="$(mktemp -d)"
export KUBECONFIG="$scratch/kubeconfig"
"$KIND" export kubeconfig --name "$CLUSTER" --kubeconfig "$KUBECONFIG"

step "checking that the cluster is fresh"
if "$KUBECTL" get crd "$CRD" >/dev/null 2>&1 || "$KUBECTL" get namespace "$NAMESPACE" >/dev/null 2>&1; then
  rm -rf "$scratch"
  fail "the CRD $CRD or the namespace $NAMESPACE is in the cluster already: run this on a fresh cluster"
fi
# From here on, what this makes is taken away again, and nothing else.
trap cleanup EXIT

step "building the operator and the agent image into the cluster"
build_images
values=(
  --set "manager.image.repository=${OPERATOR_IMAGE%:*}" --set "manager.image.tag=${OPERATOR_IMAGE##*:}"
  --set "agent.image.repository=${AGENT_IMAGE%:*}" --set "agent.image.tag=${AGENT_IMAGE##*:}"
)

step "installing the chart"
"$HELM" install "$RELEASE" charts/treebind --namespace "$NAMESPACE" --create-namespace "${values[@]}" --wait --timeout 180s
"$KUBECTL" wait --for=condition=Established "crd/$CRD" --timeout=60s
"$KUBECTL" -n "$NAMESPACE" rollout status deployment/treebind-controller-manager --timeout=120s

step "running the storage conformance suite against the class $STORAGE_CLASS, $ACCESS_MODE"
# The exit status of the suite is for the run and not for the class, so it is the report that says whether the class passed.
make conformance STORAGE_CLASS="$STORAGE_CLASS" ACCESS_MODE="$ACCESS_MODE" REPORT_DIR="$REPORT_DIR" \
  CONFORMANCE_MINUTES="${CONFORMANCE_MINUTES:-12}"

step "reading the report"
report="$REPORT_DIR/report.json"
[ -s "$report" ] || fail "the suite wrote no $report"
grep -q '"overall": "All checks passed"' "$report" || fail "the overall result of the report is not 'All checks passed': $(grep '"overall"' "$report")"
grep -q '"status": "Supported"' "$report" || fail "the status of the report is not 'Supported': $(grep -E '"(status|statusReason)"' "$report" | tr -d '\n')"
grep -q "\"storageClass\": \"$STORAGE_CLASS\"" "$report" || fail "the report is not of the class $STORAGE_CLASS"
grep -q "\"accessMode\": \"$ACCESS_MODE\"" "$report" || fail "the report is not of the access mode $ACCESS_MODE"

step "checking that the run left nothing behind"
left="$("$KUBECTL" get namespace -l "$RUN_LABEL" -o name)"
[ -z "$left" ] || fail "the run left the namespaces: $left"
volumes="$("$KUBECTL" get pv -o name)"
[ -z "$volumes" ] || fail "the run left the volumes: $volumes"

step "passed"
