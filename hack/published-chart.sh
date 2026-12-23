# Sourced by the scripts that install a published release of the chart (hack/test-upgrade.sh, hack/soak/up.sh), so that they
# look for it where it is. The repository moved to the treebind organization after the release 0.1.0-beta.1. That release and
# the ones before it are under the owner that the repository had then, where they stay and where nothing newer is published.
# Every later release is under the new owner, which the release workflow takes from the repository. latest_release needs
# curl and jq. hack/test-published-chart.sh tests this file.

# The versions that release.yml accepts for a tag, without the v (as for hack/quickstart-version.sh).
SEMVER='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.[0-9]+)?$'
LAST_RELEASE_OF_THE_OLD_OWNER=0.1.0-beta.1
OLD_OWNER=mohanedmoh
NEW_OWNER=treebind
CHART_REPOSITORY=$NEW_OWNER/charts/treebind

# newest_version prints the newest of the versions that it reads, one on a line, in the order of semantic versions, in which
# 0.1.0-rc.1 comes before 0.1.0 and -alpha.9 before -alpha.10. sort -V has that order when the dash of a pre-release is a ~.
newest_version() {
  sed 's/-/~/' | sort -V | tail -n 1 | sed 's/~/-/'
}

# published_owner VERSION prints the owner on ghcr.io under which the chart and the images of the release VERSION are.
published_owner() {
  if [ "$(printf '%s\n' "$1" "$LAST_RELEASE_OF_THE_OLD_OWNER" | newest_version)" = "$LAST_RELEASE_OF_THE_OLD_OWNER" ]; then
    echo "$OLD_OWNER"
  else
    echo "$NEW_OWNER"
  fi
}

# published_chart VERSION prints the address of the chart that has the release VERSION.
published_chart() {
  echo "oci://ghcr.io/$(published_owner "$1")/charts/treebind"
}

# latest_release prints the newest published release of the chart: the newest tag that is a version under the new owner, which
# the registry lists to anyone with the anonymous token that it hands out. Tags that are not versions (the signatures,
# `artifacthub.io`) are left out. While nothing is published there the registry refuses the token with 403, and the newest
# release is the last one of the old owner, which cannot change. Prints nothing when the registry cannot be read: no other
# answer is taken to mean that there is nothing.
latest_release() {
  local answer status token tags
  answer="$(curl -sS --retry 3 --max-time 30 -w '\n%{http_code}' \
    "https://ghcr.io/token?scope=repository:$CHART_REPOSITORY:pull")" || return 0
  status="${answer##*$'\n'}"
  if [ "$status" = 403 ]; then
    echo "nothing is published at ghcr.io/$CHART_REPOSITORY yet: the newest release is $LAST_RELEASE_OF_THE_OLD_OWNER" >&2
    echo "$LAST_RELEASE_OF_THE_OLD_OWNER"
    return 0
  fi
  [ "$status" = 200 ] || return 0
  token="$(jq -r '.token // empty' <<<"${answer%$'\n'*}")" || return 0
  [ -n "$token" ] || return 0
  tags="$(curl -fsS --retry 3 --max-time 30 -H "Authorization: Bearer $token" \
    "https://ghcr.io/v2/$CHART_REPOSITORY/tags/list?n=1000" | jq -r '.tags[]?')" || return 0
  printf '%s\n' "$tags" | grep -E "$SEMVER" | newest_version || true
}
