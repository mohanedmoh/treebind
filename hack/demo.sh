#!/usr/bin/env bash
# Records docs/images/demo.gif and docs/images/demo.mp4 from a known state.
#
# It runs the tested blocks of docs/quickstart.md (steps 1 to 5) on a kind cluster of
# its own, named treebind-demo, with short sync intervals, and then runs VHS on
# docs/demo.tape. Because it reads the commands from the quickstart, the recording
# cannot drift from the page.
#
#   hack/demo.sh                   reuse the cluster if it exists; every take starts clean
#   FRESH_CLUSTER=1 hack/demo.sh   delete and make the cluster first (slow: every image is pulled again)
#   KEEP_CLUSTER=0 hack/demo.sh    delete the cluster when done (the default keeps it, so the next take is fast)
#
# It switches your kubectl context to kind-treebind-demo. It needs docker, kind,
# kubectl, helm, ssh-keygen and vhs; gifsicle is optional and makes the GIF smaller.

set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

cluster=treebind-demo
quickstart=docs/quickstart.md

for tool in docker kind kubectl helm ssh-keygen vhs; do
  command -v "$tool" >/dev/null || { echo "demo.sh: $tool is not installed" >&2; exit 1; }
done

docker info >/dev/null 2>&1 || { echo "demo.sh: Docker is not running; start Docker Desktop and run this again" >&2; exit 1; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Print the shell block that follows "<!-- tested: NAME -->" in the quickstart.
block() {
  awk -v marker="<!-- tested: $1 -->" '
    $0 == marker { want = 1; next }
    want && /^```sh/ { inside = 1; next }
    inside && /^```/ { exit }
    inside { print }
  ' "$root/$quickstart"
}

# Run one block of the quickstart from the scratch directory, which holds the keys.
run() {
  local name="$1"
  block "$name" > "$work/$name.sh"
  [ -s "$work/$name.sh" ] || { echo "demo.sh: no block '$name' in $quickstart" >&2; exit 1; }
  echo "==> quickstart: $name"
  ( cd "$work" && bash -euo pipefail "$work/$name.sh" )
}

if [ "${FRESH_CLUSTER:-0}" = 1 ]; then
  kind delete cluster --name "$cluster"
fi
if ! kind get clusters 2>/dev/null | grep -qx "$cluster"; then
  kind create cluster --name "$cluster"
fi
kubectl config use-context "kind-$cluster" >/dev/null

# The chart needs Kubernetes 1.35 or later; an old kind makes an older cluster.
minor="$(kubectl get --raw /version | sed -n 's/.*"minor": *"\([0-9]*\).*/\1/p')"
if [ "${minor:-0}" -lt 35 ]; then
  echo "demo.sh: the cluster runs Kubernetes 1.${minor:-?}, and the chart needs 1.35 or later." >&2
  echo "demo.sh: upgrade kind (brew upgrade kind), then run FRESH_CLUSTER=1 hack/demo.sh" >&2
  exit 1
fi

echo "==> clean state"
kubectl delete namespace demo git-server --ignore-not-found --wait=true --timeout=3m
if ! helm status treebind --namespace treebind-system >/dev/null 2>&1; then
  run install
fi

run make-the-key
run start-the-git-server
run read-the-host-key
run make-the-repository
run give-the-namespace-the-key

# The manifest of the quickstart, with shorter intervals so that nobody waits on screen.
echo "==> quickstart: apply-the-manifest (interval 2s, settleTime 1s)"
block apply-the-manifest \
  | sed -e 's/interval: 10s/interval: 2s/' -e 's/settleTime: 2s/settleTime: 1s/' \
  > "$work/apply-the-manifest.sh"
grep -q 'interval: 2s' "$work/apply-the-manifest.sh" \
  || { echo "demo.sh: the manifest of the quickstart changed; update the sed lines of this script" >&2; exit 1; }
( cd "$work" && bash -euo pipefail "$work/apply-the-manifest.sh" )

run wait-until-ready

echo "==> recording"
vhs docs/demo.tape

if command -v gifsicle >/dev/null; then
  gifsicle -O3 --lossy=80 -o docs/images/demo.gif docs/images/demo.gif
else
  echo "demo.sh: gifsicle is not installed, so the GIF is not optimised"
fi
ls -lh docs/images/demo.gif docs/images/demo.mp4

if [ "${KEEP_CLUSTER:-1}" = 0 ]; then
  kind delete cluster --name "$cluster"
fi
echo "Done. Look at docs/images/demo.gif; if a step shows an empty result, run the script again."
