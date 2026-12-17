#!/usr/bin/env bash
# Keeps one issue for the report of hack/agent-base-update.sh.
#
# Usage: hack/agent-base-issue.sh report.md
#
# A report with text opens the issue, or rewrites its body when the text changed. An empty report closes the issue, if one is
# open, because the pin has caught up. Needs gh with GH_TOKEN, and REPO ("owner/name"). The issue is found by its title and
# the label area/packaging, as the failure issue of the nightly run is. Nothing is commented, so a body that changes
# every day sends no notification.
set -euo pipefail

report="${1:?usage: hack/agent-base-issue.sh report.md}"
title="agent image: the base image has a newer Git, ssh or GnuPG"

number="$(gh issue list --repo "$REPO" --state open --label area/packaging \
  --search "\"$title\" in:title" --json number --jq '.[0].number // empty')"

if [ -s "$report" ]; then
  if [ -z "$number" ]; then
    gh issue create --repo "$REPO" --title "$title" --label "area/packaging,needs-triage" --body-file "$report"
  elif [ "$(gh issue view "$number" --repo "$REPO" --json body --jq .body | tr -d '\r')" != "$(cat "$report")" ]; then
    gh issue edit "$number" --repo "$REPO" --body-file "$report"
  fi
elif [ -n "$number" ]; then
  gh issue close "$number" --repo "$REPO" --comment "The pinned base image has the newest git, openssh-client, gpg and libgcrypt of cgr.dev/chainguard/git:latest now."
fi
