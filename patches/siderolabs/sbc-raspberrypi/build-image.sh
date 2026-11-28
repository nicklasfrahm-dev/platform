#!/usr/bin/env bash
# Builds a flashable Talos disk image for the Raspberry Pi 3 family.
# Chains everything the Quickstart in README.md does by hand: nix-build
# (installer) -> splice into upstream's published overlay image -> a
# throwaway local registry -> Talos's imager -> nix-build (hybridizeImage).
# See README.md for why each of these steps exists and what's verified.
#
# Requires: nix, docker (with buildx).
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

sbc_raspberrypi_version="${SBC_RASPBERRYPI_VERSION:-v0.3.0}"
talos_version="${TALOS_VERSION:-v1.14.7}"
out_dir="$(mkdir -p "${OUT_DIR:-$PWD/_out}" && cd "${OUT_DIR:-$PWD/_out}" && pwd)"
registry_port="${REGISTRY_PORT:-5050}"
registry_container="sbc-raspberrypi-build-registry-$$"

nixpkgs_pin='import (fetchTarball {
  url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
  sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
}) { }'

workdir="$(mktemp -d)"
cleanup() {
  rm -rf "$workdir"
  docker rm -f "$registry_container" >/dev/null 2>&1 || true
}
trap cleanup EXIT

echo "==> Building the patched installer with Nix"
nix-build -E "let pkgs = $nixpkgs_pin; in (pkgs.callPackage $script_dir/package.nix { }).installer" \
  -o "$workdir/installer-result"
cp "$workdir/installer-result/bin/rpi_generic" "$workdir/rpi_generic"

echo "==> Starting a throwaway local registry on 127.0.0.1:$registry_port"
docker run -d --name "$registry_container" -p "127.0.0.1:$registry_port:5000" registry:2 >/dev/null

echo "==> Splicing the patched installer into upstream's published overlay image"
# No --platform: build for this machine's own platform, matching the
# native installer binary nix-build just produced (it runs on whichever
# machine runs `imager` below, not on the target Pi - see package.nix).
# --load then a separate push (rather than --push on buildx directly)
# because buildx's own builder container can't reach this registry on
# "localhost" - that's the *builder's* localhost, not this host's.
cat >"$workdir/Dockerfile" <<EOF
FROM ghcr.io/siderolabs/sbc-raspberrypi:$sbc_raspberrypi_version
COPY rpi_generic /installers/rpi_generic
EOF
overlay_image="localhost:$registry_port/sbc-raspberrypi-patched:$sbc_raspberrypi_version-pi3bplus"
docker buildx build -t "$overlay_image" --load "$workdir"
docker push "$overlay_image"

echo "==> Running Talos's imager"
docker run --rm -t \
  --network host \
  -v "$out_dir:/out" \
  "ghcr.io/siderolabs/imager:$talos_version" \
  rpi_generic \
  --arch arm64 \
  --overlay-image "$overlay_image" \
  --overlay-name=rpi_generic

echo "==> Hybridizing the MBR"
xz -d -k -f "$out_dir/metal-arm64.raw.xz"
nix-build -E "let pkgs = $nixpkgs_pin; in (pkgs.callPackage $script_dir/package.nix { }).hybridizeImage { image = $out_dir/metal-arm64.raw; }" \
  -o "$workdir/hybrid-result"
install -m 0644 "$workdir/hybrid-result" "$out_dir/metal-arm64-pi3bplus.raw"

echo
echo "Done: $out_dir/metal-arm64-pi3bplus.raw"
echo "Flash with: dd if=$out_dir/metal-arm64-pi3bplus.raw of=/dev/sdX bs=4M status=progress conv=fsync"
