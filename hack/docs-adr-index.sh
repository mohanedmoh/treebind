#!/usr/bin/env bash
# Writes docs/adr/index.md, the list of the decision records for the documentation site, newest first.
#
# Usage: hack/docs-adr-index.sh
#
# The records are the files docs/adr/NNNN-*.md. The directory has no index of its own, because GitHub lists it, and a
# list kept by hand would be one more line for every pull request that adds a record. The site needs a page to show,
# so this script makes it from the records on each build. The page is not committed (.gitignore).
set -euo pipefail

cd "$(dirname "$0")/.."
out=docs/adr/index.md

{
  echo '# Decisions'
  echo
  echo 'A question that shapes the API, the architecture or the security model ends in a short record. Records are'
  echo 'numbered in the order they are accepted and are not rewritten afterwards: a later decision that changes an earlier'
  echo 'one gets its own record and says which it supersedes.'
  echo
  echo 'The newest are first.'
  echo
  while IFS= read -r f; do
    title="$(sed -n '1s/^# //p' "$f")"
    status="$(sed -n 's/^- Status: //p' "$f" | head -n 1)"
    date="$(sed -n 's/^- Date: //p' "$f" | head -n 1)"
    echo "- [${title}]($(basename "$f")), ${status:-no status}, ${date:-no date}"
  done < <(printf '%s\n' docs/adr/[0-9][0-9][0-9][0-9]-*.md | sort -r)
} >"$out"

echo "wrote $out with $(grep -c '^- \[' "$out") records"
