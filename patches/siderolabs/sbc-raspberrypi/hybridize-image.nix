{
  lib,
  stdenvNoCC,
  gptfdisk,
}:

# Why this exists: every Talos disk image is partitioned with GPT by
# siderolabs/go-blockdevice, which only ever writes a *protective* MBR (a
# single 0xEE entry spanning the whole disk, per the GPT spec) — there is
# no MBR-table code in that library at all. The Raspberry Pi 3 family's
# (3B, 3B+, 3A+, CM3) GPU boot ROM, unlike the Pi 4/5's, can only read a
# legacy MBR to find the first-stage FAT boot partition; it cannot parse
# GPT. A protective-only MBR looks to it like a single unknown 0xEE
# partition with no filesystem it understands, so it finds nothing to
# load at all (matches the "no HDMI signal, nothing happens" reports for
# Talos on Pi 3: github.com/siderolabs/talos/issues/6583).
#
# The fix is a "hybrid MBR": real MBR partition-table entries that mirror
# the GPT for just the boot partition, while the GPT stays authoritative
# for everything else (grub/u-boot/the kernel only ever read the GPT).
# This has to happen on the built disk image, not in sbc-raspberrypi's
# source — the partition table is laid out by Talos's imager, in a
# different repo, using go-blockdevice.
#
# Caveat (needs real-hardware verification): sgdisk derives the MBR type
# byte for a hybridized partition from its GPT type code (EFI System
# Partition -> 0xEF here), but Raspberry Pi firmware has historically
# expected the boot partition to be typed 0x0c (FAT32, LBA), as stock
# Raspberry Pi OS images are. We force that byte directly after sgdisk
# runs; if a given Pi 3/3B+ firmware revision turns out to accept 0xEF
# directly, that override is harmless to drop.
{
  image,
  # The 1-indexed GPT partition number of the FAT boot/firmware partition
  # (holding config.txt and u-boot.bin) that the Pi's GPU firmware must see.
  bootPartitionNumber ? 1,
}:
stdenvNoCC.mkDerivation {
  pname = "sbc-raspberrypi-hybrid-mbr";
  version = "0.1.0";

  dontUnpack = true;
  nativeBuildInputs = [ gptfdisk ];

  buildPhase = ''
    runHook preBuild

    cp --reflink=auto ${image} ./disk.img
    chmod +w ./disk.img

    # Rewrite the protective MBR into a hybrid MBR: real entry #1 for the
    # boot partition, with the 0xEE protective entry placed last (":EE")
    # so the boot partition stays the *first* entry the Pi's firmware
    # scans, which is where it looks.
    sgdisk --hybrid "${toString bootPartitionNumber}:EE" ./disk.img

    # Force the hybridized entry's MBR type byte to 0x0c (FAT32, LBA),
    # overriding sgdisk's GPT-derived 0xEF. MBR partition entries start at
    # byte 446; each is 16 bytes, with the type byte at offset 4 into the
    # entry.
    typeByteOffset=$(( 446 + (${toString bootPartitionNumber} - 1) * 16 + 4 ))
    printf '\x0c' | dd of=./disk.img bs=1 seek="$typeByteOffset" count=1 conv=notrunc status=none

    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    install -D -m 0644 ./disk.img "$out"
    runHook postInstall
  '';

  meta = {
    description = "Hybridizes a Talos SBC disk image's MBR so Raspberry Pi 3-family GPU firmware can boot it";
    license = lib.licenses.mpl20;
  };
}
