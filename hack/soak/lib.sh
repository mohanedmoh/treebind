#!/usr/bin/env bash
# The settings that the scripts of hack/soak share, and a few helpers. It is sourced, never run. Every script of the soak test
# reads its settings from the environment, with the defaults below. hack/soak/up.sh also writes the ones that say which
# cluster and which repository the soak uses to $SOAK_DIR/soak.env, and a script that finds that file takes what the environment
# does not set from it, so that sample.sh and compare.sh of a run that is two weeks old need not be given them again.
#
# Where the soak runs and what it is called:
#   SOAK_CLUSTER            treebind-soak        the kind cluster
#   SOAK_DIR                ./soak-data          where the records, the reports and the kubeconfig are kept
#   SOAK_NAMESPACE          treebind-soak-app    the namespace of the Treebind, the application and the remote writer
#   SOAK_SUBPATH            soak                 the directory of the claim that the Treebind syncs
#   SOAK_REMOTE             local                local: a Git remote in the cluster, github: a repository on a host outside it
#   SOAK_REMOTE_NAMESPACE   treebind-soak-remote the namespace of the Git remote in the cluster (SOAK_REMOTE=local)
#   SOAK_BRANCH             main, or soak with SOAK_REMOTE=github
#   SOAK_REPO_URL, SOAK_DEPLOY_KEY, SOAK_KNOWN_HOSTS   for SOAK_REMOTE=github: see up.sh
# The programs: KUBECTL, KIND, HELM, KO.

SOAK_LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SOAK_ROOT="$(cd "$SOAK_LIB_DIR/../.." && pwd)"

KUBECTL="${KUBECTL:-kubectl}"
KIND="${KIND:-kind}"

soak_say() { printf '%s\n' "$*"; }
soak_fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}
soak_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

SOAK_DIR="${SOAK_DIR:-./soak-data}"
mkdir -p "$SOAK_DIR"
SOAK_DIR="$(cd "$SOAK_DIR" && pwd)"

# Settings that an earlier hack/soak/up.sh saved, for what the environment does not set.
soak_load_saved() {
  local file="$SOAK_DIR/soak.env" line name
  [ -f "$file" ] || return 0
  while IFS= read -r line; do
    name="${line%%=*}"
    [[ "$name" =~ ^SOAK_[A-Z_]+$ ]] || continue
    [ -z "${!name+x}" ] || continue
    eval "export $line"
  done <"$file"
}
# hack/soak/up.sh sets soak_fresh: it starts a run, and writes the file.
[ -n "${soak_fresh:-}" ] || soak_load_saved

SOAK_CLUSTER="${SOAK_CLUSTER:-treebind-soak}"
SOAK_NAMESPACE="${SOAK_NAMESPACE:-treebind-soak-app}"
SOAK_REMOTE_NAMESPACE="${SOAK_REMOTE_NAMESPACE:-treebind-soak-remote}"
SOAK_SUBPATH="${SOAK_SUBPATH:-soak}"
SOAK_REMOTE="${SOAK_REMOTE:-local}"
SOAK_KUBECONFIG="${SOAK_KUBECONFIG:-$SOAK_DIR/kubeconfig}"

# The names of what the soak makes in the cluster. They are fixed: the scripts look for them.
SOAK_TREEBIND=soak
SOAK_CLAIM=soak-claim
SOAK_APP=soak-app
SOAK_WRITER=soak-remote-writer
SOAK_REMOTE_DEPLOY=git-remote-ssh
SOAK_SYNC_POD="$SOAK_TREEBIND-sync-0"
SOAK_OPERATOR_NAMESPACE=treebind-system

case "$SOAK_REMOTE" in
  local)
    [ -z "${SOAK_REPO_URL:-}" ] || soak_fail "SOAK_REPO_URL is for SOAK_REMOTE=github: with SOAK_REMOTE=local the remote is the one in the cluster"
    SOAK_BRANCH="${SOAK_BRANCH:-main}"
    SOAK_KEY_SECRET=dev-deploy-key
    SOAK_HOSTS_CONFIGMAP=dev-known-hosts
    SOAK_CREATE_BRANCH=1
    SOAK_REPO_URL="ssh://git@$SOAK_REMOTE_DEPLOY.$SOAK_REMOTE_NAMESPACE.svc.cluster.local/srv/sample.git"
    ;;
  github)
    SOAK_BRANCH="${SOAK_BRANCH:-soak}"
    SOAK_KEY_SECRET=soak-deploy-key
    SOAK_HOSTS_CONFIGMAP=soak-known-hosts
    SOAK_CREATE_BRANCH=0
    ;;
  *) soak_fail "SOAK_REMOTE is '$SOAK_REMOTE': set it to local or to github" ;;
esac
export SOAK_REMOTE SOAK_BRANCH SOAK_REPO_URL SOAK_CLUSTER SOAK_NAMESPACE SOAK_REMOTE_NAMESPACE SOAK_SUBPATH SOAK_DIR

# soak_repo_label says where the repository is without naming it: the address for the remote of the cluster, and only the host for a
# repository on a Git host, whose owner and name are not for an issue. What the scripts save and print for the issue uses it.
soak_repo_label() {
  local rest
  if [ "$SOAK_REMOTE" = local ]; then
    printf '%s' "$SOAK_REPO_URL"
  else
    rest="${SOAK_REPO_URL#ssh://}"
    rest="${rest#*@}"
    printf 'a repository on %s' "${rest%%/*}"
  fi
}

# k runs kubectl against the kind cluster of the soak and against no other: the kubeconfig has that cluster alone.
k() { "$KUBECTL" --kubeconfig "$SOAK_KUBECONFIG" --context "kind-$SOAK_CLUSTER" "$@"; }

# soak_connect writes the kubeconfig of the cluster, from kind, and puts it where every program of the soak reads it.
soak_connect() {
  "$KIND" get clusters 2>/dev/null | grep -qx "$SOAK_CLUSTER" || return 1
  "$KIND" export kubeconfig --name "$SOAK_CLUSTER" --kubeconfig "$SOAK_KUBECONFIG" >/dev/null 2>&1 || return 1
  chmod 600 "$SOAK_KUBECONFIG"
  export KUBECONFIG="$SOAK_KUBECONFIG"
}

# soak_host_ssh prints the ssh command that the host uses for its own checks of the repository with SOAK_REMOTE=github, and
# that the remote writer uses in the pod: the deploy key and nothing else, and the keys of the known hosts file and nothing
# else, with no host trusted on first use.
soak_host_ssh() {
  printf 'ssh -i %q -o IdentitiesOnly=yes -o UserKnownHostsFile=%q -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes' \
    "$SOAK_DEPLOY_KEY" "$SOAK_KNOWN_HOSTS"
}

# soak_render reads a manifest on its standard input and prints it with the @NAME@ in it replaced by the setting of that name.
soak_render() {
  local name value script=
  for name in SOAK_NAMESPACE SOAK_REMOTE_NAMESPACE SOAK_SUBPATH SOAK_BRANCH SOAK_REPO_URL SOAK_KEY_SECRET SOAK_HOSTS_CONFIGMAP \
    SOAK_CREATE_BRANCH SOAK_CLAIM_SIZE SOAK_REMOTE_SIZE SOAK_SEED SOAK_MIN_FILES SOAK_MAX_FILES SOAK_MAX_KIB SOAK_BINARY_ONE_IN \
    SOAK_APP_INTERVAL SOAK_APP_BURST_EVERY SOAK_REMOTE_INTERVAL SOAK_REMOTE_BURST_EVERY SOAK_HEARTBEAT; do
    value="${!name:-}"
    # The values are names, numbers and addresses. A '|' or a '&' would be read by sed, so they are refused.
    [[ "$value" != *[\|\&\\]* ]] || soak_fail "$name has a character that a manifest cannot take: $value"
    script+="s|@$name@|$value|g;"
  done
  sed -e "$script"
}

# The defaults of the settings that the manifests take.
SOAK_CLAIM_SIZE="${SOAK_CLAIM_SIZE:-2Gi}"
SOAK_REMOTE_SIZE="${SOAK_REMOTE_SIZE:-4Gi}"
SOAK_SEED="${SOAK_SEED:-1}"
SOAK_MIN_FILES="${SOAK_MIN_FILES:-200}"
SOAK_MAX_FILES="${SOAK_MAX_FILES:-2000}"
SOAK_MAX_KIB="${SOAK_MAX_KIB:-16}"
SOAK_BINARY_ONE_IN="${SOAK_BINARY_ONE_IN:-20}"
SOAK_APP_INTERVAL="${SOAK_APP_INTERVAL:-120}"
SOAK_APP_BURST_EVERY="${SOAK_APP_BURST_EVERY:-900}"
SOAK_REMOTE_INTERVAL="${SOAK_REMOTE_INTERVAL:-180}"
SOAK_REMOTE_BURST_EVERY="${SOAK_REMOTE_BURST_EVERY:-900}"
SOAK_HEARTBEAT="${SOAK_HEARTBEAT:-60}"

# soak_in_measurer runs a command in the measurer container of the application's pod.
soak_in_measurer() { k -n "$SOAK_NAMESPACE" exec "deploy/$SOAK_APP" -c measurer -- "$@"; }

# soak_in_remote runs a command in the pod of the Git remote of the cluster (SOAK_REMOTE=local).
soak_in_remote() { k -n "$SOAK_REMOTE_NAMESPACE" exec "deploy/$SOAK_REMOTE_DEPLOY" -c sshd -- "$@"; }
