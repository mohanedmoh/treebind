#!/usr/bin/env bash
# Says whether Chainguard's Git image has a newer Git, OpenSSH or GnuPG than the one that .ko.yaml pins for the agent.
#
# Usage: hack/agent-base-update.sh > report.md
#
# Prints nothing and exits 0 when git, openssh-client, gpg and libgcrypt of cgr.dev/chainguard/git:latest are the packages
# that the pinned digest has. Otherwise prints the body of a GitHub issue, in Markdown, that names the two images, the packages that
# differ and whether Chainguard signed the new digest. The workflow agent-base.yml opens an issue from it; ADR 0059 has
# the reasons.
#
# The digest is not what is compared. Chainguard rebuilds the image whenever one of its 55 or so packages changes, so the
# digest of `latest` moves nearly every day and says nothing about Git. The package list is read from the image itself
# (/lib/apk/db/installed), so the check follows what the agent ships and not a list that someone keeps.
#
# Needs docker, cosign and network access to cgr.dev and the Sigstore services. KO_CONFIG names another .ko.yaml.
set -euo pipefail

here="$(dirname "$0")"
config="${KO_CONFIG:-$here/../.ko.yaml}"
repository="cgr.dev/chainguard/git"
# The packages whose change proposes a new pin: Git itself, the ssh that Git runs over ssh://, the gpg that Git checks an
# OpenPGP signature of a pulled commit with, and the libgcrypt that does the cryptography of that gpg (a fix there is a fix of
# the check, and gpg alone does not change when it is libgcrypt that does).
watched=(git openssh-client gpg libgcrypt)

# list <name>...: the names as code, with commas between them and "and" before the last.
list() {
  local out="\`$1\`"
  shift
  while [ "$#" -gt 1 ]; do
    out+=", \`$1\`"
    shift
  done
  if [ "$#" -eq 1 ]; then
    out+=" and \`$1\`"
  fi
  echo "$out"
}

# shellcheck source=retry.sh
source "$here/retry.sh"

pinned="$(awk '$1 == "github.com/mohanedmoh/treebind/cmd/agent:" { print $2 }' "$config")"
if ! [[ "$pinned" =~ ^$repository@sha256:[0-9a-f]{64}$ ]]; then
  echo "$config does not pin the agent's base image to a $repository digest: '$pinned'" >&2
  exit 1
fi

# The output is read whole, and not through a pipe that awk closes early: docker fails when its reader goes away.
inspected="$(retry 3 docker buildx imagetools inspect "$repository:latest")"
digest="$(awk '$1 == "Digest:" { print $2; exit }' <<< "$inspected")"
if ! [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "Could not read the digest of $repository:latest: '$digest'" >&2
  exit 1
fi
latest="$repository@$digest"
if [ "$latest" = "$pinned" ]; then
  echo "The pin is $repository:latest." >&2
  exit 0
fi

# packages <image>: one line, "<name> <version>", for each package that the image has.
packages() {
  local container
  container="$(retry 3 docker create --network none "$1")"
  docker cp "$container:/lib/apk/db/installed" - | tar -xO | awk '/^P:/ { name = substr($0, 3) } /^V:/ { print name, substr($0, 3) }'
  docker rm "$container" > /dev/null
}

have="$(packages "$pinned")"
want="$(packages "$latest")"
version() { awk -v name="$2" '$1 == name { print $2 }' <<< "$1"; }

changed=()
for name in "${watched[@]}"; do
  if [ "$(version "$have" "$name")" != "$(version "$want" "$name")" ]; then
    changed+=("$name")
  fi
done
if [ "${#changed[@]}" -eq 0 ]; then
  echo "The digest of $repository:latest is newer, with the same ${watched[*]} as the pin." >&2
  exit 0
fi

if said="$("$here/verify-agent-base.sh" "$latest" 2>&1)"; then
  signature="Chainguard signed the new digest."
else
  signature="**The signature of the new digest did not verify.** Do not pin it before finding out why. The check said:"$'\n\n'"    ${said//$'\n'/$'\n'    }"
fi

# shellcheck disable=SC2016 # the pattern is a sed expression, and ${MIN_GIT:- is the text to find
min_git="$(sed -n 's/^min_git="${MIN_GIT:-\(.*\)}"$/\1/p' "$here/check-agent-image.sh")"

names="$(list "${changed[@]}")"
body="Chainguard has published a newer \`$repository\` than the one \`.ko.yaml\` pins for the agent, with a different $names:"$'\n\n'
body+="| Package | Pinned | Newest |"$'\n'"| :-- | :-- | :-- |"$'\n'
for name in "${changed[@]}"; do
  body+="| \`$name\` | \`$(version "$have" "$name")\` | \`$(version "$want" "$name")\` |"$'\n'
done
body+=$'\n'"- Pinned: \`$pinned\`"$'\n'"- Newest: \`$latest\`"$'\n'
body+="- $signature"$'\n'
body+="- \`MIN_GIT\` in \`hack/check-agent-image.sh\` is \`${min_git:-unknown}\`; the Git of the newest image is \`$(version "$want" git)\`."$'\n\n'
body+="To take it, follow \"When Git ships a security release\" in \`docs/releasing.md\`. Raise \`MIN_GIT\` only when the Git"
body+=" release fixes a vulnerability. A new revision of the same Git version (\`-r1\` to \`-r2\`) is a rebuild, which may be a"
body+=" backported fix: read what Chainguard says about the package before deciding."$'\n\n'
body+="<details><summary>Every package that differs</summary>"$'\n\n'
body+="| Package | Pinned | Newest |"$'\n'"| :-- | :-- | :-- |"$'\n'
while read -r name new; do
  old="$(version "$have" "$name")"
  if [ "$old" != "$new" ]; then
    body+="| \`$name\` | \`${old:--}\` | \`$new\` |"$'\n'
  fi
done <<< "$want"
body+=$'\n'"</details>"$'\n\n'
body+="This issue is kept up to date by the workflow \`agent-base.yml\`, and closed when the pin has the newest $(list "${watched[@]}")."
printf '%s\n' "$body"
