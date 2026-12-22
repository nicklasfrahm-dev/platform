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
  API (`context` arguments, `talos/pkg/machinery` matching the Talos release
  in `package.nix`, started from `sbc-allwinner`'s `pine64` installer). Every disk gets
  the single-microSD partition offset and the `gpt` kernel arg (Talos fixes
  those before the installer sees the install disk). The installer then picks
  the layout from the install disk:
  - **A microSD card or eMMC: one disk.** It relocates the GPT and writes the
    FIP at sector 1 (`gpt.go`, see Motivation). On an eMMC it also writes u-boot
    to the boot1 and boot0 partitions (see Upgrading). This is a no-op during the
    image build, which runs it before the image is partitioned, so
    `odroid-c4-flash` finalises the card instead.
  - **Anything else on the board, i.e. USB: split.** The install disk keeps its
    standard GPT. The microSD card becomes the u-boot carrier (`carrier.go`): a
    fresh carrier GPT with one empty ESP, the FIP at sector 1, and any Talos it
    held removed, since u-boot would boot that first. A card that already is a
    carrier only gets its FIP refreshed. It refuses to touch a card with a
    mounted partition, and other disks are only touched on the board itself
    (devicetree `compatible`).

  Either way it copies the patched GRUB (`grubEfi`) over Talos' `grub-install`
  output, and the DTB to the EFI partition (where u-boot's EFI loader picks it
  up via `fdtfile`). Table-driven tests cover the GPT, carrier and
  boot-partition logic against real go-blockdevice tables; `buildGoModule` runs
  them on the native build.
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
  the structure the board actually boots — a bare FIP+MBR image never did. The
  installer writes the same layout to the microSD on a USB install, so this is
  the fallback for preparing a card by hand. Pure, built in CI.
- `grubEfi` — a GRUB arm64-efi `BOOTAA64.efi`, the same GRUB 2.14 and module
  set Talos' `grub-install` uses, plus `siderolabs/pkgs`' grub patches and a
  `part_gpt` patch that falls back to the backup GPT header. It also embeds an
  early config that finds the BOOT partition by filesystem label
  (`search --label BOOT`) instead of a fixed `(hd0,gpt3)`, so it boots the
  system on whatever disk it lives on — needed when u-boot and the system are on
  different disks (the USB layout), and backward-compatible with single microSD.
  The overlay installer copies it over Talos' own `grub-install` output. Pure,
  built in CI (`grub/grub.nix`).
- `flashCard` — `odroid-c4-flash`: writes the Talos image to a microSD card and
  lays out the single-microSD GPT in place (relocates the primary header, writes
  the FIP at sector 1, moves the backup GPT to the card's end). Pure to build,
  needs a card to run (x86-64 only, as it embeds the `uboot` FIP).
- `buildImage` / `publishInstaller` — like `sbc-raspberrypi`'s: drive
  Docker and Talos' `imager`. `buildImage` produces one disk image for every
  layout, and `publishInstaller` pushes one installer tag. Pure to build, not to
  run.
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

- `metal-arm64-odroid-c4.raw` — the Talos image: a standard GPT with the
  partition entries offset to leave room for the FIP, the patched GRUB and the
  DTB on its EFI partition. `odroid-c4-flash` finalises it for a single microSD
  card; written as-is to a USB disk, it boots from a u-boot carrier.
- `odroid-c4-u-boot-carrier.img` — the u-boot carrier microSD image
  (`carrierImage`), for preparing a carrier by hand; `odroid-c4-flash-carrier`
  finalises it (see below).

Pick a layout below. The single microSD card is the simplest (one card does
everything); the others keep u-boot off the system disk. Either way, first boot
comes up in Talos' maintenance mode; apply a machine config the normal Talos
way. The installer works out the layout from the install disk, so moving
between layouts is just installing to a different disk.

### Single microSD card (u-boot and Talos on one card)

```bash
sudo odroid-c4-flash _out/metal-arm64-odroid-c4.raw /dev/sdX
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

A node booted from a Talos image counts as installed on that disk (Talos finds
its META partition there), so it provisions that disk and never installs to
another one, whatever the machine config's disk selector says. So the layouts
below that keep Talos off the microSD start by writing Talos to its disk
directly; the installer then maintains the layout on every upgrade. (The
`sbc-rockchip` overlay's installer SD, which boots Talos without a META
partition so it does install elsewhere, could do the same here.)

### u-boot in eMMC boot0, Talos on the eMMC (needs an eMMC module)

The BootROM checks the eMMC's main area, then its boot0 partition, before
the microSD card. boot0 can't be written from a USB eMMC adapter, so the first
boot borrows a u-boot carrier:

1. Write `metal-arm64-odroid-c4.raw` to the eMMC module (e.g. with
   Hardkernel's USB adapter), and the u-boot carrier to a microSD card with
   `odroid-c4-flash-carrier /dev/sdX`.
2. Boot with both inserted; u-boot from the microSD boots Talos from the
   eMMC. Apply the machine config.
3. Run `talosctl upgrade` once with the installer image (see Upgrading), even
   for the same Talos version. With the eMMC as the install disk, the installer
   lays it out as one disk: the FIP at sector 1 of the main area with the GPT
   relocated, and u-boot in the boot1 and boot0 partitions.
4. Remove the microSD card. Later upgrades update both again whenever u-boot
   changes. Not yet tried on hardware.

### u-boot on microSD, Talos on USB (USB is the system disk)

```bash
odroid-c4-flash-carrier /dev/sdX                                            # microSD: u-boot carrier
dd if=_out/metal-arm64-odroid-c4.raw of=/dev/sdY bs=4M conv=fsync status=progress  # USB: Talos
```

The USB disk keeps a **standard GPT** (primary header at LBA 1; its entries
just start at LBA 4097) because the FIP isn't on it; it lives on the microSD.
The BootROM can't boot from USB itself, so u-boot comes up from the microSD,
scans the USB drive and boots Talos from it, in maintenance mode on first
boot; apply the machine config (the pool's
`diskSelector: disk.transport == "usb"`). Every upgrade runs the installer with
the USB disk as the install disk, which keeps the microSD a carrier: it
refreshes the FIP whenever u-boot changes, and replaces a card that holds
anything else (such as a Talos install, which u-boot would boot first) with a
fresh carrier, unless one of its partitions is mounted.

Override `TALOS_VERSION`, `OUT_DIR`, or `REGISTRY_PORT` as environment
variables if you need a different pin than `package.nix`'s defaults.

## Upgrading

Same as `sbc-raspberrypi` (see its README): `talosctl upgrade` needs an
installer image with the overlay baked in, and Image Factory can't serve a
self-built overlay. CI runs `publishInstaller` on every push to `main` that
touches `patches/`, which pushes one tag for every layout:

```bash
talosctl upgrade --nodes <node-ip> \
  --image ghcr.io/nicklasfrahm-dev/images/talos-installer/odroid-c4:1.14.9
```

The `-sd` tag earlier versions published for the single-microSD layout is no
longer updated; upgrade those nodes with the unsuffixed tag. Upgrades don't
repartition, so a USB disk installed with an earlier, unoffset GPT keeps it.
Override the destination with `ODROID_C4_INSTALLER_IMAGE`.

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
- **A USB install needs a microSD card.** With no card to carry u-boot it
  fails rather than leave the board unbootable; the eMMC isn't used as a
  carrier for a USB disk.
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
