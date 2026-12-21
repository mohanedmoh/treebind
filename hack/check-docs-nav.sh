#!/usr/bin/env bash
# Checks that every page of docs/ is in the navigation of the documentation site (mkdocs.yml), and that every page in
# the navigation is there. The decision records (docs/adr/) are left out: hack/docs-adr-index.sh lists them.
#
# Usage: hack/check-docs-nav.sh
set -euo pipefail

cd "$(dirname "$0")/.."

fail=0
pages="$(cd docs && find . -name '*.md' -not -path './adr/*' | sed 's#^\./##' | sort)"

for page in $pages; do
  if ! grep -qE ":[[:space:]]+${page}[[:space:]]*$" mkdocs.yml; then
    echo "docs/${page} is not in the nav of mkdocs.yml"
    fail=1
  fi
done

# A page that the nav names and that is not there is a broken link on the site.
for page in $(grep -oE ':[[:space:]]+[A-Za-z0-9_./-]+\.md[[:space:]]*$' mkdocs.yml | sed -E 's/^:[[:space:]]+//; s/[[:space:]]+$//'); do
  case "$page" in
    adr/index.md) continue ;; # made by hack/docs-adr-index.sh
  esac
  if [ ! -f "docs/${page}" ]; then
    echo "mkdocs.yml names docs/${page}, and the file is not there"
    fail=1
  fi
done

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "every page of docs/ is in the nav"
