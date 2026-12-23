#!/usr/bin/env bash
# Runs the quickstart (docs/quickstart.md) and the worked examples (docs/examples/) on a kind cluster as a reader does, by
# copying their commands, so that the pages cannot say what does not work.
#
# Each command of those pages is in a fenced sh block that follows a line <!-- tested: name -->. This script takes the
# blocks out of the pages and runs each, as it is written, in a bash of its own, all in one working directory and in the
# order of the pages, and checks in between what the page says that the reader sees. A block that shows what a command
# prints follows a line <!-- output: name -->, and is held to what the command printed, with commit ids, times and ages left
# out and runs of spaces taken as one; a line "..." in it stands for lines that the page leaves out. A block that a reader
# runs until it shows a change is run here until it does. Every sh block of the pages has to be marked tested or
# <!-- not tested: why -->, and every block and output that is marked has to be run and held here, so that a command that is
# added to a page is tested or says why it is not.
#
# The pages install the published chart, whose images are the ones of a release, and a pull request is not a release. So
# by default this builds the operator and the agent image from the checkout with ko into the nodes of the cluster, as
# hack/test-chart.sh does, and puts first on the PATH of the blocks a helm that runs the pinned Helm with the same arguments,
# except in `helm install` and `helm upgrade`: there the published chart has to be oci://ghcr.io/mohanedmoh/charts/treebind
# with the version of the page (hack/quickstart-version.sh), and is replaced by charts/treebind, with --set for the two
# images. Nothing else of any command changes. With RELEASED=1 there is no build and no such helm: the blocks run exactly as
# the pages say, against the published chart and images, which is how a release is checked (docs/releasing.md).
#
# Usage: hack/test-quickstart.sh      (make test-quickstart makes the cluster, runs this and deletes it)
#
# The cluster has to be fresh: no Treebind CRD and none of the namespaces that the pages make. The blocks that make and
# delete a kind cluster are not run, because the cluster is made before. Environment:
#   KIND_CLUSTER  the kind cluster, treebind-test-e2e when unset
#   KIND, KO, KUBECTL  the programs, `kind`, bin/ko and `kubectl` when unset
#   HELM, HELM_DIR     as for hack/pinned-helm.sh
#   RELEASED      1 to run the pages against the published release, as above
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

# shellcheck source=hack/pages.sh
source "$root/hack/pages.sh"

DASHBOARDS=docs/examples/dashboards-edited-in-the-application.md
SITE=docs/examples/a-static-site-served-by-nginx.md
MONOREPO=docs/examples/one-directory-of-a-monorepo.md
EXAMPLES=("$DASHBOARDS" "$SITE" "$MONOREPO")

fresh_cluster

# The quickstart: the operator, the Git server, the one manifest, a file from the application on the branch, a commit from
# Git in the application, and the status after each.
run "$QUICKSTART" install
check_images
run "$QUICKSTART" make-the-key
run "$QUICKSTART" start-the-git-server
run "$QUICKSTART" read-the-host-key
grep -qE '^git-server\.git-server\.svc\.cluster\.local ssh-ed25519 [A-Za-z0-9+/=]+$' "$work/known_hosts" ||
  fail "known_hosts is not one ed25519 key of the Git server: $(cat "$work/known_hosts")"
run "$QUICKSTART" make-the-repository
run "$QUICKSTART" give-the-namespace-the-key
run "$QUICKSTART" apply-the-manifest
run "$QUICKSTART" wait-until-ready the-file-of-the-repository
run "$QUICKSTART" write-in-the-pod
run_until "$CHANGE_BOUND" "$QUICKSTART" see-the-commit the-commit-of-the-agent
run "$QUICKSTART" read-the-status the-status
pushed="$("$KUBECTL" -n demo get treebind quickstart -o jsonpath='{.status.lastSyncedCommit}')"
run "$QUICKSTART" push-from-git
run_until "$CHANGE_BOUND" "$QUICKSTART" see-the-file-in-the-pod the-file-from-git
run "$QUICKSTART" read-the-status the-status
[ "$("$KUBECTL" -n demo get treebind quickstart -o jsonpath='{.status.lastSyncedCommit}')" != "$pushed" ] ||
  fail "the status names the commit of the agent after the commit from Git was pulled"

# Dashboards that people edit in the application: the author and the message of the Treebind, a file that is not
# included, and a conflict that followLocal resolves.
run "$DASHBOARDS" make-the-repository
run "$DASHBOARDS" apply-the-manifest
run "$DASHBOARDS" wait-until-ready the-dashboard
run "$DASHBOARDS" save-a-dashboard
run_until "$CHANGE_BOUND" "$DASHBOARDS" see-the-commit the-commit-of-the-application
run "$DASHBOARDS" change-it-on-both-sides
run "$DASHBOARDS" wait-for-the-resolution
run "$DASHBOARDS" see-the-resolution the-resolution
run "$DASHBOARDS" read-the-conflict the-conflict-condition
run "$DASHBOARDS" clean-up

# A static site that Git deploys and nginx serves: a pull, and nothing committed.
run "$SITE" make-the-repository
run "$SITE" apply-the-manifest
run "$SITE" wait-until-ready version-1
run "$SITE" push-version-2
run_until "$CHANGE_BOUND" "$SITE" see-version-2 version-2
run "$SITE" see-the-branch the-branch
run "$SITE" read-the-status the-treebind
run "$SITE" clean-up

# One directory of a monorepo: the files of the directory only, a commit of the directory only, a file that is excluded.
run "$MONOREPO" make-the-repository
run "$MONOREPO" apply-the-manifest
run "$MONOREPO" wait-until-ready the-directory
run "$MONOREPO" change-the-configuration
run_until "$CHANGE_BOUND" "$MONOREPO" see-the-commit the-commit-of-the-application
run "$MONOREPO" push-from-git
run_until "$CHANGE_BOUND" "$MONOREPO" see-the-settings the-new-settings
run "$MONOREPO" clean-up

# The clean-up of the quickstart takes away everything that the pages made.
run "$QUICKSTART" clean-up
clean_cluster

step "checking that every block of the pages was run"
pages="$(find docs/examples -name '*.md' | sort)"
[ "$pages" = "$(printf '%s\n' "${EXAMPLES[@]}" | sort)" ] ||
  fail "docs/examples has the pages '$pages', and this script runs '${EXAMPLES[*]}': run every example here"
check_coverage "$QUICKSTART" "${EXAMPLES[@]}"

step "passed"
