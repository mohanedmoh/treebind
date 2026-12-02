# Sourced by the scripts that install the chart on a kind cluster with the images of the checkout (hack/test-chart.sh,
# hack/test-upgrade.sh, hack/test-conformance.sh), so that they build them the same way.
#
# build_images builds the operator and the agent image from the checkout by ko as the release builds them, into the nodes of the
# cluster, which needs no registry, and sets OPERATOR_IMAGE and AGENT_IMAGE to what ko printed: kind.local/<name>:<tag>, which the
# chart takes apart into the repository and the tag. A node that has an image with a tag other than latest never pulls it. The
# script that sources it sets CLUSTER, the kind cluster, and KO, the ko to use, and defines fail, which it calls when ko did not
# print the references.
build_images() {
  local platform
  platform="linux/$(go env GOARCH)"
  OPERATOR_IMAGE="$(KO_DOCKER_REPO=kind.local KIND_CLUSTER_NAME="$CLUSTER" "$KO" build --base-import-paths --platform="$platform" ./cmd/operator | tail -n 1)"
  AGENT_IMAGE="$(KO_DOCKER_REPO=kind.local KIND_CLUSTER_NAME="$CLUSTER" "$KO" build --base-import-paths --platform="$platform" ./cmd/agent | tail -n 1)"
  [[ "$OPERATOR_IMAGE" == kind.local/* && "$AGENT_IMAGE" == kind.local/* ]] ||
    fail "ko did not print the references of the images: '$OPERATOR_IMAGE' '$AGENT_IMAGE'"
  echo "operator image: $OPERATOR_IMAGE"
  echo "agent image:    $AGENT_IMAGE"
}
