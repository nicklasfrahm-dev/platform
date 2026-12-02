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
  `go.mod`/`go.sum` as `sbc-allwinner`'s `pine64` installer). It copies the
  DTB to the EFI
  partition, where u-boot's EFI loader picks it up via `fdtfile`, and writes
  u-boot to the install disk's eMMC boot1 and boot0 partitions, if it has
  them (see Motivation and Upgrading). A table-driven test covers that
  logic; `buildGoModule` runs it on the native build.
- `profiles/odroid-c4` — the `imager` profile, with `bootloader: grub` like
  every upstream SBC profile.

`package.nix` has these outputs:

- `installerAmd64` / `installerArm64` — the installer binary for each arch,
  for the same reason as `sbc-raspberrypi`'s (`imager` runs one and embeds
  the other).
- `uboot` — mainline u-boot (nixpkgs' default version) built with
  `odroid-c4_defconfig`, signed into an Amlogic FIP image
  (`u-boot.bin.sd.bin`) with the blobs from
  [LibreELEC/amlogic-boot-fip](https://github.com/LibreELEC/amlogic-boot-fip),
  the same way Armbian and LibreELEC do.
- `ubootSdImage` — a 4 MiB microSD image holding nothing but u-boot: an
  MBR without partitions, the FIP from sector 1 onwards. Pure, built in CI.
- `buildImage` / `publishInstaller` — like `sbc-raspberrypi`'s: drive
  Docker and Talos' `imager` to produce a flashable Talos disk image, and the
  installer image upgrades need. Pure to build, not to run. Unlike
  `sbc-raspberrypi`, there's no upstream overlay image to splice into, so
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

- `metal-arm64-odroid-c4.raw` — a stock GPT Talos disk image.
- `odroid-c4-u-boot-sd.img` — the u-boot-only microSD image
  (`ubootSdImage`).

u-boot and Talos can't live on the same disk (see Motivation), so pick one
of the two layouts below. Either way, first boot comes up in Talos'
maintenance mode; apply a machine config the normal Talos way.

### u-boot in eMMC boot0, Talos on the eMMC (needs an eMMC module)

The BootROM checks the eMMC's main area, then its boot0 partition, before
the microSD card, so u-boot can live in boot0, outside any partition table.
boot0 can't be written from a USB eMMC adapter, so the first boot borrows the
microSD image:

1. Flash `metal-arm64-odroid-c4.raw` to the eMMC module (e.g. with
   Hardkernel's USB adapter), and `odroid-c4-u-boot-sd.img` to a microSD
   card.
2. Boot with both inserted; u-boot from the microSD boots Talos from the
   eMMC. Apply the machine config.
3. Run `talosctl upgrade` once with the installer image (see Upgrading),
   even for the same Talos version. The overlay installer writes u-boot to
   the eMMC's boot1 and boot0 partitions.
4. Remove the microSD card. Later upgrades update both again whenever
   u-boot changes.

### u-boot on microSD, Talos on USB

```bash
dd if=_out/odroid-c4-u-boot-sd.img of=/dev/sdX bs=4M conv=fsync
dd if=_out/metal-arm64-odroid-c4.raw of=/dev/sdY bs=4M status=progress conv=fsync
```

Put the microSD card in the board and attach the USB drive. u-boot scans
the USB drive and boots Talos from it. Upgrades leave the microSD card
alone; updating u-boot means reflashing it.

Override `TALOS_VERSION`, `OUT_DIR`, or `REGISTRY_PORT` as environment
variables if you need a different pin than `package.nix`'s defaults.

## Upgrading

Same as `sbc-raspberrypi` (see its README): `talosctl upgrade` needs an
installer image with the overlay baked in, and Image Factory can't serve a
self-built overlay. CI runs `publishInstaller` on every push to `main` that
touches `patches/`, which pushes to:

```
ghcr.io/nicklasfrahm-dev/platform/images/nicklasfrahm-dev/sbc-amlogic/odroid-c4:v1.14.7
```

```bash
talosctl upgrade --nodes <node-ip> \
  --image ghcr.io/nicklasfrahm-dev/platform/images/nicklasfrahm-dev/sbc-amlogic/odroid-c4:v1.14.7
```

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

**A single microSD card with both u-boot and Talos can't work**, and
neither can the hybrid-MBR fix `sbc-raspberrypi` uses for the Pi 3. The
Amlogic BootROM loads the FIP image (BL2, the DDR firmware, BL31 and
u-boot, ~1.2 MiB) from sector 1 of the SD card (u-boot's
`doc/board/amlogic/boot-flow.rst`). Sector 1 is where the GPT header lives,
and everything after it up to the first partition overlaps the GPT
partition entries. The Pi 3's problem was only the MBR; here the GPT itself
collides with the bootloader, and Talos can't do without GPT:

- **GRUB can't find its partition.** Talos' arm64 GRUB image is built with
  only `part_gpt` and a fixed `(hd0,gpt3)/grub` prefix, and GRUB 2.14's
  `part_gpt` only ever reads the primary header (sectors 1/2/4/8 for
  `EFI PART`), never the backup.
- **Talos would overwrite u-boot at runtime.** go-blockdevice (v2.0.32)
  writes the primary header to LBA 1 and its entries from LBA 2 every time
  Talos changes the partition table, e.g. when it creates EPHEMERAL on first
  boot. `PartitionOptions.Offset` (`WithSkipLBAs`) only moves the entries,
  not the header.
- **Linux would ignore the backup GPT** without `gpt` on the kernel command
  line.
- **sd-boot isn't an option**, as it needs writable EFI variables, which
  u-boot doesn't provide at runtime. siderolabs doesn't support it on SBCs
  (siderolabs/talos#14799).

So u-boot goes somewhere no partition table touches: the eMMC's boot0
hardware partition (checked by the BootROM after the eMMC's main area, which
holds a GPT header rather than a FIP), or a microSD card of its own. The
Talos disk is then a plain, unmodified GPT image.

## Known issues / limitations

- **Not verified on hardware yet.** Everything up to the disk image is
  built and checked: u-boot compiles and signs, the microSD image carries
  the FIP byte-for-byte from sector 1, the installer answers `get-options`,
  and `buildImage` produces a Talos image with a clean GPT, the DTB at
  `dtb/amlogic/meson-sm1-odroid-c4.dtb` on the EFI partition and
  `console=ttyAML0,115200` in `grub.cfg`. Nothing has been booted on a real
  ODROID-C4.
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
- **USB boot goes through the board's VL817 hub**, which u-boot has to
  power up through `usb2_phy1`'s `phy-supply`. `odroid-c4_defconfig`
  enables USB and the meson64 boot targets include `usb`, but this path
  isn't tested.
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
