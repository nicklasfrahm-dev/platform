#!/usr/bin/env bash
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this
# file, You can obtain one at http://mozilla.org/MPL/2.0/.
#
# QEMU boot-chain test for the ODROID-C4 single-microSD layout. Builds a disk
# with the FIP standing in at sector 1, the GPT primary header relocated to LBA
# 4096 and the backup at the last LBA; puts the overlay's patched GRUB on the
# ESP and a grub.cfg on gpt3; then boots u-boot qemu_arm64 and checks that the
# chain reaches GRUB reading gpt3 via the backup header. See README.md.
#
# Requires `go`, `nix` and (for the Talos-rewrite invariant) nothing more; the
# nixpkgs pin and the overlay's grubEfi are built with nix. Run from anywhere in
# the repo.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="${REPO_ROOT:-$(git -C "$here" rev-parse --show-toplevel)}"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

marker="SINGLE_SD_CHAIN"
disk="$work/disk.img"

echo "==> Building a normal GPT test image (as buildImage produces)"
( cd "$here" && go run . "$disk" ) >"$work/offsets.sh"
cat "$work/offsets.sh"
# shellcheck disable=SC1091
. "$work/offsets.sh"

echo "==> Synthesising a stand-in FIP (garbage, no GPT signature)"
fip="$work/fip.bin"
head -c $((1200 * 1024)) /dev/zero | tr '\0' '\253' >"$fip" # 0xAB filler
printf 'UBOOTFIP' | dd of="$fip" bs=1 conv=notrunc status=none

echo "==> Building the overlay GRUB and u-boot qemu_arm64 with nix"
grub="$(cd "$repo" && nix-build --no-out-link \
  --expr "(import ./patches/nixpkgs.nix).callPackage ./patches/nicklasfrahm-dev/sbc-amlogic/package.nix {}" \
  -A grubEfi)"
uboot="$(cd "$repo" && NIXPKGS_ALLOW_UNSUPPORTED_SYSTEM=1 nix-build --no-out-link \
  "<nixpkgs>" -A pkgsCross.aarch64-multiplatform.ubootQemuAarch64 -I nixpkgs=./patches/nixpkgs.nix)"

cp "$grub/BOOTAA64.efi" "$work/BOOTAA64.efi"
cp "$uboot/u-boot.bin" "$work/u-boot.bin"

cat >"$work/run.sh" <<EOF
set -euo pipefail
disk="$disk"; work="$work"; marker="$marker"; fip="$fip"
single_sd_gpt="$here/../flash/single-sd-gpt.sh"
ESP_OFFSET=$ESP_OFFSET; ESP_SIZE=$ESP_SIZE
BOOT_OFFSET=$BOOT_OFFSET; BOOT_SIZE=$BOOT_SIZE
EOF
cat >>"$work/run.sh" <<'EOF'
echo "==> Laying out the single-microSD GPT + FIP with flash/single-sd-gpt.sh"
bash "$single_sd_gpt" "$disk" "$fip"

echo "==> Formatting the ESP (FAT) with BOOTAA64.efi"
truncate -s "$ESP_SIZE" "$work/esp.img"
mkfs.vfat -n EFIBOOT "$work/esp.img" >/dev/null
mmd -i "$work/esp.img" ::/EFI ::/EFI/BOOT
mcopy -i "$work/esp.img" "$work/BOOTAA64.efi" ::/EFI/BOOT/BOOTAA64.EFI
dd if="$work/esp.img" of="$disk" bs=1M seek=$((ESP_OFFSET / 1048576)) conv=notrunc status=none

# Label it BOOT: the overlay's GRUB finds its prefix by filesystem label (see
# grub/grub.nix), not a fixed (hd0,gpt3), so on this single-disk image `search`
# still resolves root to hd0,gpt3 - via the backup header - as the check below
# expects.
echo "==> Formatting the BOOT partition (ext2, label BOOT) with /grub/grub.cfg at gpt3"
mkdir -p "$work/bootdir/grub"
echo "BACKUP-GPT-FILE-READ-OK" >"$work/bootdir/grub/marker.txt"
cat >"$work/bootdir/grub/grub.cfg" <<'CFG'
echo "=====SINGLE_SD_CHAIN: grub.cfg loaded, root=${root}====="
if cat /grub/marker.txt ; then
  echo "=====SINGLE_SD_CHAIN: read a file from gpt3 via the backup GPT====="
fi
echo "=====SINGLE_SD_CHAIN: DONE====="
CFG
truncate -s "$BOOT_SIZE" "$work/boot.img"
mke2fs -q -t ext2 -L BOOT -d "$work/bootdir" "$work/boot.img"
dd if="$work/boot.img" of="$disk" bs=1M seek=$((BOOT_OFFSET / 1048576)) conv=notrunc status=none

echo "==> Booting u-boot qemu_arm64 -> GRUB (75s timeout)"
timeout 75 qemu-system-aarch64 \
  -M virt -cpu cortex-a57 -m 512 -nographic \
  -bios "$work/u-boot.bin" \
  -drive file="$disk",if=none,format=raw,id=hd0 \
  -device virtio-blk-device,drive=hd0 \
  2>&1 | tee "$work/serial.log" || true
EOF

nix-shell -p qemu dosfstools e2fsprogs mtools coreutils --run "bash $work/run.sh"

echo
echo "==> Checking the serial log for the boot-chain markers"
if grep -q "${marker}: DONE" "$work/serial.log" &&
  grep -q "root=hd0,gpt3" "$work/serial.log" &&
  grep -q "BACKUP-GPT-FILE-READ-OK" "$work/serial.log"; then
  echo "PASS: u-boot and the patched GRUB both reached gpt3 via the backup GPT."
else
  echo "FAIL: the boot chain did not complete; see the serial log above." >&2
  exit 1
fi
