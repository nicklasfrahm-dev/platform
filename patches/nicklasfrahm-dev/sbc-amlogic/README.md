# nicklasfrahm-dev/sbc-amlogic

No upstream: a Talos SBC overlay for Amlogic boards, kept here rather than
in a repository of its own. There is no official Talos overlay for any
Amlogic board (see the catalog in
[siderolabs/overlays](https://github.com/siderolabs/overlays)), so this adds
one for the Hardkernel ODROID-C4 (Amlogic S905X3 / SM1). Talos' own kernel already supports the
board — `CONFIG_ARCH_MESON`, `CONFIG_MMC_MESON_GX`, `CONFIG_DWMAC_MESON`,
`CONFIG_REALTEK_PHY` and the G12A USB/clock/pinctrl drivers are all enabled
in `siderolabs/pkgs`' `config-arm64`, and its kernel image ships
`dtb/amlogic/meson-sm1-odroid-c4.dtb` — so what's missing is just the
overlay: u-boot, the DTB and an installer.

The layout follows siderolabs' own `sbc-*` repositories, which it started
from ([sbc-template](https://github.com/siderolabs/sbc-template)):

- `installers/odroid-c4/src` — the overlay installer, on the current overlay
  API (`context` arguments, `talos/pkg/machinery` v1.14.5, the same
  `go.mod`/`go.sum` as `sbc-allwinner`'s `pine64` installer). It reads a `mode`
  overlay option: in the default single-microSD mode it offsets the partitions,
  adds the `gpt` kernel arg, and on install/upgrade relocates the GPT and writes
  the FIP at sector 1 (`gpt.go`, see Motivation; a no-op during the image build,
  which runs it before the image is partitioned - the card is finalised by
  `odroid-c4-flash` instead); in `usb` mode the install disk is a plain standard
  GPT and it does none of that. Either way it copies the patched GRUB (`grubEfi`)
  over Talos'
  `grub-install` output and the DTB to the EFI partition (where u-boot's EFI
  loader picks it up via `fdtfile`), and writes u-boot to the install disk's
  eMMC boot1 and boot0 partitions, if it has them (see Motivation and
  Upgrading). Table-driven tests cover the GPT and boot-partition logic;
  `buildGoModule` runs them on the native build.
- `profiles/odroid-c4` — the `imager` profile, with `bootloader: grub` like
  every upstream SBC profile.

`package.nix` has these outputs:

- `installerAmd64` / `installerArm64` — the installer binary for each arch,
  for the same reason as `sbc-raspberrypi`'s (`imager` runs one and embeds
  the other).
- `uboot` — mainline u-boot (nixpkgs' default version) built with
  `odroid-c4_defconfig` and a patch that powers the VL817 USB hub's 5V rail in
  `misc_init_r` (so u-boot can enumerate and boot from USB; see
  `uboot/0001-odroid-c4-power-usb-hub-regulator.patch`), signed into an Amlogic
  FIP image (`u-boot.bin.sd.bin`) with the blobs from
  [LibreELEC/amlogic-boot-fip](https://github.com/LibreELEC/amlogic-boot-fip),
  the same way Armbian and LibreELEC do.
- `carrierImage` — a microSD u-boot carrier for the USB layout: a full GPT
  (entries at LBA 4097, one empty ESP) with no OS, built by the `validation`
  tool's `carrier` subcommand. `flashCarrier` finalises it on the card (relocate
  + FIP at sector 1 + backup GPT at the card end), after which the BootROM loads
  u-boot and u-boot boots Talos from the USB system disk. It carries a real GPT,
  the structure the board actually boots — a bare FIP+MBR image never did. Pure,
  built in CI.
- `grubEfi` — a GRUB arm64-efi `BOOTAA64.efi`, the same GRUB 2.14 and module
  set Talos' `grub-install` uses, plus `siderolabs/pkgs`' grub patches and a
  `part_gpt` patch that falls back to the backup GPT header. It also embeds an
  early config that finds the BOOT partition by filesystem label
  (`search --label BOOT`) instead of a fixed `(hd0,gpt3)`, so it boots the
  system on whatever disk it lives on — needed when u-boot and the system are on
  different disks (the USB layout), and backward-compatible with single microSD.
  The overlay installer copies it over Talos' own `grub-install` output. Pure,
  built in CI (`grub/grub.nix`).
- `flashCard` — `odroid-c4-flash`: writes a Talos image to a microSD card and
  lays out the single-microSD GPT in place (relocates the primary header, writes
  the FIP at sector 1, moves the backup GPT to the card's end). Pure to build,
  needs a card to run (x86-64 only, as it embeds the `uboot` FIP).
- `buildImage` / `publishInstaller` — like `sbc-raspberrypi`'s: drive
  Docker and Talos' `imager`. Each builds the overlay in both modes: `buildImage`
  produces the `-sd` and `-usb` disk images, and `publishInstaller` pushes the
  default (USB) and `-sd` installer tags upgrades need. Pure to build, not to run.
  Unlike `sbc-raspberrypi`, there's no upstream overlay image to splice into, so
  the overlay image is built from scratch, with the DTB copied from the
  `siderolabs/kernel` image matching the Talos release.

## Quickstart

```bash
nix-build -A buildImage -E '
  let pkgs = import ./patches/nixpkgs.nix;
  in pkgs.callPackage ./patches/nicklasfrahm-dev/sbc-amlogic/package.nix { }
'
./result/bin/odroid-c4-build-image
```

Requires `nix` and `docker` (with `buildx`) on your `PATH`, and an x86-64
machine (see Known issues). Output in `$OUT_DIR` (default `./_out`):

- `metal-arm64-odroid-c4-sd.raw` — the **single-microSD** image: a GPT with the
  partition entries offset to leave room for the FIP, the patched GRUB and the
  DTB on its EFI partition. `odroid-c4-flash` finalises it (see below).
- `metal-arm64-odroid-c4-usb.raw` — the **off-disk-bootloader** image: a plain
  standard GPT (primary header at LBA 1, no on-disk FIP), for when the
  bootloader lives elsewhere — a USB/second-SD system disk, or the eMMC main
  area with u-boot in boot0. Flash it as-is.
- `odroid-c4-u-boot-carrier.img` — the u-boot carrier microSD image
  (`carrierImage`), the bootloader carrier for the off-disk layouts;
  `odroid-c4-flash-carrier` finalises it (see below).

Pick a layout below. The single microSD card is the simplest (one card does
everything); the others keep u-boot off the data disk so that disk is a stock
standard GPT. Either way, first boot comes up in Talos' maintenance mode; apply
a machine config the normal Talos way.

### Single microSD card (u-boot and Talos on one card)

```bash
sudo odroid-c4-flash _out/metal-arm64-odroid-c4-sd.raw /dev/sdX
```

`odroid-c4-flash` (the `flashCard` output) writes the image, then lays out the
single-microSD GPT in place: it relocates the primary GPT header clear of the
FIP, writes the signed FIP at sector 1, and moves the backup GPT to the card's
real last LBA. Put the card in the board and boot; no second card or USB drive
is needed.

This works because the FIP stays where the BootROM expects it (sector 1) and the
GPT moves out of its way, so every bootloader and Talos itself reach the
partition table through the backup GPT header. See Motivation for the mechanism
and `validation/` for what's checked in QEMU. **Booted on a real ODROID-C4** -
see Known issues.

### u-boot in eMMC boot0, Talos on the eMMC (needs an eMMC module)

The BootROM checks the eMMC's main area, then its boot0 partition, before
the microSD card, so u-boot can live in boot0, outside any partition table.
boot0 can't be written from a USB eMMC adapter, so the first boot borrows the
microSD image:

1. Flash `metal-arm64-odroid-c4-usb.raw` (the plain standard-GPT image) to the
   eMMC module (e.g. with Hardkernel's USB adapter), and the u-boot carrier to a
   microSD card with `odroid-c4-flash-carrier /dev/sdX`.
2. Boot with both inserted; u-boot from the microSD boots Talos from the
   eMMC. Apply the machine config.
3. Run `talosctl upgrade` once with the installer image (see Upgrading),
   even for the same Talos version. The overlay installer writes u-boot to
   the eMMC's boot1 and boot0 partitions.
4. Remove the microSD card. Later upgrades update both again whenever
   u-boot changes.

### u-boot on microSD, Talos on USB (USB is the system disk)

```bash
odroid-c4-flash-carrier /dev/sdX                                            # microSD: u-boot carrier
dd if=_out/metal-arm64-odroid-c4-usb.raw of=/dev/sdY bs=4M conv=fsync status=progress  # USB: Talos
```

The USB image is a **plain standard GPT** (primary header at LBA 1) — no
relocation, no backup-header trick — because the FIP isn't on it; it lives on
the microSD. The BootROM can't boot from USB itself, so u-boot comes up from the
microSD, scans the USB drive and boots Talos from it. Upgrades leave the microSD
alone; updating u-boot means reflashing it.

This layout installs and upgrades to the USB disk, so its pool must target it
(`diskSelector: disk.transport == "usb"`) and use the default (unsuffixed)
installer image (see Upgrading) — it's built in `usb` mode, so its runtime
installer leaves the USB disk's standard GPT alone instead of relocating it.

Override `TALOS_VERSION`, `OUT_DIR`, or `REGISTRY_PORT` as environment
variables if you need a different pin than `package.nix`'s defaults.

## Upgrading

Same as `sbc-raspberrypi` (see its README): `talosctl upgrade` needs an
installer image with the overlay baked in, and Image Factory can't serve a
self-built overlay. CI runs `publishInstaller` on every push to `main` that
touches `patches/`, which pushes **two** tags — the overlay mode is baked into
the installer and read back on upgrade, so the node must upgrade with the tag
matching how it was installed:

```
odroid-c4:v1.14.7       # off-disk-bootloader layout (USB / eMMC-main; usb mode)
odroid-c4:v1.14.7-sd    # single-microSD layout (sd mode)
```

```bash
# USB system disk:
talosctl upgrade --nodes <node-ip> \
  --image ghcr.io/nicklasfrahm-dev/platform/images/nicklasfrahm-dev/sbc-amlogic/odroid-c4:v1.14.7
# single microSD:
talosctl upgrade --nodes <node-ip> \
  --image ghcr.io/nicklasfrahm-dev/platform/images/nicklasfrahm-dev/sbc-amlogic/odroid-c4:v1.14.7-sd
```

Using the wrong tag would make the installer treat the disk as the other
layout (e.g. relocate a USB disk's standard GPT), so pin the right one in the
pool's `machine.install.image`. Override the destination with
`ODROID_C4_INSTALLER_IMAGE`.

On a node whose Talos disk is the eMMC, Talos runs the overlay installer
during every upgrade too (GRUB's upgrade calls it after `grub-install`, in a
container with `/dev` and a writable `/sys`), so u-boot is kept in sync
with the installer image:

- It compares each boot partition with the new u-boot first and only
  writes the ones that differ, so an upgrade that doesn't change u-boot
  doesn't write to them at all.
- It writes boot1 before boot0. The BootROM falls back to boot1 when boot0
  holds no valid FIP, so a write interrupted by a power cut leaves the board
  bootable.

## Motivation

The Amlogic BootROM loads the FIP image (BL2, the DDR firmware, BL31 and
u-boot, ~1.2 MiB) from sector 1 of the SD card (u-boot's
`doc/board/amlogic/boot-flow.rst`) - exactly where a GPT primary header and its
partition entries normally live. The hybrid-MBR fix `sbc-raspberrypi` uses for
the Pi 3 doesn't help: there the collision was only in the MBR, here it is the
GPT itself, and Talos can't do without GPT.

The overlay resolves the collision by keeping the FIP at sector 1 and relocating
the GPT so nothing reads or writes a primary header there. Every consumer falls
back to the backup GPT header at the last LBA instead:

- **The partition entries move out of the FIP's way.** The overlay's
  `PartitionOptions.Offset` (which Talos maps to `gpt.WithSkipLBAs`) makes the
  imager place the entries at LBA 4097 and the first partition at 3 MiB, past
  the ~1.2 MiB FIP.
- **The primary header moves too.** `odroid-c4-flash` (when preparing a card)
  and the overlay installer (on install/upgrade) copy the primary header to LBA
  4096 (just before the entries), point the backup header's `alternate_lba` at
  it, and write the FIP over sector 1. The header at LBA 1 is gone; readers use
  the backup. (The imager runs the overlay installer before the image is
  partitioned, so for a card this is done by `odroid-c4-flash`, not baked into
  the image.)
- **GRUB reads the backup.** Talos' arm64 GRUB is built with only `part_gpt` and
  a fixed `(hd0,gpt3)/grub` prefix, and GRUB 2.14's `part_gpt` only probes near
  sector 1. The overlay ships a GRUB (`grubEfi`) patched to fall back to the
  backup header and copies it over Talos' `grub-install` output.
- **Talos won't overwrite u-boot at runtime.** go-blockdevice (v2.0.32) writes
  the primary header at the backup's `alternate_lba` - now LBA 4096, not 1 - and
  never touches sector 1 or the FIP region (`writePMBR` rewrites only MBR bytes
  446-461 and 510-511). So creating EPHEMERAL on first boot leaves the FIP
  intact.
- **Linux reads the backup** because the overlay adds `gpt` to the kernel
  command line; without it the kernel ignores the backup GPT.
- **u-boot reads the backup** already: its `part_efi` falls back to the backup
  header and never checks `alternate_lba`.

(sd-boot would sidestep GRUB but needs writable EFI variables, which u-boot
doesn't provide at runtime, and siderolabs doesn't support it on SBCs anyway -
siderolabs/talos#14799.)

The two older layouts instead put u-boot where no partition table touches it -
the eMMC's boot0 hardware partition (checked by the BootROM after the eMMC's
main area), or a microSD card of its own - and keep the Talos disk a plain GPT.
They still work (with the relocated GPT each disk simply becomes independently
bootable through the backup header), but the single card needs none of it.

## Known issues / limitations

- **Verified on a real ODROID-C4.** Both layouts booted on hardware and joined
  the cph02 cluster: the single-microSD image (Amlogic BootROM loads the FIP
  from sector 1, the relocated GPT with its protective-MBR bytes 440-511 is
  tolerated, Talos' first boot rewrites the primary GPT clear of the FIP), and
  the USB layout (u-boot carrier on microSD → u-boot powers the VL817 hub,
  enumerates the USB disk, and the label-search GRUB boots Talos from it). The
  emulation checks in `validation/` still back the mechanism: `go test` confirms,
  against the real go-blockdevice, that Talos' first-boot partition rewrite
  leaves the FIP at sector 1 and the MBR boot code byte-identical, and a QEMU run
  boots u-boot qemu_arm64 and the patched GRUB through the relocated GPT into a
  `grub.cfg` found by label.
- **Debugging needs a UART adapter.** Mainline u-boot on this board logs to
  serial (`ttyAML0`), not HDMI, and the blue SYS LED is kernel-driven, so a
  u-boot-stage failure shows as a blank screen with no other signal. A USB-UART
  on the 3-pin debug header is the only way to see u-boot, `usb start`, or a
  GRUB prompt.
- **The boot0/boot1 offset is inferred.** u-boot's docs say the BootROM
  checks boot0 and boot1 after the main area, and that the FIP sits at
  sector 1 on every other medium, but don't state the offset inside them.
  The installer writes
  `u-boot.bin.sd.bin` from byte 0, which puts the FIP at sector 1, the same
  layout as the SD card.
- **u-boot isn't covered by Talos' A/B rollback.** If an upgrade ships a
  new u-boot and then rolls back, Talos returns to the old version but
  u-boot stays new. u-boot only changes when `package.nix` bumps u-boot
  (nixpkgs) or the amlogic-boot-fip blobs. A failed boot partition write
  fails the upgrade with an error.
- **USB boot goes through the board's VL817 hub**, whose 5V rail u-boot must
  power on (the `uboot` patch enables the `5V` regulator in `misc_init_r`, before
  USB enumeration). Without it the kernel still powers the hub but u-boot can't,
  so u-boot never sees a USB disk. With it, u-boot boots Talos from USB on
  hardware.
- **`uboot` only builds on x86-64.** `aml_encrypt_g12a`, Amlogic's signing
  tool, is a statically linked x86-64 binary (marked `broken` elsewhere, as
  nixpkgs does for `ubootLibreTechCC`). gxlimg is an open-source
  replacement, but its G12A support is newer and less proven.
- **The FIP blobs are Amlogic proprietary.** amlogic-boot-fip's license
  forbids redistribution without Amlogic's permission (nixpkgs labels the
  repo `unfreeRedistributableFirmware`, as every distro ships them anyway).
  `uboot`'s `meta.license` isn't set to that, so `ci.nix` builds it without
  `allowUnfree`; keep that in mind before publishing the u-boot images
  anywhere public.
