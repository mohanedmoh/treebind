#!/usr/bin/env bash
# Writes internal/agent/secretscan/testdata/gitleaks-golden.json again: the test of the secret scan writes its corpus to a
# directory of its own, and gitleaks itself, of the release that go.mod of this module names, scans it there. The file holds
# no secret: a file, a rule, a line and the SHA-256 of what was found.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
module=github.com/zricethezav/gitleaks/v8
version=$(cd "$here" && go list -m -f '{{.Version}}' "$module")
corpus=$(mktemp -d)
trap 'rm -rf "$corpus"' EXIT
(cd "$root" && go test ./internal/agent/secretscan -run '^TestGitleaksAgreement$' -count=1 -args -corpus="$corpus" >/dev/null)
(cd "$here" && go run ./golden -corpus "$corpus" -rules "$root/third_party/gitleaks/gitleaks.toml" -source "gitleaks $version" \
	-out "$root/internal/agent/secretscan/testdata/gitleaks-golden.json")
