# shellcheck shell=bash
# Sourced by the scripts that run the commands of pages of docs/ on a kind cluster as a reader does (hack/test-quickstart.sh and
# hack/test-recipes.sh): how a page is read, how a block is run and held to what the page shows, and the fresh cluster with the
# chart and the images that the blocks are run on. hack/test-quickstart.sh says how the pages are written.
#
# Before it is sourced, root is the checkout, and the script is in it. Environment, for both:
#   KIND_CLUSTER  the kind cluster, treebind-test-e2e when unset
#   KIND, KO, KUBECTL  the programs, `kind`, bin/ko and `kubectl` when unset
#   HELM, HELM_DIR     as for hack/pinned-helm.sh
#   RELEASED      1 to run the pages against the published release and not the checkout

CLUSTER="${KIND_CLUSTER:-treebind-test-e2e}"
KIND="${KIND:-kind}"
KO="${KO:-$root/bin/ko}"
KUBECTL="${KUBECTL:-kubectl}"
RELEASED="${RELEASED:-}"
case "$RELEASED" in
  "" | 0 | 1) ;;
  *) echo "FAIL: RELEASED is '$RELEASED': set it to 1 to run the pages against the published release, or leave it unset" >&2; exit 1 ;;
esac
# shellcheck source=hack/pinned-helm.sh
source "$root/hack/pinned-helm.sh"

QUICKSTART=docs/quickstart.md

PUBLISHED_CHART=oci://ghcr.io/treebind/charts/treebind
NAMESPACE=treebind-system
CRD=treebinds.treebind.example.org
# The namespaces that the pages make.
PAGE_NAMESPACES=(demo git-server)

# How long a reader waits, at most, for a change that they run a command again for: the settle time, a scan or an interval,
# and what a cluster that is not quick adds.
CHANGE_BOUND=90

started=$SECONDS
step() { printf '\n=== [%ss] %s\n' "$((SECONDS - started))" "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

# block PAGE NAME prints the sh block of the page that follows the line <!-- tested: NAME -->, and nothing when there is
# none or it is not closed.
block() {
  awk -v marker="<!-- tested: $2 -->" '
    state == 2 && /^```/ { closed = 1; exit }
    state == 2 { text = text $0 "\n"; next }
    state == 1 { if ($0 == "```sh") { state = 2; next } exit }
    $0 == marker { state = 1 }
    END { if (closed) printf "%s", text }
  ' "$1"
}

# output PAGE NAME prints the block of the page that follows the line <!-- output: NAME -->.
output() {
  awk -v marker="<!-- output: $2 -->" '
    state == 2 && /^```/ { closed = 1; exit }
    state == 2 { text = text $0 "\n"; next }
    state == 1 { if ($0 == "```") { state = 2; next } exit }
    $0 == marker { state = 1 }
    END { if (closed) printf "%s", text }
  ' "$1"
}

# normalize leaves out of a text what differs from one run to the next: commit ids (seven to forty hexadecimal digits,
# also when all of them are letters, as in the short id dcbdcff), times and ages become placeholders, a run of spaces
# becomes one space, and a line has none at its ends.
normalize() {
  perl -pe '
    s/\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z/<time>/g;
    s/\b[0-9a-f]{7,40}\b/<commit>/g;
    s/\b(?:\d+[smhd])+\b/<age>/g;
    s/[ \t]+/ /g; s/^ //; s/ $//;
  '
}

# holds PAGE NAME FILE checks that what a command printed, in FILE, is what the output NAME of the page shows: the lines
# between two lines "..." of the output have to be lines of FILE one after the other, and in the order of the output.
holds() {
  local shown
  shown="$(output "$1" "$2")"
  [ -n "$shown" ] || fail "$1 has no output marked $2"
  printf '%s\n' "$shown" | grep -qvxF '...' || fail "the output $2 of $1 shows no line, so nothing would be compared"
  printf '%s\n' "$1:$2" >>"$scratch/held"
  printf '%s' "$shown" | normalize >"$scratch/shown"
  normalize <"$3" >"$scratch/printed"
  awk '
    function place(   i, j, same) {
      for (i = next_line; i + size - 1 <= count; i++) {
        same = 1
        for (j = 1; j <= size; j++) if (printed[i + j - 1] != run[j]) { same = 0; break }
        if (same) { next_line = i + size; size = 0; return }
      }
      print "these lines of the page are not in what the command printed, one after the other and in this order:" > "/dev/stderr"
      for (j = 1; j <= size; j++) print "  " run[j] > "/dev/stderr"
      failed = 1; size = 0
    }
    BEGIN { next_line = 1 }
    FILENAME == ARGV[1] { printed[++count] = $0; next }
    $0 == "..." { if (size) place(); next }
    { run[++size] = $0 }
    END { if (size) place(); exit failed }
  ' "$scratch/printed" "$scratch/shown" || fail "what the block printed is not what the output $2 of $1 shows"
}

# run PAGE NAME [OUTPUT] runs the block in a bash of its own, in the working directory of the blocks, with the helm of this
# script first on its PATH, and fails when it fails. What it printed is kept in $scratch/last, and held to the output of
# the page called OUTPUT when one is given.
run() {
  local page="$1" name="$2" text
  text="$(block "$page" "$name")"
  [ -n "$text" ] || fail "$page has no sh block marked tested: $name, or it is not closed"
  printf '%s\n' "$page:$name" >>"$scratch/ran"
  step "$page: $name"
  printf '%s\n' "$text" | sed 's/^/    /'
  if ! (cd "$work" && PATH="$shim:$PATH" bash -euo pipefail -c "$text") >"$scratch/last" 2>"$scratch/last.err"; then
    cat "$scratch/last" "$scratch/last.err"
    fail "the block $name of $page failed"
  fi
  cat "$scratch/last" "$scratch/last.err"
  if [ -n "${3:-}" ]; then
    holds "$page" "$3" "$scratch/last"
  fi
}

# run_until SECONDS PAGE NAME OUTPUT runs the block until it passes and prints what the output of the page shows, as a
# reader runs it again until the change is there, for up to SECONDS.
run_until() {
  local limit="$1" page="$2" name="$3" shown="$4" deadline text
  deadline=$((SECONDS + limit))
  text="$(block "$page" "$name")"
  [ -n "$text" ] || fail "$page has no sh block marked tested: $name, or it is not closed"
  printf '%s\n' "$page:$name" >>"$scratch/ran"
  step "$page: $name (until it shows $shown)"
  printf '%s\n' "$text" | sed 's/^/    /'
  while true; do
    if (cd "$work" && PATH="$shim:$PATH" bash -euo pipefail -c "$text") >"$scratch/last" 2>"$scratch/last.err"; then
      (holds "$page" "$shown" "$scratch/last") 2>/dev/null && break
      if [ "$SECONDS" -ge "$deadline" ]; then
        cat "$scratch/last" "$scratch/last.err"
        holds "$page" "$shown" "$scratch/last"
      fi
    elif [ "$SECONDS" -ge "$deadline" ]; then
      cat "$scratch/last" "$scratch/last.err"
      fail "the block $name of $page still failed after ${limit}s"
    fi
    sleep 2
  done
  cat "$scratch/last" "$scratch/last.err"
  printf '%s\n' "$page:$shown" >>"$scratch/held"
}

# The images that the operator runs and that it gives the sync pods.
check_images() {
  local operator agent
  operator="$("$KUBECTL" -n "$NAMESPACE" get deployment treebind-controller-manager -o jsonpath='{.spec.template.spec.containers[0].image}')"
  agent="$("$KUBECTL" -n "$NAMESPACE" get deployment treebind-controller-manager -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="AGENT_IMAGE")].value}')"
  [ "$operator" = "$OPERATOR_IMAGE" ] || fail "the operator runs the image '$operator', want '$OPERATOR_IMAGE'"
  [ "$agent" = "$AGENT_IMAGE" ] || fail "the operator has the agent image '$agent', want '$AGENT_IMAGE'"
  echo "operator image: $operator"
  echo "agent image:    $agent"
}

# check_coverage PAGE... checks that every sh block of the pages is marked, that every block and output that is marked was run and
# held, and that no name is used twice in a page.
check_coverage() {
  local page name kind
  for page in "$@"; do
    awk -v page="$page" '
      /^```sh$/ && previous !~ /^<!-- (tested|not tested): .+ -->$/ { printf "%s:%d: an sh block that is not marked\n", page, FNR; bad = 1 }
      { previous = $0 }
      END { exit bad }
    ' "$page" || fail "$page has an sh block that is marked neither tested nor not tested"
    for kind in tested output; do
      name="$(sed -n "s/^<!-- $kind: \(.*\) -->$/\1/p" "$page" | sort | uniq -d)"
      [ -z "$name" ] || fail "$page marks more than one block $kind: $name"
    done
    while read -r name; do
      grep -qxF "$page:$name" "$scratch/ran" || fail "$page has the block $name, which this script does not run"
    done < <(sed -n 's/^<!-- tested: \(.*\) -->$/\1/p' "$page")
    while read -r name; do
      grep -qxF "$page:$name" "$scratch/held" || fail "$page has the output $name, which this script does not hold"
    done < <(sed -n 's/^<!-- output: \(.*\) -->$/\1/p' "$page")
  done
}

# What the cluster says on a failure: the operator, every Treebind and its sync pod, the applications of the pages, which have the
# label app, and the Git server.
diagnose() {
  echo
  echo "=== what the cluster says"
  "$HELM" status treebind -n "$NAMESPACE" || true
  "$KUBECTL" get pods -A -o wide || true
  "$KUBECTL" -n "$NAMESPACE" logs -l control-plane=controller-manager --prefix --tail=40 || true
  "$KUBECTL" -n demo describe treebind || true
  for pod in $("$KUBECTL" -n demo get pods -o name 2>/dev/null | grep -- '-sync-0$'); do
    "$KUBECTL" -n demo logs "$pod" --tail=60 || true
  done
  "$KUBECTL" -n demo logs -l app --prefix --tail=40 || true
  "$KUBECTL" -n git-server logs deploy/git-server --tail=20 || true
  "$KUBECTL" get events -A --sort-by=.lastTimestamp | tail -40 || true
}

# Takes away what a run leaves in the cluster, so that the script can run on the same cluster again. A run that passed has
# done it with the last block of the quickstart, and this finds nothing.
cleanup() {
  local status=$?
  set +e
  [ "$status" -eq 0 ] || diagnose
  "$KUBECTL" delete namespace "${PAGE_NAMESPACES[@]}" --ignore-not-found --timeout=180s >/dev/null 2>&1
  "$HELM" uninstall treebind -n "$NAMESPACE" --wait --timeout 120s >/dev/null 2>&1
  "$KUBECTL" delete crd "$CRD" --ignore-not-found --timeout=120s >/dev/null 2>&1
  "$KUBECTL" delete namespace "$NAMESPACE" --ignore-not-found --timeout=180s >/dev/null 2>&1
  rm -rf "${scratch:-}"
  exit "$status"
}

# load_images CLUSTER builds the operator and the agent image of the checkout into a kind cluster, and does nothing when the pages are
# run against the release.
load_images() {
  local platform
  [ "$RELEASED" != 1 ] || return 0
  step "building the operator and the agent image into the cluster $1"
  platform="linux/$(go env GOARCH)"
  OPERATOR_IMAGE="$(KO_DOCKER_REPO=kind.local KIND_CLUSTER_NAME="$1" "$KO" build --base-import-paths --platform="$platform" ./cmd/operator | tail -n 1)"
  AGENT_IMAGE="$(KO_DOCKER_REPO=kind.local KIND_CLUSTER_NAME="$1" "$KO" build --base-import-paths --platform="$platform" ./cmd/agent | tail -n 1)"
  [[ "$OPERATOR_IMAGE" == kind.local/* && "$AGENT_IMAGE" == kind.local/* ]] ||
    fail "ko did not print the references of the images: '$OPERATOR_IMAGE' '$AGENT_IMAGE'"
}

# bridge_of_the_checkout PAGE has the blocks of the page use the bridge of the checkout: its image is loaded into the cluster under the name that the
# page gives it. That names the version of the quickstart, or the next one for as long as the page and the guide say that the bridge is not in a
# release yet.
bridge_of_the_checkout() {
  local page="$1" about versions version image built container="${KIND_EXPERIMENTAL_PROVIDER:-docker}" note='^> \*\*Not in a release yet\.\*\*'
  versions="$({ grep -oE 'treebind-bridge:v[0-9][^ ]*' "$page" || true; } | sed 's/.*:v/v/' | sort -u)"
  [ "$(printf '%s\n' "$versions" | grep -c .)" = 1 ] || fail "$page has to name one version of the image of the bridge, and names: $versions"
  version="${versions#v}"
  for about in "$page" docs/bridge.md; do
    if [ "$version" = "$VERSION" ]; then
      ! grep -q "$note" "$about" || fail "$about says that the bridge is not in a release yet, and the quickstart installs v$version"
    else
      grep -q "$note.* the release after \`v$VERSION\`" "$about" || fail "$about does not say that the bridge of v$version comes with the release after v$VERSION"
    fi
  done
  if [ "$RELEASED" = 1 ]; then
    [ "$version" = "$VERSION" ] || fail "$page needs v$version, which is not a release yet: leave the page out"
    return 0
  fi

  step "building the image of the bridge into the cluster $CLUSTER"
  image="ghcr.io/treebind/treebind-bridge:v$version"
  built="$(KO_DOCKER_REPO=ko.local "$KO" build --base-import-paths --platform="linux/$(go env GOARCH)" ./cmd/bridge | tail -n 1)"
  "$container" tag "$built" "$image"
  "$KIND" load docker-image "$image" --name "$CLUSTER"
  "$container" rmi "$image" "$built" "${built%:*}:latest" >/dev/null
}

# fresh_cluster checks that the cluster has nothing of Treebind, puts the images of the checkout into it, unless the pages are run
# against the release, and makes the programs that the blocks find first on their PATH. What the pages make is taken away when the
# script ends.
fresh_cluster() {
  local namespace
  install_helm
  VERSION="$(hack/quickstart-version.sh)"

  scratch="$(mktemp -d)"
  work="$scratch/work"
  shim="$scratch/bin"
  mkdir -p "$work" "$shim"
  : >"$scratch/ran"
  : >"$scratch/held"
  export KUBECONFIG="$scratch/kubeconfig"
  "$KIND" export kubeconfig --name "$CLUSTER" --kubeconfig "$KUBECONFIG"

  step "checking that the cluster is fresh"
  for namespace in "$NAMESPACE" "${PAGE_NAMESPACES[@]}"; do
    if "$KUBECTL" get namespace "$namespace" >/dev/null 2>&1; then
      rm -rf "$scratch"
      fail "the namespace $namespace is in the cluster already: run this on a fresh cluster"
    fi
  done
  if "$KUBECTL" get crd "$CRD" >/dev/null 2>&1; then
    rm -rf "$scratch"
    fail "the CRD $CRD is in the cluster already: run this on a fresh cluster"
  fi
  # From here on, what this makes is taken away again, and nothing else.
  trap cleanup EXIT

  # The kubectl of the blocks is the one of this script.
  ln -s "$(command -v "$KUBECTL")" "$shim/kubectl"
  if [ "$RELEASED" = 1 ]; then
    step "running the pages against the published release $VERSION"
    OPERATOR_IMAGE="ghcr.io/treebind/treebind-operator:v$VERSION"
    AGENT_IMAGE="ghcr.io/treebind/treebind-agent:v$VERSION"
    ln -s "$HELM" "$shim/helm"
  else
    load_images "$CLUSTER"
    # The helm of the blocks. It is written here, and reads what it replaces from the environment.
    export REAL_HELM="$HELM" PUBLISHED_CHART VERSION CHECKOUT_CHART="$root/charts/treebind" OPERATOR_IMAGE AGENT_IMAGE
    cat >"$shim/helm" <<'HELM'
#!/usr/bin/env bash
# Runs Helm as the block asks, except that the published chart of `helm install` and `helm upgrade` is the chart of the
# checkout, with the images that hack/pages.sh built.
set -euo pipefail
case "${1:-}" in
  install | upgrade) ;;
  *) exec "$REAL_HELM" "$@" ;;
esac
asked="$*"
args=()
chart=
version=
while [ $# -gt 0 ]; do
  case "$1" in
    "$PUBLISHED_CHART") chart=1; args+=("$CHECKOUT_CHART") ;;
    --version) version="${2:-}"; shift ;;
    *) args+=("$1") ;;
  esac
  shift
done
if [ -z "$chart" ] || [ "$version" != "$VERSION" ]; then
  echo "helm (hack/pages.sh): the page has to install $PUBLISHED_CHART --version $VERSION, and runs helm $asked" >&2
  exit 1
fi
exec "$REAL_HELM" "${args[@]}" \
  --set "manager.image.repository=${OPERATOR_IMAGE%:*}" --set "manager.image.tag=${OPERATOR_IMAGE##*:}" \
  --set "agent.image.repository=${AGENT_IMAGE%:*}" --set "agent.image.tag=${AGENT_IMAGE##*:}"
HELM
    chmod +x "$shim/helm"
  fi
}

# clean_cluster checks that the clean-up of the quickstart took away everything that the pages made.
clean_cluster() {
  local namespace
  for namespace in "$NAMESPACE" "${PAGE_NAMESPACES[@]}"; do
    ! "$KUBECTL" get namespace "$namespace" >/dev/null 2>&1 || fail "the namespace $namespace is still there after the clean-up"
  done
  ! "$KUBECTL" get crd "$CRD" >/dev/null 2>&1 || fail "the CRD is still there after the clean-up"
}
