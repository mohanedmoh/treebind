#!/usr/bin/env bash
# Upgrades the Helm chart from the newest release to the checkout on a kind cluster, as a user does with
# `helm upgrade --reuse-values`, and proves that a Treebind that was syncing keeps syncing and that nothing is lost: the
# risk that a change to the CRD or to the behaviour of the operator or the agent breaks the objects that a cluster has
# stored (R-15). It installs the release from oci://ghcr.io/mohanedmoh/charts/treebind, applies a Treebind that syncs in
# both directions against the ssh remote of hack/dev-ssh.sh, and records what the upgrade must keep: the uid of the Treebind
# and of its claim, its spec, the sync pod, the files of the volume and the tip of the remote. It then builds the operator and
# the agent image from the checkout with ko into the nodes of the cluster, upgrades to the chart of the checkout with those
# images, and checks that
#   - the Treebind was not recreated and its spec has every field that it had, with the same value (a field that the new
#     CRD defaults may be added), the claim was not recreated, and the values of the release are still there;
#   - the CRD of the cluster is the CRD of the checkout, and serves every version that objects are stored in;
#   - the operator runs the images of the checkout, and the sync pod was replaced by one with the agent image of the checkout;
#   - the sync pod of the checkout has synced a change and the status names it within RESYNC_BOUND seconds, the upgrade made
#     no commit on the remote, and the only commits after it are the two that the test asked for;
#   - every file of the volume and of the remote is intact, and a change on either side reaches the other after the upgrade;
#   - the status names the tip of the remote, the state directory of the agent is private (mode 0700), the sync pod was
#     replaced once, neither it nor the operator has restarted, and the log of the operator has no error but a conflict on a
#     status update;
#   - beside it, PULLERS Treebinds that only pull were not recreated, each got a sync pod with the new agent image once, and
#     each is Synced at the tip of the remote; and the operator replaced at most MAX_UNAVAILABLE sync pods at a time
#     (R-31, docs/adr/0060): a sampler counts every second the Treebinds whose sync pod is not ready or is ending, and the
#     most that it counted is held, with an event SyncPodReplacementStarted for each Treebind and none that one was late.
#
# Usage: hack/test-upgrade.sh      (make test-upgrade makes the cluster, runs this and deletes it when the test passes)
#
# The cluster has to be fresh: no Treebind CRD and no namespace treebind-system, so that the release that this installs is
# the only one. Environment:
#   FROM_VERSION  the chart version to upgrade from, without a leading v; the newest published release when unset, which is
#                 read from the tags of the chart in GHCR (no token needed)
#   RESYNC_BOUND  seconds that the Treebind has to be Synced and Ready again within after the upgrade, 600 when unset
#   PULLERS       how many Treebinds that only pull are made beside it, 7 when unset, so that the upgrade replaces 8 sync pods
#   MAX_UNAVAILABLE  the chart value agent.maxUnavailable that the upgrade sets, 2 when unset: 8 sync pods are replaced in 4
#                 rounds, which is a few minutes, and a limit above 1 is held as well as the number of rounds
#   KIND_CLUSTER  the kind cluster, treebind-test-e2e when unset
#   KIND, KO, KUBECTL  the programs, `kind`, bin/ko and `kubectl` when unset
#   HELM, HELM_DIR     as for hack/pinned-helm.sh
# It needs curl, jq and ssh-keygen as well as Docker, and the network for the release, its images and the ssh server.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

CLUSTER="${KIND_CLUSTER:-treebind-test-e2e}"
KIND="${KIND:-kind}"
KO="${KO:-$root/bin/ko}"
KUBECTL="${KUBECTL:-kubectl}"
export KUBECTL
FROM_VERSION="${FROM_VERSION:-}"
RESYNC_BOUND="${RESYNC_BOUND:-600}"
PULLERS="${PULLERS:-7}"
MAX_UNAVAILABLE="${MAX_UNAVAILABLE:-2}"
# shellcheck source=hack/pinned-helm.sh
source "$root/hack/pinned-helm.sh"
# shellcheck source=hack/kind-images.sh
source "$root/hack/kind-images.sh"

PUBLISHED_CHART=oci://ghcr.io/mohanedmoh/charts/treebind
REGISTRY_CHART=mohanedmoh/charts/treebind
# The versions that release.yml accepts for a tag, without the v (as for hack/quickstart-version.sh).
SEMVER='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.[0-9]+)?$'
RELEASE=treebind
NAMESPACE=treebind-system
CRD=treebinds.treebind.example.org
APP_NAMESPACE=upgrade-smoke
REMOTE_NAMESPACE=treebind-dev
REMOTE_REPOSITORY=/srv/sample.git
BRANCH=main
TREEBIND=upgrade
SYNC_POD="$TREEBIND-sync-0"
APP_POD="$TREEBIND-app"
CLAIM="$TREEBIND-data"
# A value that the release is installed with, and that --reuse-values has to carry over to the upgrade.
USER_VALUE_SET=manager.resources.limits.memory=192Mi
USER_VALUE_WANT=192Mi
# Which images the cluster has, and what the chart passes them as, is set by build_images.
OPERATOR_IMAGE=
AGENT_IMAGE=
# The process that counts the sync pods that are being replaced, from the upgrade on.
sampler=

started=$SECONDS
step() { printf '\n=== [%ss] %s\n' "$((SECONDS - started))" "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "ok: $*"; }

# expect WHAT WANT GOT fails unless the two are equal.
expect() { [ "$3" = "$2" ] || fail "$1: want '$2', got '$3'"; }

# retry for up to $1 seconds until the command that follows succeeds.
wait_for() {
  local limit="$1" what="$2" deadline
  shift 2
  deadline=$((SECONDS + limit))
  until "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$deadline" ] || fail "gave up after ${limit}s waiting for $what"
    sleep 2
  done
}

# The newest published release of the chart: the tags of its package in GHCR, which the registry lists to anyone with the
# anonymous token that it hands out. Tags that are not versions (the signatures, `artifacthub.io`) are left out, and the
# order is the one of semantic versions, in which 0.1.0-rc.1 comes before 0.1.0 and -alpha.9 before -alpha.10. Prints nothing
# when the tags cannot be read.
latest_release() {
  local token tags
  token="$(curl -fsS --retry 3 --max-time 30 "https://ghcr.io/token?scope=repository:$REGISTRY_CHART:pull" | jq -r '.token // empty')" || return 0
  [ -n "$token" ] || return 0
  tags="$(curl -fsS --retry 3 --max-time 30 -H "Authorization: Bearer $token" "https://ghcr.io/v2/$REGISTRY_CHART/tags/list?n=1000" | jq -r '.tags[]?')" || return 0
  printf '%s\n' "$tags" | grep -E "$SEMVER" | sed 's/-/~/' | sort -V | tail -n 1 | sed 's/~/-/' || true
}

# What the kubectl, the Helm and hack/dev-ssh.sh say they did on a failure: the state of the release and of the Treebind,
# and the logs of the operator and of the sync pod, which the upgrade replaced.
diagnose() {
  echo
  echo "=== what the cluster says"
  "$HELM" history "$RELEASE" -n "$NAMESPACE" || true
  "$HELM" status "$RELEASE" -n "$NAMESPACE" || true
  "$KUBECTL" -n "$NAMESPACE" get all,pdb -o wide || true
  "$KUBECTL" -n "$NAMESPACE" describe deployment || true
  "$KUBECTL" -n "$NAMESPACE" logs -l control-plane=controller-manager --prefix --tail=60 || true
  "$KUBECTL" -n "$APP_NAMESPACE" get treebind,statefulset,pod,pvc -o wide || true
  "$KUBECTL" -n "$APP_NAMESPACE" get statefulset -o custom-columns='NAME:.metadata.name,IMAGE:.spec.template.spec.containers[0].image,REPLACING-UNTIL:.metadata.annotations.treebind\.example\.org/replacing-until,TEMPLATE-GENERATION:.metadata.annotations.treebind\.example\.org/template-generation' || true
  [ ! -s "${scratch:-}/samples" ] || { echo "=== the sync pods that were not ready, by the second after the upgrade"; cat "$scratch/samples"; }
  "$KUBECTL" -n "$APP_NAMESPACE" get treebind "$TREEBIND" -o yaml || true
  "$KUBECTL" -n "$APP_NAMESPACE" describe pod || true
  "$KUBECTL" -n "$APP_NAMESPACE" logs "$SYNC_POD" --tail=80 || true
  "$KUBECTL" -n "$APP_NAMESPACE" logs "$SYNC_POD" --previous --tail=40 || true
  "$KUBECTL" get events -A --sort-by=.lastTimestamp | tail -40 || true
}

# Takes away what a run leaves in the cluster, so that the script can run on the same cluster again: the release, the
# Treebind with its sync pod, the CRD that the chart keeps, and the namespaces. A cluster that the target made is deleted
# afterwards.
cleanup() {
  local status=$?
  set +e
  stop_sampling
  [ "$status" -eq 0 ] || diagnose
  "$HELM" uninstall "$RELEASE" -n "$NAMESPACE" --wait --timeout 120s >/dev/null 2>&1
  "$KUBECTL" delete treebind --all -n "$APP_NAMESPACE" --timeout=120s >/dev/null 2>&1
  "$KUBECTL" delete crd "$CRD" --ignore-not-found --timeout=120s >/dev/null 2>&1
  "$KUBECTL" delete namespace "$APP_NAMESPACE" "$REMOTE_NAMESPACE" "$NAMESPACE" --ignore-not-found --timeout=180s >/dev/null 2>&1
  rm -rf "${scratch:-}"
  exit "$status"
}

# The claim, the pod of an application that mounts it, as the user that the agent image runs as, and the Treebind on the ssh
# remote that hack/dev-ssh.sh makes keys for.
manifest() {
  cat <<MANIFEST
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: $CLAIM, namespace: $APP_NAMESPACE}
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 100Mi}}
---
apiVersion: v1
kind: Pod
metadata: {name: $APP_POD, namespace: $APP_NAMESPACE}
spec:
  terminationGracePeriodSeconds: 1
  securityContext: {runAsUser: 65532, runAsGroup: 65532}
  containers:
  - name: app
    image: busybox:1.37
    command: ["sleep", "7200"]
    volumeMounts: [{name: data, mountPath: /data}]
  volumes:
  - name: data
    persistentVolumeClaim: {claimName: $CLAIM}
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: $TREEBIND, namespace: $APP_NAMESPACE}
spec:
  repository:
    url: ssh://git@git-remote-ssh.$REMOTE_NAMESPACE.svc.cluster.local$REMOTE_REPOSITORY
    branch: $BRANCH
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target: {claimName: $CLAIM}
  sync: {direction: bidirectional, interval: 10s, settleTime: 5s}
  commit: {authorName: treebind-test, authorEmail: treebind-test@example.com}
MANIFEST
}

# The Treebinds that only pull, beside the one that syncs in both directions, each with a claim of its own and no
# application: what they hold is the tip of the remote, which their status names.
pullers() {
  local i
  for ((i = 1; i <= PULLERS; i++)); do
    echo "$TREEBIND-pull-$i"
  done
}
pullers_manifest() {
  local name
  for name in $(pullers); do
    cat <<MANIFEST
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: $name-data, namespace: $APP_NAMESPACE}
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 100Mi}}
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata: {name: $name, namespace: $APP_NAMESPACE}
spec:
  repository:
    url: ssh://git@git-remote-ssh.$REMOTE_NAMESPACE.svc.cluster.local$REMOTE_REPOSITORY
    branch: $BRANCH
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target: {claimName: $name-data}
  sync: {direction: pull, interval: 10s}
MANIFEST
  done
}

app() { "$KUBECTL" -n "$APP_NAMESPACE" exec "$APP_POD" -- "$@"; }
app_file() { app cat "/data/$1" 2>/dev/null || true; }
# volume_has FILE CONTENT: the file of the volume has this one line.
volume_has() { [ "$(app_file "$1")" = "$2" ]; }

treebind_field() { "$KUBECTL" -n "$APP_NAMESPACE" get treebind "$TREEBIND" -o "jsonpath=$1" 2>/dev/null || true; }
# The status of one condition of the Treebind, or nothing when there is none yet.
condition() { treebind_field "{.status.conditions[?(@.type==\"$1\")].status}"; }
sync_pod_field() { "$KUBECTL" -n "$APP_NAMESPACE" get pod "$SYNC_POD" -o "jsonpath=$1" 2>/dev/null || true; }
# The conditions of the Treebind as one line.
conditions() { treebind_field '{range .status.conditions[*]}{.type}={.status}/{.reason} {end}'; }
# The same for the Treebind named first, and its sync pod.
field_of() { "$KUBECTL" -n "$APP_NAMESPACE" get treebind "$1" -o "jsonpath=$2" 2>/dev/null || true; }
condition_of() { field_of "$1" "{.status.conditions[?(@.type==\"$2\")].status}"; }
pod_field_of() { "$KUBECTL" -n "$APP_NAMESPACE" get pod "$1-sync-0" -o "jsonpath=$2" 2>/dev/null || true; }

remote() { "$KUBECTL" -n "$REMOTE_NAMESPACE" exec deploy/git-remote-ssh -- su git -c "$1"; }
remote_git() { remote "git -C $REMOTE_REPOSITORY $*"; }
remote_tip() { remote_git "rev-parse --verify refs/heads/$BRANCH"; }
# remote_has FILE CONTENT: the file at the tip of the remote has this one line.
remote_has() { [ "$(remote_git "show refs/heads/$BRANCH:$1" 2>/dev/null)" = "$2" ]; }
# remote_commit FILE CONTENT: a commit on the remote that adds the file, as someone does from a clone of their own.
remote_commit() {
  remote "cd /tmp/seed && git pull -q --ff-only $REMOTE_REPOSITORY $BRANCH && echo '$2' >'$1' && git add '$1' &&
    git commit -q -m 'add $1' && git push -q $REMOTE_REPOSITORY HEAD:$BRANCH"
}

# The Treebind is Synced and Ready, and the commit that the volume and the repository last agreed on is the tip of the remote.
# The operator reads the report of the agent every 30 seconds, so this takes a while after the pod of the sync is up.
synced_at_the_tip() {
  [ "$(condition Ready)" = True ] && [ "$(condition Synced)" = True ] &&
    [ "$(treebind_field '{.status.lastSyncedCommit}')" = "$(remote_tip)" ]
}

# Every Treebind that only pulls is Synced and Ready at the tip of the remote.
pullers_at_the_tip() {
  local name tip
  tip="$(remote_tip)"
  for name in $(pullers); do
    [ "$(condition_of "$name" Ready)" = True ] && [ "$(condition_of "$name" Synced)" = True ] &&
      [ "$(field_of "$name" '{.status.lastSyncedCommit}')" = "$tip" ] || return 1
  done
}

# Every Treebind that only pulls has a sync pod with the agent image of the checkout that is not the one before, and is
# Synced and Ready at the tip of the remote.
pullers_replaced() {
  local name
  for name in $(pullers); do
    [ "$(pod_field_of "$name" '{.metadata.uid}')" != "${puller_pods[$name]}" ] &&
      [ "$(pod_field_of "$name" '{.spec.containers[0].image}')" = "$AGENT_IMAGE" ] || return 1
  done
  pullers_at_the_tip
}

# replacing_now prints how many of the Treebinds have no sync pod that is ready and not ending, and which. A Treebind whose
# pod is gone, is ending, or is not ready yet is one whose sync pod is being replaced: before the upgrade there is none.
replacing_now() {
  "$KUBECTL" -n "$APP_NAMESPACE" get pods -l app.kubernetes.io/component=sync-agent -o json 2>/dev/null |
    jq -r --arg names "$TREEBIND $(pullers | tr '\n' ' ')" '
      [.items[] | select(.metadata.deletionTimestamp == null)
        | select(any(.status.conditions[]?; .type == "Ready" and .status == "True")) | .metadata.name] as $ready
      | [$names | split(" ")[] | select(. != "") | select(. as $name | any($ready[]; . == $name + "-sync-0") | not)]
      | "\(length) \(join(","))"'
}

# sample writes every second, until stop_sampling, the seconds since the upgrade began and what replacing_now prints. A
# read that fails is left out.
sample() {
  local line
  while [ ! -e "$scratch/stop-sampling" ]; do
    if line="$(replacing_now)" && [ -n "$line" ]; then
      echo "$((SECONDS - upgraded)) $line" >>"$scratch/samples"
    fi
    sleep 1
  done
}

stop_sampling() {
  [ -n "$sampler" ] || return 0
  touch "$scratch/stop-sampling"
  wait "$sampler" 2>/dev/null || true
  sampler=
}

# The sync pod is not the one that the old operator made, it has the agent image of the checkout, and the Treebind is Synced
# and Ready. The condition alone is not enough: the old one is there until the new operator has read the new pod.
resynced() {
  [ "$(sync_pod_field '{.metadata.uid}')" != "$pod_before" ] &&
    [ "$(sync_pod_field '{.spec.containers[0].image}')" = "$AGENT_IMAGE" ] &&
    [ "$(condition Ready)" = True ] && [ "$(condition Synced)" = True ]
}

# The errors in the log of the operator that the upgrade is not allowed to cause. A conflict on the update of a status ("the
# object has been modified") is the operator and the agent report both writing the Treebind, and is retried; the lines of the
# leader election are about the lease that two replicas share.
operator_errors() {
  local logs
  # A log that could not be read is not a log without errors.
  logs="$("$KUBECTL" -n "$NAMESPACE" logs -l control-plane=controller-manager --tail=-1 --prefix)" ||
    fail "could not read the log of the operator"
  [ -n "$logs" ] || fail "the log of the operator is empty"
  grep -E 'ERROR|"level":"error"' <<<"$logs" | grep -viE 'leaderelection|the object has been modified' || true
}

# A restart takes the log of what stopped the operator with it, so no pod of it may have had one.
operator_restarts() {
  "$KUBECTL" -n "$NAMESPACE" get pods -l control-plane=controller-manager \
    -o 'jsonpath={.items[*].status.containerStatuses[*].restartCount}'
}

operator_field() {
  "$KUBECTL" -n "$NAMESPACE" get deployment treebind-controller-manager -o "jsonpath=$1"
}

# The versions of the CRD that matter to a stored object: its name, whether it is served and stored, its schema and its columns.
crd_versions() {
  jq -S '[.spec.versions[] | {name, served, storage, schema, additionalPrinterColumns}]'
}

# What the spec lost or changed: a line for each value of the spec $1 that the spec $2 does not have as it was. The second may
# have more fields, as a field that the new CRD gives a default is added to a stored object when it is read.
spec_changes() {
  jq -n -r --argjson before "$1" --argjson after "$2" '
    def container: type == "object" or type == "array";
    # Every leaf, which paths(scalars) is not: it leaves out false and null. An empty object or list is a leaf too.
    $before | paths((container | not) or length == 0) as $p
    | ($before | getpath($p)) as $was
    | (try ($after | getpath($p[:-1]) | has($p[-1])) catch false) as $there
    | (try ($after | getpath($p)) catch null) as $now
    | select(($there | not) or (if ($was | container) then ($now | type) != ($was | type) else $now != $was end))
    | "  \($p | map(tostring) | join(".")): \($was | tojson) -> \(if $there then ($now | tojson) else "gone" end)"'
}

for tool in curl jq ssh-keygen; do
  command -v "$tool" >/dev/null || fail "$tool is not installed, and this script needs it"
done
install_helm

scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
export KUBECONFIG="$scratch/kubeconfig"
"$KIND" export kubeconfig --name "$CLUSTER" --kubeconfig "$KUBECONFIG"

step "choosing the release to upgrade from"
if [ -z "$FROM_VERSION" ]; then
  FROM_VERSION="$(latest_release)"
  # Not a release that this names itself: it would go stale, and the test would pass against an old one without a word.
  [ -n "$FROM_VERSION" ] || fail "could not read the tags of $PUBLISHED_CHART: set FROM_VERSION to the release to upgrade from"
fi
[[ "$FROM_VERSION" =~ $SEMVER ]] ||
  fail "FROM_VERSION is '$FROM_VERSION', which is not the version of a release: MAJOR.MINOR.PATCH, optionally with -alpha.N, -beta.N or -rc.N, without a leading v"
echo "upgrading from $FROM_VERSION to the checkout"

step "checking that the cluster is fresh"
if "$KUBECTL" get crd "$CRD" >/dev/null 2>&1 || "$KUBECTL" get namespace "$NAMESPACE" >/dev/null 2>&1; then
  fail "the CRD $CRD or the namespace $NAMESPACE is in the cluster already: run this on a fresh cluster"
fi
# From here on, what this makes is taken away again, and nothing else.
trap cleanup EXIT

step "installing the release $FROM_VERSION"
"$HELM" install "$RELEASE" "$PUBLISHED_CHART" --version "$FROM_VERSION" --namespace "$NAMESPACE" --create-namespace \
  --set "$USER_VALUE_SET" --wait --timeout 240s ||
  fail "could not install $PUBLISHED_CHART $FROM_VERSION: is it a published release?"
"$KUBECTL" wait --for=condition=Established "crd/$CRD" --timeout=60s
"$KUBECTL" -n "$NAMESPACE" rollout status deployment/treebind-controller-manager --timeout=120s
operator_before="$(operator_field '{.spec.template.spec.containers[0].image}')"
echo "the release runs the operator image $operator_before"

step "starting the ssh remote and seeding its repository"
"$KUBECTL" create namespace "$APP_NAMESPACE"
hack/dev-ssh.sh "$APP_NAMESPACE" >/dev/null
remote "git init -q --initial-branch=$BRANCH /tmp/seed && cd /tmp/seed &&
  git config user.name dev && git config user.email dev@example.com &&
  echo seed > seed.txt && git add -A && git commit -q -m seed && git push -q $REMOTE_REPOSITORY $BRANCH"

step "applying a Treebind, its claim and a pod that mounts it, and syncing in both directions, and $PULLERS that only pull"
manifest | "$KUBECTL" apply -f -
[ "$PULLERS" -eq 0 ] || pullers_manifest | "$KUBECTL" apply -f -
"$KUBECTL" -n "$APP_NAMESPACE" wait pod/"$APP_POD" --for=condition=Ready --timeout=180s
wait_for 300 "the seeded file in the pod of the application" volume_has seed.txt seed
app sh -c 'echo before-upgrade >/data/pre.txt; mkdir -p /data/dir; echo nested >/data/dir/n.txt'
wait_for 120 "the files of the application on the remote" remote_has dir/n.txt nested
remote_has pre.txt before-upgrade || fail "pre.txt is not on the remote"
remote_commit fromhost.txt from-the-host
wait_for 120 "the file of the remote in the pod of the application" volume_has fromhost.txt from-the-host
# What the release said of the Treebind is shown and not held: it is the release that is upgraded, whose conditions are its own.
echo "the release says: $(conditions)"
wait_for 300 "the $PULLERS Treebinds that only pull, Synced and Ready at the tip of the remote" pullers_at_the_tip
ok "the $PULLERS Treebinds that only pull are Synced at the tip of the remote"

step "recording what the upgrade has to keep"
treebind_uid="$(treebind_field '{.metadata.uid}')"
claim_uid="$("$KUBECTL" -n "$APP_NAMESPACE" get pvc "$CLAIM" -o jsonpath='{.metadata.uid}')"
pod_before="$(sync_pod_field '{.metadata.uid}')"
agent_before="$(sync_pod_field '{.spec.containers[0].image}')"
spec_before="$("$KUBECTL" -n "$APP_NAMESPACE" get treebind "$TREEBIND" -o json | jq -cS .spec)"
tip_before="$(remote_tip)"
crd_before="$("$KUBECTL" get crd "$CRD" -o json | crd_versions)"
declare -A puller_uids puller_pods
for name in $(pullers); do
  puller_uids[$name]="$(field_of "$name" '{.metadata.uid}')"
  puller_pods[$name]="$(pod_field_of "$name" '{.metadata.uid}')"
  [ -n "${puller_uids[$name]}" ] && [ -n "${puller_pods[$name]}" ] || fail "could not record the uids of $name and its sync pod"
done
[ -n "$treebind_uid" ] && [ -n "$claim_uid" ] && [ -n "$pod_before" ] && [ -n "$tip_before" ] ||
  fail "could not record the uids, the sync pod and the tip of the remote"
echo "Treebind $treebind_uid, claim $claim_uid, sync pod $pod_before with $agent_before"
echo "remote tip $tip_before"
echo "spec $spec_before"

step "building the operator and the agent image of the checkout into the cluster"
build_images

step "upgrading to the chart of the checkout with --reuse-values, $MAX_UNAVAILABLE sync pods at a time"
upgraded=$SECONDS
before="$(replacing_now)"
expect "the Treebinds whose sync pod is not ready before the upgrade" 0 "${before%% *}"
sample &
sampler=$!
"$HELM" upgrade "$RELEASE" charts/treebind --namespace "$NAMESPACE" --reuse-values \
  --set "manager.image.repository=${OPERATOR_IMAGE%:*}" --set "manager.image.tag=${OPERATOR_IMAGE##*:}" \
  --set "agent.image.repository=${AGENT_IMAGE%:*}" --set "agent.image.tag=${AGENT_IMAGE##*:}" \
  --set "agent.maxUnavailable=$MAX_UNAVAILABLE" \
  --wait --timeout 240s || fail "helm upgrade of $RELEASE from $FROM_VERSION to the checkout failed"
"$KUBECTL" -n "$NAMESPACE" rollout status deployment/treebind-controller-manager --timeout=120s
expect "the revision of the release" 2 "$("$HELM" status "$RELEASE" -n "$NAMESPACE" -o json | jq -r .version)"
expect "the operator image" "$OPERATOR_IMAGE" "$(operator_field '{.spec.template.spec.containers[0].image}')"
expect "the agent image of the operator" "$AGENT_IMAGE" \
  "$(operator_field '{.spec.template.spec.containers[0].env[?(@.name=="AGENT_IMAGE")].value}')"
expect "the ready replicas of the operator" 2 "$(operator_field '{.status.readyReplicas}')"
expect "the sync pods that the operator replaces at a time" "$MAX_UNAVAILABLE" \
  "$(operator_field '{.spec.template.spec.containers[0].env[?(@.name=="AGENT_MAX_UNAVAILABLE")].value}')"
expect "$USER_VALUE_SET after --reuse-values" "$USER_VALUE_WANT" "$(operator_field '{.spec.template.spec.containers[0].resources.limits.memory}')"
ok "the operator runs the checkout ($operator_before -> $OPERATOR_IMAGE) and the value of the release is kept"

step "the stored objects after the upgrade"
expect "the uid of the Treebind (it was recreated)" "$treebind_uid" "$(treebind_field '{.metadata.uid}')"
expect "the uid of the claim (it was recreated)" "$claim_uid" "$("$KUBECTL" -n "$APP_NAMESPACE" get pvc "$CLAIM" -o jsonpath='{.metadata.uid}')"
spec_after="$("$KUBECTL" -n "$APP_NAMESPACE" get treebind "$TREEBIND" -o json | jq -cS .spec)"
changes="$(spec_changes "$spec_before" "$spec_after")"
[ -z "$changes" ] || fail "the spec of the Treebind lost or changed a field in the upgrade:
$changes"
ok "the Treebind and the claim were not recreated, and the spec has what it had"
if [ "$spec_after" != "$spec_before" ]; then
  echo "the spec gained fields: $spec_after"
fi
crd_after="$("$KUBECTL" get crd "$CRD" -o json | crd_versions)"
crd_checkout="$("$HELM" template "$RELEASE" charts/treebind --namespace "$NAMESPACE" --show-only "templates/crd/$CRD.yaml" |
  "$KUBECTL" create --dry-run=client -o json -f - | crd_versions)"
[ "$crd_after" = "$crd_checkout" ] || fail "the CRD of the cluster is not the CRD of the checkout after the upgrade"
stored="$("$KUBECTL" get crd "$CRD" -o jsonpath='{.status.storedVersions[*]}')"
for version in $stored; do
  [ "$(jq -r --arg v "$version" '.[] | select(.name == $v) | .served' <<<"$crd_after")" = true ] ||
    fail "objects are stored in the version $version of the CRD, which the CRD does not serve any more"
done
if [ "$crd_before" = "$crd_after" ]; then
  ok "the CRD is the CRD of the checkout (it did not change since $FROM_VERSION), and serves what is stored: $stored"
else
  ok "the CRD is the CRD of the checkout (it changed since $FROM_VERSION), and serves what is stored: $stored"
fi

step "waiting for the new sync pod, and for the Treebind to say Synced and Ready"
wait_for "$RESYNC_BOUND" "a new sync pod with $AGENT_IMAGE, and the Treebind Synced and Ready" resynced
# Synced can still be what the old agent reported: that the new one syncs is proven below, within the same bound.
ok "the new sync pod is up $((SECONDS - upgraded))s after the upgrade started: $(conditions)"
pod_after="$(sync_pod_field '{.metadata.uid}')"
ok "the sync pod was replaced ($agent_before -> $(sync_pod_field '{.spec.containers[0].image}'))"
expect "the tip of the remote after the upgrade (the upgrade made a commit)" "$tip_before" "$(remote_tip)"
ok "the upgrade made no commit on the remote"

step "the files after the upgrade"
volume_has seed.txt seed || fail "seed.txt of the volume was lost or changed"
volume_has pre.txt before-upgrade || fail "pre.txt of the volume was lost or changed"
volume_has dir/n.txt nested || fail "dir/n.txt of the volume was lost or changed"
volume_has fromhost.txt from-the-host || fail "fromhost.txt of the volume was lost or changed"
remote_has seed.txt seed || fail "seed.txt of the remote was lost or changed"
remote_has pre.txt before-upgrade || fail "pre.txt of the remote was lost or changed"
remote_has dir/n.txt nested || fail "dir/n.txt of the remote was lost or changed"
remote_has fromhost.txt from-the-host || fail "fromhost.txt of the remote was lost or changed"
ok "the four files are intact on the volume and on the remote"

step "syncing in both directions after the upgrade"
app sh -c 'echo after-upgrade >/data/post.txt'
wait_for 180 "the file that the application wrote after the upgrade on the remote" remote_has post.txt after-upgrade
remote_commit host-after.txt host-after
wait_for 180 "the file that the remote got after the upgrade in the pod of the application" volume_has host-after.txt host-after
ok "a file went from the pod to the remote and a commit came from the remote to the pod"
wait_for "$RESYNC_BOUND" "the status to say that the Treebind is Ready and Synced at the tip of the remote" synced_at_the_tip
resync=$((SECONDS - upgraded))
[ "$resync" -le "$RESYNC_BOUND" ] ||
  fail "the new agent synced and the status named it ${resync}s after the upgrade started, over the bound of ${RESYNC_BOUND}s"
ok "the status names the tip of the remote ${resync}s after the upgrade started (the bound is ${RESYNC_BOUND}s): $(conditions)"
git_log="$(remote_git "log --format=%an:%s refs/heads/$BRANCH" | tr '\n' '|')"
remote_git "merge-base --is-ancestor $tip_before refs/heads/$BRANCH" || fail "the history of the remote before the upgrade is not in its history now"
echo "history of the remote: $git_log"
# One commit of the agent for post.txt and one of the remote for host-after.txt: another one is a commit nobody asked for.
expect "the commits on the remote since the upgrade" 2 "$(remote_git "rev-list --count $tip_before..refs/heads/$BRANCH")"

step "the Treebinds that only pull, and how many sync pods were replaced at a time"
wait_for "$RESYNC_BOUND" "a new sync pod with $AGENT_IMAGE for each Treebind that only pulls, Synced at the tip of the remote" \
  pullers_replaced
replaced=$((SECONDS - upgraded))
for name in $(pullers); do
  expect "the uid of the Treebind $name (it was recreated)" "${puller_uids[$name]}" "$(field_of "$name" '{.metadata.uid}')"
done
ok "the $PULLERS Treebinds that only pull have new sync pods and are Synced at the tip of the remote ${replaced}s after the upgrade started"
stop_sampling
[ -s "$scratch/samples" ] || fail "the sampler of the sync pods wrote nothing"
most="$(awk '$2 > most { most = $2 } END { print most + 0 }' "$scratch/samples")"
echo "the sync pods that were not ready, when it changed ($(wc -l <"$scratch/samples") samples, by the second after the upgrade):"
awk '$2 " " $3 != last { print "  " $0; last = $2 " " $3 }' "$scratch/samples"
[ "$most" -ge 1 ] || fail "the sampler saw no sync pod being replaced, so it did not watch the upgrade"
[ "$most" -le "$MAX_UNAVAILABLE" ] ||
  fail "$most sync pods were being replaced at once, and the operator replaces at most $MAX_UNAVAILABLE at a time"
ok "at most $most sync pods were being replaced at a time (the limit is $MAX_UNAVAILABLE)"
reasons="$("$KUBECTL" -n "$APP_NAMESPACE" get events -o json | jq -r '.items[].reason')"
expect "the Treebinds whose sync pod the operator replaced for the upgrade (events SyncPodReplacementStarted)" \
  "$((PULLERS + 1))" "$(grep -cx SyncPodReplacementStarted <<<"$reasons" || true)"
expect "the replacements that were late (events SyncPodReplacementLate)" 0 "$(grep -cx SyncPodReplacementLate <<<"$reasons" || true)"
ok "the operator says that it replaced each sync pod for the upgrade, and that none was late"

step "the rest of what the upgrade must leave as it was"
expect "the mode of the state directory of the agent" 700 "$(app stat -c %a /data/.treebind)"
expect "the sync pod (it was replaced again)" "$pod_after" "$(sync_pod_field '{.metadata.uid}')"
expect "the restarts of the sync pod" 0 "$(sync_pod_field '{.status.containerStatuses[0].restartCount}')"
for type in Ready Synced; do
  expect "the condition $type" True "$(condition "$type")"
done
ok "the state directory is private, the sync pod is the one that the upgrade made and has not restarted"
restarts="$(operator_restarts)"
[ -n "$restarts" ] || fail "could not read the restarts of the operator"
for count in $restarts; do
  expect "the restarts of a pod of the operator" 0 "$count"
done
errors="$(operator_errors)"
[ -z "$errors" ] || fail "the log of the operator has errors after the upgrade:
$errors"
ok "the log of the operator has no error but a conflict on a status update"
# The warnings of the agent are shown and not held: what is a warning is for the agent to say.
echo "warnings of the agent: $("$KUBECTL" -n "$APP_NAMESPACE" logs "$SYNC_POD" 2>/dev/null | grep -c 'level=WARN' || true)"

step "passed: $FROM_VERSION to the checkout"
