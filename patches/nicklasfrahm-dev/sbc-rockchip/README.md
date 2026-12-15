# nicklasfrahm-dev/sbc-rockchip

A Talos SBC overlay for the FriendlyElec NanoPi R5S (Rockchip RK3568) that
can run Talos from an NVMe SSD, with u-boot on the eMMC, as well as from the
eMMC or an SD card alone. Upstream's
[siderolabs/sbc-rockchip](https://github.com/siderolabs/sbc-rockchip) has a
`nanopi-r5s` overlay, but it can only boot from the disk Talos is installed on.
The BootROM can't load u-boot from NVMe, and upstream's u-boot and GRUB can't
boot Talos from it either. This overlay fixes both.

The installer picks the layout from the install disk:

- **The eMMC or an SD card: one disk.** u-boot goes at sector 64 of the
  install disk, as upstream does.
- **Anything else on the board, i.e. NVMe or USB: split.** The eMMC becomes a
  u-boot carrier, and an SD card's partition tables are erased.

The split boot chain:

```
BootROM -> eMMC sector 64: u-boot (no partition table on the eMMC)
        -> boot order mmc1 (SD) -> mmc0 (eMMC, nothing to boot) -> nvme
        -> GRUB from the NVMe ESP -> search --label BOOT -> Talos on the NVMe
```

Three things make that work:

- **u-boot sees the NVMe.** The M.2 slot is wired to `pcie3x2`, whose PHY
  (`CONFIG_PHY_ROCKCHIP_SNPS_PCIE3`) mainline's `nanopi-r5s-rk3568_defconfig`
  leaves out. `uboot` adds it.
- **GRUB finds its partition.** Talos' `grub-install` hardcodes
  `(hd0,gpt3)`, and u-boot lists the eMMC before the NVMe. The overlay
  installer copies the label-search GRUB from `../sbc-amlogic/grub` over it
  (the same fix the ODROID-C4 USB layout needed).
- **Nothing bootable comes before the NVMe.** u-boot tries the SD card and the
  eMMC first. So on a split install the overlay installer erases both GPT
  copies on the eMMC and writes u-boot at sector 64, and erases the SD card's
  GPTs, removing a Talos SD card the node may have booted from. It does this on
  every install and upgrade, only writes the regions that differ, and refuses
  to touch a disk with a mounted partition.

Unlike the ODROID-C4, no GPT relocation is needed: the RK3568 BootROM reads
u-boot from sector 64 (32 KiB), past the GPT's 34 sectors.

`package.nix` has these outputs:

- `installerAmd64` / `installerArm64`: the overlay installer
  (`installers/nanopi-r5s/src`), on the same overlay API and `go.mod` as
  `sbc-amlogic`. It uses upstream's 10 MiB partition offset and puts the DTB
  on the ESP, plus the label-search GRUB. On a single-disk install it writes
  u-boot at sector 64 of the install disk, as upstream does. On a split one it
  prepares the eMMC and SD card as above. It only touches disks other than the
  install disk on a NanoPi R5S (devicetree `compatible`), so never under
  `imager`.
- `uboot`: mainline u-boot (nixpkgs' default version), configured like
  nixpkgs' `ubootNanoPiR5S` plus the PCIe 3.0 PHY, built with Rockchip's TPL
  and BL31 from [rkbin](https://github.com/rockchip-linux/rkbin). Installs
  `u-boot-rockchip.bin`.
- `grubEfi`: `sbc-amlogic`'s label-search GRUB, unchanged.
- `carrierImage`: a 16 MiB eMMC image with u-boot at sector 64 and no
  partition table, for writing the eMMC by hand (`flashCarrier`).
- `buildImage` / `publishInstaller`: like `sbc-amlogic`'s. They drive Docker
  and Talos' `imager` to produce `metal-arm64-nanopi-r5s.raw` and push the
  installer image.

## Quickstart

```bash
nix-build -A buildImage -E '
  let pkgs = import ./patches/nixpkgs.nix;
  in pkgs.callPackage ./patches/nicklasfrahm-dev/sbc-rockchip/package.nix { }
'
./result/bin/nanopi-r5s-build-image
```

Output in `$OUT_DIR` (default `./_out`):

- `metal-arm64-nanopi-r5s.raw`: the Talos image. It carries u-boot at sector
  64, so `dd` it to an SD card to boot from that alone, or straight to the
  NVMe.
- `nanopi-r5s-u-boot-carrier.img`: the eMMC u-boot carrier.

## Moving a node to eMMC u-boot + NVMe Talos

Start from a node booted off an SD card (any Talos image, in maintenance mode)
with the installer image published (see Upgrading).

1. Apply a machine config that installs to the NVMe with this overlay's
   installer, e.g. an `UnattendedInstallConfig` with
   `installer.image: ghcr.io/nicklasfrahm-dev/images/talos-installer/nanopi-r5s:1.14.8`
   and `provisioning.diskSelector.match: disk.transport == "nvme"`. Talos
   overwrites the NVMe's partition table. The overlay installer writes Talos
   to the NVMe, erases the eMMC's partition tables and writes u-boot to it, and
   erases the SD card's partition tables.
2. The node reboots. The BootROM loads u-boot from the eMMC, which finds
   nothing on the SD card or the eMMC and boots Talos from the NVMe. Verify
   with `talosctl get systemdisk` (`nvme0n1`). The SD card can stay in or come
   out.

If the installer finds the SD card in use, the install fails without writing
anything to the SD card or the eMMC; remove the card and install again.

If the installer can't write the eMMC (for example, because the node doesn't
boot), write it from any Linux on the board with
`nanopi-r5s-flash-carrier /dev/mmcblk1` (the `flashCarrier` output). It erases
the eMMC's partition tables and writes the carrier.

## Upgrading

`talosctl upgrade` needs an installer image with the overlay baked in, and
Image Factory can't serve a self-built overlay. CI runs `publishInstaller` on
every push to `main` that touches `patches/`:

```bash
talosctl upgrade --nodes <node-ip> \
  --image ghcr.io/nicklasfrahm-dev/images/talos-installer/nanopi-r5s:1.14.8
```

Override the destination with `NANOPI_R5S_INSTALLER_IMAGE`. Every upgrade
runs the overlay installer, which keeps the eMMC's u-boot in sync with the
installer image. It skips the write when nothing changed. Upgrading with
upstream's Image Factory installer would put the stock `(hd0,gpt3)` GRUB
back and break the NVMe boot.

## Known issues / limitations

- **Not yet booted on hardware.** The installer's eMMC and GRUB handling is
  covered by `go test`. u-boot's NVMe boot through `pcie3x2` is untested on
  the board.
- **Debugging needs a UART adapter.** u-boot logs only to the 3-pin debug
  header (`ttyS2`, 1500000 baud).
- **A split install takes over the eMMC and the SD card.** The installer
  erases their partition tables whenever Talos goes on the NVMe (or USB), so
  anything stored there is lost. A single-disk install leaves the other disks
  alone, but the BootROM still tries the eMMC first, so a bootable eMMC wins
  over an SD-card install.
- **u-boot isn't covered by Talos' A/B rollback.** A rollback returns Talos to
  the old version, but u-boot on the eMMC stays new. If an eMMC write is
  interrupted, the BootROM falls back to the SD card, so a Talos SD card
  recovers the board.
- **The rkbin blobs are Rockchip proprietary** (nixpkgs labels the repo
  `unfreeRedistributableFirmware`). They're fetched directly, so `ci.nix`
  builds `uboot` without `allowUnfree`. Keep that in mind before publishing
  the u-boot images anywhere public.
