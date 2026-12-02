#!/usr/bin/env bash
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this
# file, You can obtain one at http://mozilla.org/MPL/2.0/.
#
# Lay out an ODROID-C4 single-microSD card from a freshly written Talos image.
#
# The image carries a normal GPT (primary header at LBA 1, partition entries at
# LBA 4097 from the overlay's partition offset, first partition at 3 MiB). This
# turns it into the single-microSD layout, in place, without the board:
#
#   - relocate the GPT primary header to LBA 4096, just before its entries and
#     clear of the FIP (so nothing reads or writes a header at sector 1);
#   - write the signed FIP at sector 1 (and the MBR boot code at bytes 0-439),
#     where the Amlogic BootROM loads it from;
#   - move the backup GPT to the card's real last LBA (the image's backup is
#     sized to the image) and point the relocated primary's alternate_lba at it.
#
# Every GPT reader (u-boot, the overlay's patched GRUB, blkid, Linux with `gpt`,
# go-blockdevice) then reaches the partition table through the backup header.
# Idempotent: re-running on an already-finalised card only re-asserts the backup
# position and the FIP. Assumes a 512-byte-sector, little-endian host.

set -euo pipefail

readonly SECTOR=512
readonly H=4096 # where the primary header is relocated to (entries_lba - 1)

# GPT header field offsets within the 512-byte header sector.
readonly OFF_HEADER_CRC=16
readonly OFF_MY_LBA=24
readonly OFF_ALT_LBA=32
readonly OFF_LAST_USABLE=48
readonly OFF_ENTRIES_LBA=72
readonly OFF_NUM_ENTRIES=80
readonly OFF_ENTRY_SIZE=84

# read_le <file> <offset> <nbytes> -> decimal (little-endian host)
read_le() {
  dd if="$1" bs=1 skip="$2" count="$3" status=none | od -An -tu"$3" | tr -d ' '
}

# write_le <file> <offset> <value> <nbytes> (in place)
write_le() {
  local file=$1 off=$2 val=$3 n=$4 i byte esc=""
  for ((i = 0; i < n; i++)); do
    byte=$(((val >> (8 * i)) & 0xff))
    esc+=$(printf '\\x%02x' "$byte")
  done
  printf "%b" "$esc" | dd of="$file" bs=1 seek="$off" count="$n" conv=notrunc status=none
}

# set_header_crc <file> : zero the CRC field, then store the IEEE CRC32 of the
# first 92 header bytes. gzip's trailer carries exactly that CRC32, so no extra
# tool is needed.
set_header_crc() {
  local file=$1
  write_le "$file" "$OFF_HEADER_CRC" 0 4
  head -c 92 "$file" | gzip -c -n | tail -c 8 | head -c 4 |
    dd of="$file" bs=1 seek="$OFF_HEADER_CRC" count=4 conv=notrunc status=none
}

is_gpt_header() { # <file> <expected my_lba>
  [[ "$(head -c 8 "$1")" == "EFI PART" ]] && [[ "$(read_le "$1" "$OFF_MY_LBA" 8)" -eq "$2" ]]
}

device_size() { blockdev --getsize64 "$1" 2>/dev/null || stat -c %s "$1"; }

tmp=""
cleanup() { [[ -n "$tmp" ]] && rm -rf "$tmp"; }
trap cleanup EXIT

main() {
  if [[ $# -ne 2 ]]; then
    echo "usage: single-sd-gpt.sh <device> <fip>" >&2
    exit 2
  fi

  local dev=$1 fip=$2
  local size card_last_lba
  size=$(device_size "$dev")
  card_last_lba=$((size / SECTOR - 1))

  if [[ "$(stat -c %s "$fip")" -lt $SECTOR ]]; then
    echo "FIP $fip is too small" >&2
    exit 1
  fi

  tmp=$(mktemp -d)

  # Find the primary header: at LBA 1 on a freshly written image, or already at
  # LBA H if this card was finalised before.
  dd if="$dev" of="$tmp/primary" bs=$SECTOR skip=1 count=1 status=none
  if ! is_gpt_header "$tmp/primary" 1; then
    dd if="$dev" of="$tmp/primary" bs=$SECTOR skip=$H count=1 status=none
    if ! is_gpt_header "$tmp/primary" $H; then
      echo "no GPT primary header at LBA 1 or $H on $dev" >&2
      exit 1
    fi
  fi

  if [[ "$(read_le "$tmp/primary" "$OFF_ENTRIES_LBA" 8)" -ne $((H + 1)) ]]; then
    echo "primary GPT entries not at LBA $((H + 1)); not a single-microSD image" >&2
    exit 1
  fi

  if [[ $((H * SECTOR)) -lt "$(stat -c %s "$fip")" ]]; then
    echo "FIP would overlap the relocated GPT header at LBA $H" >&2
    exit 1
  fi

  # Read the backup header the primary points at, to learn the entry-array size.
  local old_backup_lba
  old_backup_lba=$(read_le "$tmp/primary" "$OFF_ALT_LBA" 8)
  dd if="$dev" of="$tmp/backup" bs=$SECTOR skip="$old_backup_lba" count=1 status=none
  if [[ "$(head -c 8 "$tmp/backup")" != "EFI PART" ]]; then
    echo "no backup GPT header at LBA $old_backup_lba" >&2
    exit 1
  fi

  local num_entries entry_size entries_sectors old_entries_lba new_entries_lba new_last_usable
  num_entries=$(read_le "$tmp/backup" "$OFF_NUM_ENTRIES" 4)
  entry_size=$(read_le "$tmp/backup" "$OFF_ENTRY_SIZE" 4)
  entries_sectors=$(((num_entries * entry_size + SECTOR - 1) / SECTOR))
  old_entries_lba=$(read_le "$tmp/backup" "$OFF_ENTRIES_LBA" 8)
  new_entries_lba=$((card_last_lba - entries_sectors))
  new_last_usable=$((new_entries_lba - 1))

  # Move the backup entry array to the card's end (contents unchanged).
  if [[ "$old_entries_lba" -ne "$new_entries_lba" ]]; then
    dd if="$dev" of="$tmp/entries" bs=$SECTOR skip="$old_entries_lba" count="$entries_sectors" status=none
    dd if="$tmp/entries" of="$dev" bs=$SECTOR seek="$new_entries_lba" conv=notrunc,fsync status=none
  fi

  # Relocated primary header at LBA H (keep its entries at H+1), pointing at the
  # backup now at the card's last LBA.
  write_le "$tmp/primary" "$OFF_MY_LBA" "$H" 8
  write_le "$tmp/primary" "$OFF_ALT_LBA" "$card_last_lba" 8
  write_le "$tmp/primary" "$OFF_LAST_USABLE" "$new_last_usable" 8
  set_header_crc "$tmp/primary"
  dd if="$tmp/primary" of="$dev" bs=$SECTOR seek=$H conv=notrunc,fsync status=none

  # Backup header at the card's last LBA.
  write_le "$tmp/backup" "$OFF_MY_LBA" "$card_last_lba" 8
  write_le "$tmp/backup" "$OFF_ALT_LBA" "$H" 8
  write_le "$tmp/backup" "$OFF_ENTRIES_LBA" "$new_entries_lba" 8
  write_le "$tmp/backup" "$OFF_LAST_USABLE" "$new_last_usable" 8
  set_header_crc "$tmp/backup"
  dd if="$tmp/backup" of="$dev" bs=$SECTOR seek="$card_last_lba" conv=notrunc,fsync status=none

  # Zero the stale backup header sector the move left mid-card (the old primary
  # at LBA 1, if any, is overwritten by the FIP below).
  if [[ "$old_backup_lba" -ne "$card_last_lba" ]]; then
    dd if=/dev/zero of="$dev" bs=$SECTOR seek="$old_backup_lba" count=1 conv=notrunc,fsync status=none
  fi

  # Write the FIP where the BootROM loads it: the MBR boot code (bytes 0-439)
  # and everything from sector 1 on, overwriting the old primary header at
  # LBA 1. Bytes 440-511 (the protective MBR entry and signature) are left as
  # the image wrote them.
  dd if="$fip" of="$dev" bs=1 count=440 conv=notrunc status=none
  dd if="$fip" of="$dev" bs=$SECTOR skip=1 seek=1 conv=notrunc,fsync status=none

  echo "single-microSD GPT written: primary @ LBA $H, backup @ LBA $card_last_lba, FIP @ sector 1"
}

main "$@"
