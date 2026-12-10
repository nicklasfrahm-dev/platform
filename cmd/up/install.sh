#!/usr/bin/env bash
# Installs the latest stable release of up to ~/.local/bin, or to
# $UP_INSTALL_DIR if it is set. Afterwards, `up upgrade` keeps it up to date.
#
#   curl -fsSL https://raw.githubusercontent.com/nicklasfrahm-dev/platform/main/cmd/up/install.sh | bash
set -euo pipefail

repository="nicklasfrahm-dev/platform"
install_dir="${UP_INSTALL_DIR:-$HOME/.local/bin}"

case "$(uname -s)" in
Linux) os="linux" ;;
Darwin) os="darwin" ;;
*)
  echo "error: unsupported operating system: $(uname -s)" >&2
  exit 1
  ;;
esac

case "$(uname -m)" in
x86_64 | amd64) arch="amd64" ;;
aarch64 | arm64) arch="arm64" ;;
*)
  echo "error: unsupported architecture: $(uname -m)" >&2
  exit 1
  ;;
esac

asset="up-${os}-${arch}"

# Releases are cut for the whole repository, but only the ones that changed up
# carry its binaries. They are listed newest first, and stable releases are
# tagged vMAJOR.MINOR.PATCH without a pre-release.
url="$(
  curl -fsSL "https://api.github.com/repos/${repository}/releases?per_page=100" |
    grep -oE "\"browser_download_url\": *\"[^\"]*/download/v[0-9]+\.[0-9]+\.[0-9]+/${asset}\"" |
    head -n 1 |
    sed -E 's/.*"(https:[^"]+)"$/\1/' ||
    true
)"

if [ -z "$url" ]; then
  echo "error: no stable release of up found for ${os}/${arch}" >&2
  exit 1
fi

tag="$(basename "$(dirname "$url")")"

tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT

echo "Downloading up ${tag}"
curl -fL --progress-bar -o "$tmp" "$url"

mkdir -p "$install_dir"
install -m 0755 "$tmp" "${install_dir}/up"
echo "Installed up ${tag} to ${install_dir}/up"

case ":${PATH}:" in
*":${install_dir}:"*) ;;
*) echo "Add ${install_dir} to your PATH to run up." ;;
esac
