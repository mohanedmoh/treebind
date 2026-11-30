#!/usr/bin/env bash
# Copies the rule file and the licence of the gitleaks release that go.mod of this module names into third_party/gitleaks,
# and generates the rules of the agent's secret scan from it (internal/agent/secretscan/rules_gitleaks.go). Run make
# secret-golden after it: the findings of the new rules are another golden file.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
cd "$here"
module=github.com/zricethezav/gitleaks/v8
go mod download "$module"
version=$(go list -m -f '{{.Version}}' "$module")
dir=$(go list -m -f '{{.Dir}}' "$module")
install -m 0644 "$dir/config/gitleaks.toml" "$root/third_party/gitleaks/gitleaks.toml"
install -m 0644 "$dir/LICENSE" "$root/third_party/gitleaks/LICENSE"
go run ./generate -in "$root/third_party/gitleaks/gitleaks.toml" -source "gitleaks $version" \
	-out "$root/internal/agent/secretscan/rules_gitleaks.go"
