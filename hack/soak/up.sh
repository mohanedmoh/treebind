#!/usr/bin/env bash
# Makes the whole setup of the soak test on a kind cluster, and says how to look at it. The soak runs one bidirectional
# Treebind for two weeks, with an application that writes to the synced directory all the time and a remote writer that commits
# to the repository every few minutes (docs/soak-test.md). This script makes the cluster, installs the operator, installs
# metrics-server for the measurements, makes the Git remote and what the Treebind needs to reach it, starts the remote writer,
# applies the Treebind, and starts the application once the Treebind is synced for the first time.
#
# Usage: hack/soak/up.sh      then:  nohup hack/soak/sample.sh >/dev/null 2>&1 &
# It refuses to start when the cluster exists: hack/soak/down.sh deletes it.
#
# The operator (SOAK_MODE):
#   dev      the default: the operator and the agent image are built from the checkout with ko into the nodes of the cluster, as
#            `make dev` does, and the chart of the checkout installs them. Needs Go and ko (bin/ko, or KO).
#   release  the published chart at TREEBIND_VERSION, which has to be set, such as 0.1.0-beta.2. The images are those of that
#            release, which the nodes pull from ghcr.io. A release is at oci://ghcr.io/treebind/charts/treebind, and one up to
#            0.1.0-beta.1 is under the owner that the repository had then (hack/published-chart.sh).
#
# The Git remote (SOAK_REMOTE):
#   local    the default: the throwaway ssh remote of hack/dev-ssh.sh, in the namespace SOAK_REMOTE_NAMESPACE, with its repository
#            and its host key on a claim of their own so that they survive its pod (hack/soak/manifests/remote). The branch is
#            SOAK_BRANCH, main when unset, and the writer makes it.
#   github   a repository on a host outside the cluster. There is no remote in the cluster and no claim for one. Set
#              SOAK_REPO_URL    ssh://git@github.com/<owner>/<repo>.git, in this form: the CRD refuses git@host:path
#              SOAK_BRANCH      soak when unset: a branch that exists and has a commit already
#              SOAK_DEPLOY_KEY  the file of the private deploy key, with write access to the repository, and not readable by others
#              SOAK_KNOWN_HOSTS the file of the known hosts that has the keys of the host, which you got from a source other than
#                               the connection (docs/host-keys.md). Nothing here asks the host: ssh-keyscan is never run.
#            The script refuses to start unless git ls-remote with that key, and with those known hosts and nothing else,
#            shows the branch, and says what is missing. The Secret and the ConfigMap that the Treebind and the remote writer read
#            are made from the two files.
#
# Environment, besides those of lib.sh (SOAK_CLUSTER, SOAK_DIR, SOAK_NAMESPACE, SOAK_SUBPATH, SOAK_REMOTE_NAMESPACE, KUBECTL,
# KIND, HELM, KO) and the settings of the writers (docs/soak-test.md has the list):
#   SOAK_MODE                      dev
#   TREEBIND_VERSION               the version of SOAK_MODE=release
#   SOAK_CLAIM_SIZE                2Gi     the size of the claim
#   SOAK_REMOTE_SIZE               4Gi     the size of the claim of the Git remote of the cluster
#   SOAK_MAX_COMMITS_PER_HOUR      unset   spec.commit.maxPerHour of the Treebind, whose default is 60
#   SOAK_METRICS_SERVER_VERSION    v0.9.1  the release of metrics-server, which is fetched from the network (see below)
#   SOAK_METRICS_SERVER_SHA256     the SHA-256 of that release's components.yaml, which has to be set with another version
#   SOAK_READY_TIMEOUT             900     seconds to wait for the first sync
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# A new run takes its settings from the environment only, and not from the soak.env of an earlier run in the same SOAK_DIR.
soak_fresh=1
# shellcheck source=hack/soak/lib.sh
source "$here/lib.sh"
# A path that the environment gives is from the directory that the script was started in, and the script works from the root
# of the checkout: such a path is made absolute first.
for name in SOAK_DEPLOY_KEY SOAK_KNOWN_HOSTS KIND KUBECTL KO; do
  value="${!name:-}"
  if [[ "$value" == */* && "$value" != /* ]]; then
    printf -v "$name" '%s/%s' "$PWD" "$value"
    export "${name?}"
  fi
done
cd "$SOAK_ROOT"

SOAK_MODE="${SOAK_MODE:-dev}"
TREEBIND_VERSION="${TREEBIND_VERSION:-}"
KO="${KO:-$SOAK_ROOT/bin/ko}"
HELM="${HELM:-}"
SOAK_MAX_COMMITS_PER_HOUR="${SOAK_MAX_COMMITS_PER_HOUR:-}"
SOAK_READY_TIMEOUT="${SOAK_READY_TIMEOUT:-900}"
# metrics-server: the release manifest of the project, kubernetes-sigs/metrics-server, downloaded from github.com when this runs,
# held to a SHA-256 that is the one GitHub publishes for the asset components.yaml of the release. The manifest runs the image
# registry.k8s.io/metrics-server/metrics-server:<version>, which the node pulls. Both need the network.
SOAK_METRICS_SERVER_VERSION="${SOAK_METRICS_SERVER_VERSION:-v0.9.1}"
default_metrics_sha=3c7f57cdbee0f57fb0259a150e8f6d6cb4f29d72d1aa5dce8803151dd6d4c2a1
if [ "$SOAK_METRICS_SERVER_VERSION" = v0.9.1 ]; then
  SOAK_METRICS_SERVER_SHA256="${SOAK_METRICS_SERVER_SHA256:-$default_metrics_sha}"
else
  SOAK_METRICS_SERVER_SHA256="${SOAK_METRICS_SERVER_SHA256:-}"
fi
RELEASE=treebind
# shellcheck source=hack/published-chart.sh
source "$SOAK_ROOT/hack/published-chart.sh"

started=$SECONDS
step() { printf '\n=== [%ss] %s\n' "$((SECONDS - started))" "$*"; }
fail() { soak_fail "$@"; }

# What is wrong with the settings is said before anything is made.
problems=()
need() { command -v "$1" >/dev/null 2>&1 || problems+=("$1 is not installed or not on the PATH"); }
for program in docker "$KIND" "$KUBECTL" jq curl git sha256sum ssh-keygen; do need "$program"; done
[ "$SOAK_REMOTE" != github ] || need ssh
case "$SOAK_MODE" in
  dev)
    need go
    [ -x "$KO" ] || problems+=("ko is not at $KO: run make ko, or set KO")
    ;;
  release)
    semver='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.[0-9]+)?$'
    [[ "$TREEBIND_VERSION" =~ $semver ]] || problems+=("TREEBIND_VERSION is '$TREEBIND_VERSION': SOAK_MODE=release needs the version of a published release, such as 0.1.0-beta.2")
    ;;
  *) problems+=("SOAK_MODE is '$SOAK_MODE': set it to dev or to release") ;;
esac
[ -n "$SOAK_METRICS_SERVER_SHA256" ] || problems+=("SOAK_METRICS_SERVER_SHA256 is not set: it has to go with SOAK_METRICS_SERVER_VERSION=$SOAK_METRICS_SERVER_VERSION")
[[ "$SOAK_NAMESPACE" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || problems+=("SOAK_NAMESPACE is not a namespace name: $SOAK_NAMESPACE")
[[ "$SOAK_REMOTE_NAMESPACE" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || problems+=("SOAK_REMOTE_NAMESPACE is not a namespace name: $SOAK_REMOTE_NAMESPACE")
[[ "$SOAK_SUBPATH" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || problems+=("SOAK_SUBPATH is not a plain directory name: $SOAK_SUBPATH")
[[ "$SOAK_CLUSTER" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || problems+=("SOAK_CLUSTER is not a name that kind takes: $SOAK_CLUSTER")
[ -z "$SOAK_MAX_COMMITS_PER_HOUR" ] || [[ "$SOAK_MAX_COMMITS_PER_HOUR" =~ ^[1-9][0-9]{0,4}$ ]] || problems+=("SOAK_MAX_COMMITS_PER_HOUR is '$SOAK_MAX_COMMITS_PER_HOUR': a number from 1 to 10000")

if [ "$SOAK_REMOTE" = github ]; then
  [ -n "${SOAK_REPO_URL:-}" ] || problems+=("SOAK_REPO_URL is not set: the address of the repository, ssh://git@github.com/<owner>/<repo>.git")
  if [ -n "${SOAK_REPO_URL:-}" ] && [[ "$SOAK_REPO_URL" != ssh://* ]]; then
    problems+=("SOAK_REPO_URL is '$SOAK_REPO_URL': it has to start with ssh://, as in ssh://git@github.com/<owner>/<repo>.git. The CRD refuses git@host:path")
  fi
  if [ -z "${SOAK_DEPLOY_KEY:-}" ]; then
    problems+=("SOAK_DEPLOY_KEY is not set: the file of the private deploy key, with write access to the repository")
  elif [ ! -f "$SOAK_DEPLOY_KEY" ]; then
    problems+=("SOAK_DEPLOY_KEY is not a file: $SOAK_DEPLOY_KEY")
  elif [ -n "$(stat -c %a "$SOAK_DEPLOY_KEY" | grep -v '00$' || true)" ]; then
    problems+=("SOAK_DEPLOY_KEY $SOAK_DEPLOY_KEY can be read by others: chmod 600 it, as ssh needs")
  fi
  if [ -z "${SOAK_KNOWN_HOSTS:-}" ]; then
    problems+=("SOAK_KNOWN_HOSTS is not set: the file with the host keys of the Git host, from a source other than the connection (docs/host-keys.md). This script never runs ssh-keyscan")
  elif [ ! -s "$SOAK_KNOWN_HOSTS" ]; then
    problems+=("SOAK_KNOWN_HOSTS is not a file with something in it: $SOAK_KNOWN_HOSTS")
  fi
else
  [ -z "${SOAK_DEPLOY_KEY:-}${SOAK_KNOWN_HOSTS:-}" ] || problems+=("SOAK_DEPLOY_KEY and SOAK_KNOWN_HOSTS are for SOAK_REMOTE=github: with SOAK_REMOTE=local, hack/dev-ssh.sh makes both")
fi
if [ "${#problems[@]}" -gt 0 ]; then
  printf 'FAIL: the soak cannot start, because:\n' >&2
  printf '  - %s\n' "${problems[@]}" >&2
  exit 1
fi

if [ "$SOAK_REMOTE" = github ]; then
  SOAK_DEPLOY_KEY="$(realpath "$SOAK_DEPLOY_KEY")"
  SOAK_KNOWN_HOSTS="$(realpath "$SOAK_KNOWN_HOSTS")"
  export SOAK_DEPLOY_KEY SOAK_KNOWN_HOSTS
  step "checking that the key shows the branch $SOAK_BRANCH of $SOAK_REPO_URL"
  # The key, and the known hosts of the file and no others: the same ssh that the host uses later, in compare.sh.
  status=0
  heads="$(GIT_TERMINAL_PROMPT=0 GIT_SSH_COMMAND="$(soak_host_ssh)" git ls-remote --exit-code --heads "$SOAK_REPO_URL" "refs/heads/$SOAK_BRANCH" 2>"$SOAK_DIR/ls-remote.err")" || status=$?
  if [ "$status" -eq 2 ]; then
    fail "the repository has no branch $SOAK_BRANCH. The branch has to exist and have a commit before the soak starts: docs/soak-test.md says how to make it"
  elif [ "$status" -ne 0 ]; then
    cat "$SOAK_DIR/ls-remote.err" >&2
    fail "git ls-remote could not read $SOAK_REPO_URL with the key $SOAK_DEPLOY_KEY and the known hosts $SOAK_KNOWN_HOSTS. Look for: the deploy key is not added to the repository, the known hosts file has no key for the host under the name of the address, the address is wrong"
  fi
  rm -f "$SOAK_DIR/ls-remote.err"
  echo "$heads"
fi

if "$KIND" get clusters 2>/dev/null | grep -qx "$SOAK_CLUSTER"; then
  fail "the kind cluster $SOAK_CLUSTER exists already: delete it with hack/soak/down.sh, or give this soak another SOAK_CLUSTER"
fi

# What the other scripts need to know of this run, so that they do not have to be given it again.
{
  for name in SOAK_CLUSTER SOAK_NAMESPACE SOAK_REMOTE_NAMESPACE SOAK_SUBPATH SOAK_REMOTE SOAK_BRANCH; do
    printf '%s=%q\n' "$name" "${!name}"
  done
  if [ "$SOAK_REMOTE" = github ]; then
    for name in SOAK_REPO_URL SOAK_DEPLOY_KEY SOAK_KNOWN_HOSTS; do
      printf '%s=%q\n' "$name" "${!name}"
    done
  fi
} >"$SOAK_DIR/soak.env"

# A failure leaves the cluster as it is, to be looked at.
trap 'status=$?; [ "$status" -eq 0 ] || printf "\nThe setup failed. The cluster is left as it is: KUBECONFIG=%s kubectl get pods -A\nDelete it with hack/soak/down.sh.\n" "$SOAK_KUBECONFIG" >&2' EXIT

step "creating the kind cluster $SOAK_CLUSTER"
"$KIND" create cluster --name "$SOAK_CLUSTER"
soak_connect || fail "cannot write the kubeconfig of the cluster $SOAK_CLUSTER"
k wait --for=condition=Ready node --all --timeout=120s

step "installing metrics-server $SOAK_METRICS_SERVER_VERSION (downloaded from github.com, and its image pulled from registry.k8s.io)"
scratch="$(mktemp -d)"
trap 'status=$?; rm -rf "$scratch"; [ "$status" -eq 0 ] || printf "\nThe setup failed. The cluster is left as it is: KUBECONFIG=%s kubectl get pods -A\nDelete it with hack/soak/down.sh.\n" "$SOAK_KUBECONFIG" >&2' EXIT
curl --retry 3 --retry-all-errors -fsSLo "$scratch/components.yaml" \
  "https://github.com/kubernetes-sigs/metrics-server/releases/download/$SOAK_METRICS_SERVER_VERSION/components.yaml"
echo "$SOAK_METRICS_SERVER_SHA256  $scratch/components.yaml" | sha256sum -c -
k apply -f "$scratch/components.yaml"
# The kubelets of kind have certificates that metrics-server does not know.
k -n kube-system patch deployment metrics-server --type=json \
  -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]'
k -n kube-system rollout status deployment/metrics-server --timeout=180s

step "installing the operator ($SOAK_MODE)"
if [ -z "$HELM" ]; then
  if command -v helm >/dev/null 2>&1; then
    HELM=helm
  else
    # shellcheck source=hack/pinned-helm.sh
    source "$SOAK_ROOT/hack/pinned-helm.sh"
    install_helm
  fi
fi
helm_args=(--kubeconfig "$SOAK_KUBECONFIG" --kube-context "kind-$SOAK_CLUSTER")
if [ "$SOAK_MODE" = dev ]; then
  # As `make dev` builds them: ko into the nodes of the cluster, which needs no registry. ko loads an image with the kind on its PATH.
  PATH="$(dirname "$(command -v "$KIND")"):$PATH"
  export PATH
  CLUSTER="$SOAK_CLUSTER"
  # shellcheck source=hack/kind-images.sh
  source "$SOAK_ROOT/hack/kind-images.sh"
  build_images
  "$HELM" "${helm_args[@]}" install "$RELEASE" charts/treebind --namespace "$SOAK_OPERATOR_NAMESPACE" --create-namespace \
    --set "manager.image.repository=${OPERATOR_IMAGE%:*}" --set "manager.image.tag=${OPERATOR_IMAGE##*:}" \
    --set "agent.image.repository=${AGENT_IMAGE%:*}" --set "agent.image.tag=${AGENT_IMAGE##*:}" --wait --timeout 300s
  images="operator $OPERATOR_IMAGE, agent $AGENT_IMAGE"
else
  "$HELM" "${helm_args[@]}" install "$RELEASE" "$(published_chart "$TREEBIND_VERSION")" --version "$TREEBIND_VERSION" \
    --namespace "$SOAK_OPERATOR_NAMESPACE" --create-namespace --wait --timeout 300s
  registry="ghcr.io/$(published_owner "$TREEBIND_VERSION")"
  images="release $TREEBIND_VERSION: $registry/treebind-operator:v$TREEBIND_VERSION, $registry/treebind-agent:v$TREEBIND_VERSION"
fi
k wait --for=condition=Established crd/treebinds.treebind.example.org --timeout=60s

step "making the namespace $SOAK_NAMESPACE"
soak_render <"$here/manifests/app-namespace.yaml" | k apply -f -

if [ "$SOAK_REMOTE" = local ]; then
  step "starting the ssh remote of hack/dev-ssh.sh in $SOAK_REMOTE_NAMESPACE"
  # hack/dev-ssh.sh makes the key, the remote and the known hosts, with a remote whose repository is in an emptyDir.
  KUBECTL="$KUBECTL" REMOTE_NAMESPACE="$SOAK_REMOTE_NAMESPACE" CLAIM="$SOAK_CLAIM" "$SOAK_ROOT/hack/dev-ssh.sh" "$SOAK_NAMESPACE" >/dev/null
  step "giving the remote a claim for its repository and its host key"
  k -n "$SOAK_REMOTE_NAMESPACE" delete deployment "$SOAK_REMOTE_DEPLOY" --wait=true
  k kustomize "$here/manifests/remote" | sed "s/treebind-dev/$SOAK_REMOTE_NAMESPACE/g" | soak_render | k apply -f -
  k -n "$SOAK_REMOTE_NAMESPACE" rollout status "deployment/$SOAK_REMOTE_DEPLOY" --timeout=300s
  # The new pod made a host key of its own, which it keeps from now on, so the known hosts are written again.
  hostkey="$(soak_in_remote cat /etc/ssh/ssh_host_ed25519_key.pub | cut -d' ' -f1,2)"
  echo "$SOAK_REMOTE_DEPLOY.$SOAK_REMOTE_NAMESPACE.svc.cluster.local $hostkey" >"$scratch/known_hosts"
  k -n "$SOAK_NAMESPACE" create configmap "$SOAK_HOSTS_CONFIGMAP" --from-file=known_hosts="$scratch/known_hosts" \
    --dry-run=client -o yaml | k apply -f -
else
  step "making the Secret and the ConfigMap of the deploy key and the known hosts"
  k -n "$SOAK_NAMESPACE" create secret generic "$SOAK_KEY_SECRET" --from-file=id_ed25519="$SOAK_DEPLOY_KEY" \
    --dry-run=client -o yaml | k apply -f -
  k -n "$SOAK_NAMESPACE" create configmap "$SOAK_HOSTS_CONFIGMAP" --from-file=known_hosts="$SOAK_KNOWN_HOSTS" \
    --dry-run=client -o yaml | k apply -f -
fi

step "making the scripts of the writers a ConfigMap each"
k -n "$SOAK_NAMESPACE" create configmap soak-app-scripts --from-file="$here/app-writer.sh" --from-file="$here/writer-lib.sh" \
  --dry-run=client -o yaml | k apply -f -
k -n "$SOAK_NAMESPACE" create configmap soak-remote-writer-scripts --from-file="$here/remote-writer.sh" --from-file="$here/writer-lib.sh" \
  --dry-run=client -o yaml | k apply -f -

step "starting the remote writer"
soak_render <"$here/manifests/remote-writer.yaml" | k apply -f -
k -n "$SOAK_NAMESPACE" rollout status "deployment/$SOAK_WRITER" --timeout=300s
if [ "$SOAK_REMOTE" = local ]; then
  # The branch of an empty repository does not exist until the writer has pushed to it.
  deadline=$((SECONDS + 300))
  until soak_in_remote git -c safe.directory='*' -C /srv/sample.git rev-parse --verify -q "refs/heads/$SOAK_BRANCH" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$deadline" ] || fail "the remote writer has not pushed to the branch $SOAK_BRANCH in 300 seconds: kubectl -n $SOAK_NAMESPACE logs deploy/$SOAK_WRITER"
    sleep 3
  done
fi

step "applying the claim and the Treebind"
{
  soak_render <"$here/manifests/treebind.yaml"
  if [ -n "$SOAK_MAX_COMMITS_PER_HOUR" ]; then
    printf '  commit:\n    maxPerHour: %s\n' "$SOAK_MAX_COMMITS_PER_HOUR"
  fi
} | k apply -f -
# The sync pod makes the synced directory, which the application then finds as the agent made it. An application that starts
# first makes the kubelet make the directory, as root, and the agent cannot write to it.
deadline=$((SECONDS + SOAK_READY_TIMEOUT))
until k -n "$SOAK_NAMESPACE" get treebind "$SOAK_TREEBIND" -o jsonpath='{.status.lastSyncedCommit}' 2>/dev/null | grep -q .; do
  [ "$SECONDS" -lt "$deadline" ] || fail "the Treebind was not synced in ${SOAK_READY_TIMEOUT}s: kubectl -n $SOAK_NAMESPACE describe treebind $SOAK_TREEBIND"
  sleep 5
done
k -n "$SOAK_NAMESPACE" wait --for=condition=Synced "treebind/$SOAK_TREEBIND" --timeout=120s

step "starting the application"
soak_render <"$here/manifests/app.yaml" | k apply -f -
k -n "$SOAK_NAMESPACE" rollout status "deployment/$SOAK_APP" --timeout=300s

{
  echo "started: $(soak_now)"
  echo "mode: $SOAK_MODE"
  echo "images: $images"
  echo "remote: $SOAK_REMOTE, $(soak_repo_label), branch $SOAK_BRANCH"
  echo "kubernetes: $(k get nodes -o jsonpath='{.items[0].status.nodeInfo.kubeletVersion}')"
  echo "kind: $("$KIND" version)"
  echo "node image: $(docker inspect --format '{{.Config.Image}}' "$SOAK_CLUSTER-control-plane" 2>/dev/null || echo unknown)"
  echo "metrics-server: $SOAK_METRICS_SERVER_VERSION"
  echo "claim size: $SOAK_CLAIM_SIZE"
  echo "commit limit: ${SOAK_MAX_COMMITS_PER_HOUR:-the default of the CRD}"
  for name in SOAK_SEED SOAK_MIN_FILES SOAK_MAX_FILES SOAK_MAX_KIB SOAK_BINARY_ONE_IN SOAK_APP_INTERVAL SOAK_APP_BURST_EVERY \
    SOAK_REMOTE_INTERVAL SOAK_REMOTE_BURST_EVERY; do
    echo "$name: ${!name}"
  done
} >"$SOAK_DIR/setup.txt"

step "the soak is running"
cat <<EOF

The Treebind $SOAK_NAMESPACE/$SOAK_TREEBIND is synced. To look at it, in this shell or another:

  export KUBECONFIG=$SOAK_KUBECONFIG
  kubectl -n $SOAK_NAMESPACE get treebind,pods
  kubectl -n $SOAK_NAMESPACE logs deploy/$SOAK_APP -c app --tail=5
  kubectl -n $SOAK_NAMESPACE logs deploy/$SOAK_WRITER --tail=5
  kubectl top pod -A --containers

Start the record, from the directory that has $SOAK_DIR as ./soak-data, or with SOAK_DIR set:

  nohup $here/sample.sh >/dev/null 2>&1 &

Later: $here/report.sh for the Markdown of the issue, $here/compare.sh to stop the writers and compare the trees,
$here/down.sh to delete the cluster. docs/soak-test.md says what each does.
EOF
