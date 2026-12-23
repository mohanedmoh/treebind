#!/usr/bin/env bash
# Tests hack/published-chart.sh, which says where a published release of the chart is and which release is the newest, with a
# stand-in for curl on the PATH that answers as GHCR does, so that it needs no network. CI runs it on every pull request.
#
# Usage: hack/test-published-chart.sh
#
# The checks are strings that eval runs, so they are in single quotes on purpose, and the variables that they read are set
# in the script's own shell.
# shellcheck disable=SC2016,SC2034
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
export PATH="$work/bin:$PATH" STUB="$work"
# shellcheck source=hack/published-chart.sh
source "$here/published-chart.sh"

# The registry of the stand-in. TOKEN_STATUS and TAGS_STATUS are the HTTP status of the two requests, 200 when unset,
# $STUB/tags has the tags, one on a line, and CURL_FAILS fails every request as a network that is down does.
cat > "$work/bin/curl" << 'EOF'
#!/usr/bin/env bash
fail= output= format= url=
while [ $# -gt 0 ]; do
  case "$1" in
    https://*) url=$1 ;;
    -o) output=$2; shift ;;
    -w) format=$2; shift ;;
    -H | --retry | --max-time) shift ;;
    -*f*) fail=1 ;;
  esac
  shift
done
echo "$url" >> "$STUB/curl.log"
[ -z "${CURL_FAILS:-}" ] || exit 6
case "$url" in
  https://ghcr.io/token\?*)
    status=${TOKEN_STATUS:-200} body='{"token":"anonymous"}'
    [ "$status" = 200 ] || body='{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}'
    ;;
  *) status=${TAGS_STATUS:-200} body="$(jq -R . "$STUB/tags" | jq -sc '{tags: .}')" ;;
esac
if [ -n "$fail" ] && [ "$status" -ge 400 ]; then exit 22; fi
if [ -n "$output" ]; then printf '%s' "$body" > "$output"; else printf '%s' "$body"; fi
printf '%b' "${format//%\{http_code\}/$status}"
EOF
chmod +x "$work/bin/curl"

failures=0
check() { # check <name> <command that must succeed>
  if ! eval "$2"; then
    echo "FAIL: $1" >&2
    failures=$((failures + 1))
  else
    echo "ok: $1"
  fi
}
tags() { printf '%s\n' "$@" > "$work/tags"; : > "$work/curl.log"; }
latest() { latest_release 2> "$work/stderr"; }

old=oci://ghcr.io/mohanedmoh/charts/treebind
new=oci://ghcr.io/treebind/charts/treebind
for version in 0.0.1-alpha.3 0.0.1-alpha.8 0.1.0-alpha.1 0.1.0-beta.1; do
  check "$version is at the address of the old owner" '[ "$(published_chart "$version")" = "$old" ]'
done
for version in 0.1.0-beta.2 0.1.0-beta.10 0.1.0-rc.1 0.1.0 0.1.1-alpha.1 1.0.0; do
  check "$version is at the address of the new owner" '[ "$(published_chart "$version")" = "$new" ]'
done

tags
check "while the new address has no chart, the newest release is the last one of the old owner" \
  '[ "$(TOKEN_STATUS=403 latest)" = 0.1.0-beta.1 ]'
check "it says so" 'grep -q "nothing is published at ghcr.io/treebind/charts/treebind yet" "$work/stderr"'

tags 0.1.0-beta.2 0.1.0-beta.10 0.1.0-beta.9 sha256-0123456789.sig artifacthub.io
check "the newest release is the newest version of the new address" '[ "$(latest)" = 0.1.0-beta.10 ]'
check "which is asked about that address" \
  'grep -qx "https://ghcr.io/token?scope=repository:treebind/charts/treebind:pull" "$work/curl.log" &&
   grep -q "^https://ghcr.io/v2/treebind/charts/treebind/tags/list" "$work/curl.log"'
tags 0.1.0-rc.1 0.1.0
check "a release comes after its release candidates" '[ "$(latest)" = 0.1.0 ]'

# A registry that cannot be read is not a registry with nothing in it: the old release would be tested without a word.
tags 0.1.0-beta.2
check "a network that is down gives no release" '[ -z "$(CURL_FAILS=1 latest)" ]'
check "a token request that fails gives no release" '[ -z "$(TOKEN_STATUS=500 latest)" ]'
check "a list of tags that fails gives no release" '[ -z "$(TAGS_STATUS=404 latest)" ]'
tags sha256-0123456789.sig
check "an address with no version among its tags gives no release" '[ -z "$(latest)" ]'

[ "$failures" -eq 0 ] || { echo "$failures failed" >&2; exit 1; }
