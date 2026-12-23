#!/usr/bin/env bash
# Runs the recipes (docs/recipes/), each of which sets up Treebind with an application that people run, on a kind cluster as a reader
# does, by copying their commands. The pages are written, and their blocks run and held, as hack/test-quickstart.sh says, and the
# functions are the ones of hack/pages.sh. A recipe is apart from the worked examples because its images are the ones of the
# application: the quickstart, which every change of the code runs, does not wait for them.
#
# A recipe starts where the quickstart has a Git server and the namespace demo with its key, so these steps of the quickstart come
# first. It ends with a clean-up of its own, so that the next one finds what it did.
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
