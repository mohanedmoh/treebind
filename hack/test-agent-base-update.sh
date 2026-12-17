#!/usr/bin/env bash
# Tests hack/agent-base-update.sh and hack/agent-base-issue.sh with stand-ins for docker, cosign and gh on the PATH, so
# that it needs neither a network nor a token. CI runs it on every pull request.
#
# Usage: hack/test-agent-base-update.sh
#
# The checks are strings that eval runs, so they are in single quotes on purpose, and the variables that they read are set
# in the script's own shell.
# shellcheck disable=SC2016,SC2034
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
export PATH="$work/bin:$PATH" RETRY_DELAY=0 STUB="$work" REPO=example/treebind

old="sha256:$(printf 'a%.0s' {1..64})"
new="sha256:$(printf 'b%.0s' {1..64})"
export OLD="$old" NEW="$new"
repository="cgr.dev/chainguard/git"

cat > "$work/bin/docker" << 'EOF'
#!/usr/bin/env bash
# buildx imagetools inspect <ref>: the digest of the newest image. create <ref>: a container named after the image.
# cp <container>:<path> -: the package database of that image as a tar stream.
echo "$*" >> "$STUB/docker.log"
case "$1" in
  buildx) printf 'Name:      %s\nMediaType: application/vnd.oci.image.index.v1+json\nDigest:    %s\n' "$4" "$LATEST" ;;
  create) case "${*: -1}" in *"$OLD") echo old ;; *) echo new ;; esac ;;
  cp) tar -c -C "$STUB" --transform "s/^$(basename "${2%%:*}")\.installed$/installed/" "$(basename "${2%%:*}").installed" ;;
  rm) ;;
esac
EOF
cat > "$work/bin/cosign" << 'EOF'
#!/usr/bin/env bash
[ "${COSIGN_FAILS:-}" ] && { echo "no matching signatures" >&2; exit 1; }
exit 0
EOF
cat > "$work/bin/gh" << 'EOF'
#!/usr/bin/env bash
echo "$*" >> "$STUB/gh.log"
case "$2" in
  list) printf '%s' "${OPEN:-}" ;;
  view) cat "$STUB/open-body.md" ;;
esac
EOF
chmod +x "$work"/bin/*

# database <old|new> <package> <version>...: the package database of an image.
database() {
  local file="$work/$1.installed"
  shift
  : > "$file"
  while [ "$#" -gt 0 ]; do
    printf 'P:%s\nV:%s\n\n' "$1" "$2" >> "$file"
    shift 2
  done
}

config="$work/ko.yaml"
printf 'baseImageOverrides:\n  github.com/mohanedmoh/treebind/cmd/agent: %s@%s\n' "$repository" "$old" > "$config"
export KO_CONFIG="$config"

failures=0
check() { # check <name> <command that must succeed>
  if ! eval "$2"; then
    echo "FAIL: $1" >&2
    failures=$((failures + 1))
  else
    echo "ok: $1"
  fi
}
update() { LATEST="$1" "$here/agent-base-update.sh" 2> "$work/stderr"; }

database old git 2.56.1-r0 openssh-client 10.6_p2-r0 zlib 1.3-r0
database new git 2.56.1-r0 openssh-client 10.6_p2-r0 zlib 1.4-r0
check "a digest that is the pin says nothing and pulls nothing" '[ -z "$(update "$old")" ] && ! grep -q "^create" "$work/docker.log"'
check "a newer digest with the same git and openssh-client says nothing" '[ -z "$(update "$new")" ] && grep -q "same git" "$work/stderr"'

database new git 2.56.1-r3 openssh-client 10.6_p2-r0 zlib 1.4-r0
report="$(update "$new")"
check "a newer git is reported with both versions" 'grep -qF "| \`git\` | \`2.56.1-r0\` | \`2.56.1-r3\` |" <<< "$report"'
check "the report names both digests" 'grep -qF "@$old" <<< "$report" && grep -qF "@$new" <<< "$report"'
check "openssh-client is not in the table when it did not change" '! grep -qF "| \`openssh-client\` |" <<< "$report"'
check "the report says MIN_GIT, as check-agent-image.sh has it" 'grep -qF "is \`$(sed -n "s/^min_git=\"\${MIN_GIT:-\(.*\)}\"\$/\1/p" "$here/check-agent-image.sh")\`" <<< "$report"'
check "the report says that the signature verified" 'grep -qF "Chainguard signed the new digest." <<< "$report"'
check "the details list the package that only changed there" 'grep -qF "| \`zlib\` | \`1.3-r0\` | \`1.4-r0\` |" <<< "$report"'

database new git 2.56.1-r0 openssh-client 10.7_p1-r0 zlib 1.4-r0
check "a newer openssh-client is reported" 'update "$new" | grep -qF "| \`openssh-client\` | \`10.6_p2-r0\` | \`10.7_p1-r0\` |"'

database new git 2.57.0-r0 openssh-client 10.7_p1-r0
report="$(update "$new")"
check "both are named in the first sentence" 'sed -n 1p <<< "$report" | grep -qF "\`git\` and \`openssh-client\`"'
check "a package that the newest image lacks is not an error" 'update "$new" > /dev/null'

database old git 2.56.1-r0 openssh-client 10.6_p2-r0 gpg 2.4.9-r0 libgcrypt 1.12.4-r3
database new git 2.56.1-r0 openssh-client 10.6_p2-r0 gpg 2.4.10-r0 libgcrypt 1.12.4-r3
check "a newer gpg is reported" 'update "$new" | grep -qF "| \`gpg\` | \`2.4.9-r0\` | \`2.4.10-r0\` |"'
database new git 2.56.1-r0 openssh-client 10.6_p2-r0 gpg 2.4.9-r0 libgcrypt 1.12.5-r0
check "a newer libgcrypt, which does the cryptography of gpg, is reported" 'update "$new" | grep -qF "| \`libgcrypt\` | \`1.12.4-r3\` | \`1.12.5-r0\` |"'
check "the report is closed by all the packages that are watched" 'update "$new" | grep -qF "has the newest \`git\`, \`openssh-client\`, \`gpg\` and \`libgcrypt\`."'

check "a signature that does not verify is said in the report" 'COSIGN_FAILS=1 update "$new" | grep -qF "did not verify"'

printf 'baseImageOverrides:\n  github.com/mohanedmoh/treebind/cmd/agent: gcr.io/distroless/static:nonroot\n' > "$work/other.yaml"
check "a pin that is not a Chainguard digest fails" '! KO_CONFIG="$work/other.yaml" update "$new"'

# agent-base-issue.sh
log() { cat "$work/gh.log" 2> /dev/null || true; }
issue() { : > "$work/gh.log"; "$here/agent-base-issue.sh" "$1"; }
printf 'The report.\n' > "$work/report.md"
: > "$work/empty.md"
printf 'The report.\n' > "$work/open-body.md"

check "a report opens an issue when none is open" 'OPEN= issue "$work/report.md" && log | grep -q "^issue create .*--label area/packaging,needs-triage --body-file $work/report.md"'
check "the issue has a title that names the packages, gpg too" 'OPEN= issue "$work/report.md" && log | grep -qF -- "--title agent image: the base image has a newer Git, ssh or GnuPG "'
check "a report that the open issue already has changes nothing" 'OPEN=7 issue "$work/report.md" && ! log | grep -q "issue \(create\|edit\|close\)"'
printf 'The report.\r\n' > "$work/open-body.md"
check "a body that GitHub gave back with CRLF line ends is the same body" 'OPEN=7 issue "$work/report.md" && ! log | grep -q "issue \(create\|edit\|close\)"'
printf 'An older report.\n' > "$work/open-body.md"
check "a report that differs rewrites the open issue" 'OPEN=7 issue "$work/report.md" && log | grep -q "^issue edit 7 .*--body-file $work/report.md" && ! log | grep -q "issue \(create\|close\)"'
check "an empty report closes the open issue" 'OPEN=7 issue "$work/empty.md" && log | grep -q "^issue close 7 "'
check "an empty report with no open issue does nothing" 'OPEN= issue "$work/empty.md" && ! log | grep -q "issue \(create\|edit\|close\)"'

[ "$failures" -eq 0 ] || { echo "$failures failed" >&2; exit 1; }
