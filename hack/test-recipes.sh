#!/usr/bin/env bash
# Runs the recipes (docs/recipes/), each of which sets up Treebind with an application that people run, on a kind cluster as a reader
# does, by copying their commands. The pages are written, and their blocks run and held, as hack/test-quickstart.sh says, and the
# functions are the ones of hack/pages.sh. A recipe is apart from the worked examples because its images are the ones of the
# application: the quickstart, which every change of the code runs, does not wait for them.
#
# A recipe starts where the quickstart has a Git server and the namespace demo with its key, so these steps of the quickstart come
# first. It ends with a clean-up of its own, so that the next one finds what it did.
#
# The volumes that the pages claim belong to root (volumes_of_root), as on most clouds. With VOLUMES=kind they are the ones of a kind
# cluster as a reader makes it, which every user may write to and which have no fsGroup.
#
# Usage: hack/test-recipes.sh [recipe...]      (make test-recipes RECIPES=... makes the cluster, runs this and deletes it)
#
# A recipe is named as its page is, without .md; with none, every recipe is run. The cluster has to be fresh. The environment is the
# one of hack/pages.sh.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

# shellcheck source=hack/pages.sh
source "$root/hack/pages.sh"

VOLUMES="${VOLUMES:-root}"
case "$VOLUMES" in
  root | kind) ;;
  *) fail "VOLUMES is '$VOLUMES': set it to root, the default, or to kind for the volumes that kind gives" ;;
esac
PAGE_NAMESPACES+=(volume-of-root)

# volumes_of_root makes the storage class of kind give volumes as those of most cloud disks are: the directory of a new volume belongs
# to root, nobody else may write to it, and the kubelet gives it to the group of a pod that has an fsGroup. As kind sets it up, every
# user may write to a new volume, so a page that forgets an fsGroup, or an application whose files the agent cannot replace, would pass
# here and fail on a cloud. The two pods at the end show that the volumes are so: the same user may write with an fsGroup only.
#
# A volume of the type local is not quite a cloud disk: the kubelet sets the group when the first pod of a node mounts it, and not again
# for a second one, so two pods with different groups pass or fail by the order they start in.
volumes_of_root() {
  local namespace=local-path-storage config
  step "giving new volumes to root"
  config="$("$KUBECTL" -n "$namespace" get configmap local-path-config -o json | perl -pe 's/mkdir -m 0777/mkdir -m 0755/')"
  grep -q 'mkdir -m 0755' <<<"$config" || fail "the provisioner of kind makes its volumes in another way than this script knows"
  "$KUBECTL" replace -f - <<<"$config"
  "$KUBECTL" annotate storageclass standard defaultVolumeType=local
  "$KUBECTL" -n "$namespace" rollout restart deployment/local-path-provisioner
  "$KUBECTL" -n "$namespace" rollout status deployment/local-path-provisioner --timeout=120s

  "$KUBECTL" create namespace volume-of-root
  writes_to_a_new_volume without-a-group '' && fail "a user who is not root may write to a new volume without an fsGroup"
  writes_to_a_new_volume with-a-group 'fsGroup: 1000,' || fail "a pod with an fsGroup may not write to a new volume"
  "$KUBECTL" delete namespace volume-of-root --timeout=120s
}

# writes_to_a_new_volume NAME SETTING runs a pod as the user 1000, with the SETTING in its security context, that writes a file to a new
# claim. It passes when the pod did, and fails when the pod was not allowed to.
writes_to_a_new_volume() {
  local name="$1" setting="$2" phase deadline=$((SECONDS + 120))
  "$KUBECTL" -n volume-of-root apply -f - <<EOF || fail "the pod $name could not be made"
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: $name}
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests: {storage: 10Mi}
---
apiVersion: v1
kind: Pod
metadata: {name: $name}
spec:
  restartPolicy: Never
  securityContext: {$setting runAsUser: 1000, runAsGroup: 1000}
  containers:
  - name: write
    image: busybox:1.38
    command: [sh, -c, 'ls -ldn /data; touch /data/file']
    volumeMounts:
    - {name: data, mountPath: /data}
  volumes:
  - name: data
    persistentVolumeClaim: {claimName: $name}
EOF
  while true; do
    phase="$("$KUBECTL" -n volume-of-root get pod "$name" -o jsonpath='{.status.phase}')"
    case "$phase" in Succeeded | Failed) break ;; esac
    [ "$SECONDS" -lt "$deadline" ] || fail "the pod $name did not end"
    sleep 1
  done
  "$KUBECTL" -n volume-of-root logs "$name"
  [ "$phase" = Succeeded ]
}

# answered_without_the_policy PAGE NAME APP ANSWER runs the block, which shows that the policy of the page stops a request, again with
# a policy that lets every pod reach APP, and wants the ANSWER. Without this, a wrong name in the block would pass for the policy.
answered_without_the_policy() {
  local page="$1" name="$2" app="$3" answer="$4" deadline=$((SECONDS + 30)) text
  text="$(block "$page" "$name")"
  step "$page: $name, with a policy that lets every pod in"
  "$KUBECTL" -n demo apply -f - <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: $app-everyone}
spec:
  podSelector:
    matchLabels: {app: $app}
  policyTypes: [Ingress]
  ingress: [{}]
EOF
  until (cd "$work" && PATH="$shim:$PATH" bash -euo pipefail -c "$text") 2>&1 | tee "$scratch/last" | grep -qxF "$answer"; do
    [ "$SECONDS" -lt "$deadline" ] || { cat "$scratch/last"; fail "the block $name of $page is not answered with '$answer' without the policy either"; }
    sleep 2
  done
  echo "$answer"
  "$KUBECTL" -n demo delete networkpolicy "$app-everyone"
}

# Rules of Prometheus that Git deploys: the call after a pull, a rule that is broken, and who may reach the port.
recipe_prometheus_rules() {
  local page="$1"
  run "$page" make-the-repository
  run "$page" apply-the-manifest
  run "$page" wait-until-ready
  run "$page" see-the-rules the-first-rule
  run "$page" push-a-rule
  run_until "$CHANGE_BOUND" "$page" see-the-rules both-rules
  run "$page" push-a-broken-rule
  run "$page" read-the-condition the-condition
  run "$page" see-the-rules both-rules
  run "$page" read-the-log the-line-of-prometheus
  run "$page" mend-the-rule
  run_until "$CHANGE_BOUND" "$page" see-the-rules the-rules-after
  run "$page" wait-until-told
  run "$page" ask-from-elsewhere no-answer
  answered_without_the_policy "$page" ask-from-elsewhere prometheus "Prometheus Server is Healthy."
  run "$page" clean-up
}

# Flows of Node-RED that people deploy in its editor and push to the branch: both ways, and the credentials that stay on the volume.
recipe_node_red() {
  local page="$1"
  run "$page" make-the-repository
  run "$page" make-the-secrets
  run "$page" apply-the-manifest
  run "$page" wait-until-ready
  run "$page" say-hello from-git
  run "$page" deploy-in-the-editor
  run_until "$CHANGE_BOUND" "$page" see-the-commit the-commit
  run "$page" push-a-change
  run_until "$CHANGE_BOUND" "$page" say-hello from-git-again
  run "$page" ask-for-the-credential the-credential
  run "$page" clean-up
}

# The YAML files of a Home Assistant that has them already: they fill an empty repository, and then both ways. Home Assistant runs as root
# and the agent does not, so each has to be able to replace what the other wrote.
recipe_home_assistant() {
  local page="$1"
  run "$page" start-home-assistant
  run "$page" make-the-token
  run "$page" make-the-repository
  run "$page" apply-the-treebind
  run_until "$CHANGE_BOUND" "$page" see-the-files the-first-files
  run "$page" make-an-automation
  run_until "$CHANGE_BOUND" "$page" see-the-automation the-automation
  run "$page" push-a-change
  run_until "$CHANGE_BOUND" "$page" ask-for-the-automation the-new-name
  run "$page" push-a-broken-file
  run "$page" read-the-condition
  run "$page" read-the-answer the-answer
  run "$page" ask-for-the-automation the-new-name
  run "$page" mend-the-file
  run "$page" clean-up
}

# Workflows of n8n, which it keeps in a database, through the bridge: both ways, and a draft that is in the way of a push.
recipe_n8n() {
  local page="$1" commits
  bridge_of_the_checkout "$page"
  run "$page" make-the-repository
  run "$page" make-the-secrets
  run "$page" start-n8n
  run "$page" make-the-key
  run "$page" apply-the-treebind
  run "$page" wait-until-ready
  run_until "$CHANGE_BOUND" "$page" say-hello from-git
  run "$page" publish-in-the-editor
  run_until "$CHANGE_BOUND" "$page" see-the-commit the-commit
  run "$page" push-a-change
  run_until "$CHANGE_BOUND" "$page" say-hello from-git-again
  run "$page" save-a-draft
  run "$page" push-against-the-draft
  run "$page" ask-the-bridge the-conflict
  run "$page" say-hello from-git-again
  run "$page" take-the-version-of-git the-choice
  run_until "$CHANGE_BOUND" "$page" say-hello from-the-review
  has_no_secret

  step "nothing goes on: the four commits of the page, and none more in two intervals of the bridge"
  sleep 70
  commits="$(commits_of workflows)"
  [ "$commits" = 4 ] || fail "the branch has $commits commits"
  run "$page" clean-up
}

# has_no_secret looks for what must not be in the history of the workflows: the values of the two Secrets of the recipe, and the address of the owner.
has_no_secret() {
  local values value
  step "looking for a secret in the history of the workflows"
  "$KUBECTL" -n git-server exec deploy/git-server -- su git -c 'git -C /srv/git/workflows.git log -p --all' >"$scratch/history"
  grep -q '"value": "Hello from a review"' "$scratch/history" || fail "the history of the workflows cannot be read"
  values="$("$KUBECTL" -n demo get secret n8n n8n-api-key -o go-template='{{range .items}}{{range .data}}{{.}}{{"\n"}}{{end}}{{end}}')"
  [ "$(grep -c . <<<"$values")" = 4 ] || fail "the two Secrets of the recipe do not have four values"
  while read -r value; do
    value="$(base64 -d <<<"$value")"
    ! grep -qF -- "$value" "$scratch/history" || fail "a secret of the recipe is in the history of the workflows"
  done <<<"$values"
  ! grep -qF 'owner@example.org' "$scratch/history" || fail "the address of the owner is in the history of the workflows"
  echo "none"
}

# Two clusters whose files agree through one branch, and stop when they do. The second cluster is made here, with the node image of the
# first, and gets the operator with the step of the quickstart. finish deletes it, whatever happens.
recipe_two_clusters() {
  local page="$1" image commits
  image="$("${KIND_EXPERIMENTAL_PROVIDER:-docker}" inspect "$CLUSTER-control-plane" --format '{{.Config.Image}}')"
  step "making the second cluster"
  west="$CLUSTER-west"
  "$KIND" create cluster --name "$west" --image "$image" --wait 180s
  "$KUBECTL" config rename-context "kind-$west" west
  "$KUBECTL" config rename-context "kind-$CLUSTER" east
  "$KUBECTL" config use-context west
  [ "$VOLUMES" = kind ] || volumes_of_root
  load_images "$west"
  run "$QUICKSTART" install
  check_images
  "$KUBECTL" config use-context east

  run "$page" give-the-key
  run "$page" open-the-git-server
  run "$page" make-the-repository
  run "$page" apply-the-manifest
  run "$page" wait-until-ready
  run "$page" write-in-both
  run_until "$CHANGE_BOUND" "$page" read-in-both both-files
  run "$page" change-the-same-file
  run_until "$CHANGE_BOUND" "$page" compare-the-file they-agree
  run "$page" see-the-history the-authors

  step "nothing goes on: no commit in three intervals"
  commits="$(commits_of shared)"
  sleep 30
  [ "$(commits_of shared)" = "$commits" ] || fail "the clusters go on: $commits commits, and $(commits_of shared) after three intervals"
  echo "$commits commits, before and after"
  run "$page" clean-up
}

# commits_of REPOSITORY prints how many commits the branch main of a repository of the Git server has.
commits_of() {
  "$KUBECTL" -n git-server exec deploy/git-server -- su git -c "git -C /srv/git/$1.git rev-list --count main"
}

# The cluster that a recipe made beside the one of the script.
west=
finish() {
  local status=$?
  set +e
  if [ -n "$west" ]; then
    if [ "$status" -ne 0 ]; then
      "$KUBECTL" --context west -n demo describe treebind
      "$KUBECTL" --context west -n demo logs -l app.kubernetes.io/component=sync-agent --prefix --tail=60
    fi
    "$KUBECTL" config use-context east || "$KUBECTL" config use-context "kind-$CLUSTER"
    "$KIND" delete cluster --name "$west"
  fi
  (exit "$status")
  cleanup
}

all=()
for page in docs/recipes/*.md; do
  all+=("$(basename "$page" .md)")
done
recipes=("$@")
[ "${#recipes[@]}" -gt 0 ] || recipes=("${all[@]}")
pages=()
for recipe in "${recipes[@]}"; do
  [ -f "docs/recipes/$recipe.md" ] || fail "there is no recipe '$recipe': the recipes are ${all[*]}"
  declare -F "recipe_${recipe//-/_}" >/dev/null || fail "docs/recipes/$recipe.md has no function recipe_${recipe//-/_} here: run every recipe"
  pages+=("docs/recipes/$recipe.md")
done

fresh_cluster
trap finish EXIT
[ "$VOLUMES" = kind ] || volumes_of_root
run "$QUICKSTART" install
check_images
run "$QUICKSTART" make-the-key
run "$QUICKSTART" start-the-git-server
run "$QUICKSTART" read-the-host-key
run "$QUICKSTART" give-the-namespace-the-key

for recipe in "${recipes[@]}"; do
  "recipe_${recipe//-/_}" "docs/recipes/$recipe.md"
done

run "$QUICKSTART" clean-up
clean_cluster

step "checking that every block of the pages was run"
check_coverage "${pages[@]}"

step "passed"
