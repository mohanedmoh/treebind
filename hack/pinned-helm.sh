# Sourced by the scripts that install the chart on a kind cluster (hack/test-chart.sh, hack/test-quickstart.sh), so that
# they use the same Helm. install_helm sets HELM to the Helm that release.yml pins, by version and SHA-256, which is the Helm
# that publishes the chart, and downloads it into HELM_DIR the first time. A HELM that is set already is kept. The download
# is for linux/amd64 and linux/arm64, whose checksums release.yml pins as HELM_SHA256 and HELM_SHA256_ARM64: set HELM on
# another platform. ci.yml checks that the pin of its chart job is the same, and that the arm64 checksum is the one of the version.
#
# Environment:
#   HELM      a Helm to use instead of the one this downloads
#   HELM_DIR  where the pinned Helm is kept, as helm-<version>-linux-<arch>/helm, bin/ of the checkout when unset

# pin prints the value that release.yml gives a key.
pin() {
  sed -n "s/^ *$1: *//p" "$(dirname "${BASH_SOURCE[0]}")/../.github/workflows/release.yml" | head -n 1
}

install_helm() {
  if [ -n "${HELM:-}" ]; then
    return
  fi
  local version arch key sha tmp dir
  version="$(pin HELM_VERSION)"
  if [ -z "$version" ]; then
    echo "FAIL: release.yml has no HELM_VERSION" >&2
    return 1
  fi
  case "$(uname -sm)" in
    "Linux x86_64") arch=amd64 key=HELM_SHA256 ;;
    "Linux aarch64") arch=arm64 key=HELM_SHA256_ARM64 ;;
    *)
      echo "FAIL: the pinned Helm is for linux/amd64 and linux/arm64: set HELM to a Helm $version" >&2
      return 1
      ;;
  esac
  sha="$(pin "$key")"
  if [ -z "$sha" ]; then
    echo "FAIL: release.yml has no $key" >&2
    return 1
  fi
  # The path names the architecture, because a HELM_DIR can be shared by machines of both, and a Helm that is there is not
  # downloaded again.
  dir="${HELM_DIR:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/bin}"
  HELM="$dir/helm-$version-linux-$arch/helm"
  if [ ! -x "$HELM" ]; then
    tmp="$(mktemp -d)"
    curl --retry 3 --retry-all-errors -fsSLo "$tmp/helm.tar.gz" "https://get.helm.sh/helm-${version}-linux-${arch}.tar.gz"
    echo "$sha  $tmp/helm.tar.gz" | sha256sum -c -
    tar -xzf "$tmp/helm.tar.gz" -C "$tmp" "linux-${arch}/helm"
    mkdir -p "$(dirname "$HELM")"
    mv "$tmp/linux-${arch}/helm" "$HELM"
    rm -rf "$tmp"
  fi
}
