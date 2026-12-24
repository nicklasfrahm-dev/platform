# nicklasfrahm-dev/sbc-rockchip

A Talos SBC overlay for the FriendlyElec NanoPi R5S (Rockchip RK3568) that
can run Talos from an NVMe SSD with u-boot on the SD card, as well as from an
SD card alone. Upstream's
[siderolabs/sbc-rockchip](https://github.com/siderolabs/sbc-rockchip) has a
`nanopi-r5s` overlay, but it can only boot from the disk Talos is installed on.
The BootROM can't load u-boot from NVMe, and upstream's u-boot and GRUB can't
boot Talos from it either. This overlay fixes both. It doesn't use the eMMC,
apart from clearing any bootloader on it (see below).

The installer picks the layout from the install disk:

- **An SD card: one disk.** u-boot goes at sector 64 of the install disk, as
  upstream does.
- **Anything else on the board, i.e. NVMe or USB: split.** The SD card becomes
  a u-boot carrier: u-boot at sector 64 and no partition table.

The split boot chain:

```
BootROM -> SD card sector 64: u-boot (no partition table on the card)
        -> boot order mmc1 (SD, nothing to boot) -> nvme -> usb
        -> GRUB from the NVMe ESP -> search --label BOOT -> Talos on the NVMe
```

Three things make that work:

- **u-boot sees the NVMe.** The M.2 slot is wired to `pcie3x2`, whose PHY
  (`CONFIG_PHY_ROCKCHIP_SNPS_PCIE3`) mainline's `nanopi-r5s-rk3568_defconfig`
  leaves out. `uboot` adds it.
- **Nothing bootable comes before the NVMe.** u-boot tries the SD card first.
  So on a split install the overlay installer erases both GPT copies on the
  card, removing the Talos the node may have booted from, and writes u-boot at
  sector 64. It does this on every install and upgrade, only writes the regions
  that differ, and refuses to touch a card with a mounted partition. `uboot`
  also sets the boot order to `mmc1 nvme usb` (SD card, NVMe, USB), so u-boot
  never boots whatever the eMMC (`mmc0`) holds.
- **Our u-boot runs at all.** The BootROM checks the eMMC before the SD card,
  so a bootloader on the eMMC (e.g. from a vendor or Ubuntu image) runs
  instead of the SD card's u-boot. So a split install also zeroes the eMMC from
  sector 64 up to its first partition (at most 16 MiB), which holds the
  idbloader and u-boot.itb. The eMMC's partition tables and partitions are
  left alone.
- **GRUB finds its partition.** Talos' `grub-install` hardcodes
  `(hd0,gpt3)`, and u-boot lists the MMC disks before the NVMe. The overlay
  installer copies the label-search GRUB from `../sbc-amlogic/grub` over it
  (the same fix the ODROID-C4 USB layout needed).

Unlike the ODROID-C4, no GPT relocation is needed: the RK3568 BootROM reads
u-boot from sector 64 (32 KiB), past the GPT's 34 sectors.

`package.nix` has these outputs:

- `installerAmd64` / `installerArm64`: the overlay installer
  (`installers/nanopi-r5s/src`), on the same overlay API and
  `talos/pkg/machinery` version as `sbc-amlogic`. It uses upstream's 10 MiB partition offset and puts the DTB
  on the ESP, plus the label-search GRUB. On a single-disk install it writes
  u-boot at sector 64 of the install disk, as upstream does. On a split one it
  prepares the SD card as above. It only touches disks other than the install
  disk on a NanoPi R5S (devicetree `compatible`), so never under `imager`. On
  the eMMC it only clears the bootloader area, and it refuses the eMMC as an
  install disk, since u-boot doesn't boot from it.
- `uboot`: mainline u-boot (nixpkgs' default version), configured like
  nixpkgs' `ubootNanoPiR5S` plus the PCIe 3.0 PHY and the boot order above,
  built with Rockchip's TPL and BL31 from
  [rkbin](https://github.com/rockchip-linux/rkbin). Installs
  `u-boot-rockchip.bin`.
- `grubEfi`: `sbc-amlogic`'s label-search GRUB, unchanged.
- `carrierImage`: a 16 MiB SD card image with u-boot at sector 64 and no
  partition table, for writing the carrier by hand (`flashCarrier`).
- `buildImage` / `publishInstaller`: like `sbc-amlogic`'s. They drive Docker
  and Talos' `imager` to produce `metal-arm64-nanopi-r5s.raw` and the installer
  SD (see below), and push the installer image.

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
  64, so `dd` it to an SD card to run Talos from that card alone.
- `nanopi-r5s-installer-sd.img`: the installer SD, for putting Talos on the
  NVMe (see below).
- `nanopi-r5s-u-boot-carrier.img`: the SD card u-boot carrier.

## Moving a node to SD card u-boot + NVMe Talos

A board booted from `metal-arm64-nanopi-r5s.raw` counts as installed on its
SD card (Talos finds its META partition there), so it provisions the card and
never installs to the NVMe, whatever the machine config's disk selector says.
The first install to the NVMe therefore boots from the installer SD instead:
u-boot at sector 64 and one FAT partition with Talos' kernel and initramfs,
the DTB and an `extlinux.conf` with the overlay's kernel args, but no META
partition. Talos runs from the initramfs in maintenance mode, not installed,
like a PXE boot. u-boot boots the kernel directly (`booti`), not through EFI:
Talos' installer picks systemd-boot whenever `/sys/firmware/efi` exists, which
fails without writable EFI variables, and GRUB otherwise. Since `booti` can't
load the EFI zboot kernel Talos ships, `buildImage` unpacks its raw `Image`.

1. Write the installer SD to a card and boot the board from it:
   `dd if=_out/nanopi-r5s-installer-sd.img of=/dev/sdX bs=4M conv=fsync`.
2. Apply a machine config that installs to the NVMe with this overlay's
   installer, e.g. an `UnattendedInstallConfig` with
   `installer.image: ghcr.io/nicklasfrahm-dev/images/talos-installer/nanopi-r5s:<talos>`
   (`<talos>` is `talosVersion` in `../talos.json` without its `v`)
   and `provisioning.diskSelector.match: disk.transport == "nvme"`. Talos
   overwrites the NVMe's partition table and installs to it. The overlay
   installer then erases the card's partition tables, keeping u-boot at
   sector 64, which makes the installer SD the u-boot carrier.
3. The node reboots. The BootROM loads u-boot from the card, which finds
   nothing to boot on it and boots Talos from the NVMe. Verify with
   `talosctl get systemdisk` (`nvme0n1`). Keep the card in: it is the
   bootloader.

If the installer finds the card in use, the install fails without writing
anything to it. If an install fails after partitioning the NVMe, wipe it
(`talosctl reset --wipe-mode all`) before booting the installer SD again:
Talos counts a disk with a META partition as installed. To set the disks up by hand instead, write the carrier with
`nanopi-r5s-flash-carrier /dev/sdX` (the `flashCarrier` output) and `dd`
`metal-arm64-nanopi-r5s.raw` to the NVMe (e.g. in a USB enclosure).

## Upgrading

`talosctl upgrade` needs an installer image with the overlay baked in, and
Image Factory can't serve a self-built overlay. CI runs `publishInstaller` on
every push to `main` that touches `patches/`. `<talos>` is `talosVersion` in
`../talos.json` without its `v`:

```bash
talosctl upgrade --nodes <node-ip> \
  --image ghcr.io/nicklasfrahm-dev/images/talos-installer/nanopi-r5s:<talos>
```

Override the destination with `NANOPI_R5S_INSTALLER_IMAGE`. Every upgrade
runs the overlay installer, which keeps the SD card's u-boot in sync with the
installer image. It skips the write when nothing changed. Upgrading with
upstream's Image Factory installer would put the stock `(hd0,gpt3)` GRUB
back and break the NVMe boot.

## Known issues / limitations

- **Booted on a real NanoPi R5S.** nanopir5s-0001 runs Talos from its NVMe:
  the BootROM loads this u-boot (2026.10) from the SD card, which boots GRUB
  from the NVMe (`BOOT_IMAGE=/B/vmlinuz`), and the node joined the cluster.
  The installer's SD card, eMMC and GRUB handling is also covered by
  `go test`.
- **A bootloader on the eMMC wins until a split install clears it.** The RK3568
  BootROM checks the eMMC before the SD card, so a board with a bootloader on
  its eMMC runs that one, not this u-boot, even when booting the installer SD
  (it usually boots the card's contents anyway, which hides this; the boards
  here shipped with Armbian's u-boot 2023.10 on the eMMC). The installer clears
  it during the split install, so the reboot after it is the first to run this
  u-boot. `/proc/device-tree/chosen/u-boot,version` shows which one booted.
- **NVMe and PCIe power saving is off.** The Kingston NV1 drives in these
  boards dropped off the bus with it on (the kernel's "controller is down" with
  `read /dev/nvme0n1: input/output error`), which failed the install and left
  Talos unable to place STATE. The overlay's kernel args add
  `nvme_core.default_ps_max_latency_us=0 pcie_aspm=off`, at the cost of some
  idle power for the NVMe and the 2.5G NICs.
- **Warm reboots used to hang in U-Boot.** After a warm reset (`talosctl
  reboot`, the reboot after an upgrade) the NVMe's PCIe link could still be up
  from the previous kernel. Mainline U-Boot then skipped the #PERST reset and
  hung enumerating the drive, so the board stayed dark until power-cycled.
  `uboot/0001-pci-pcie_dw_rockchip-reset-the-endpoint-on-warm-boot.patch`
  always resets the endpoint and uses the vendor U-Boot's longer PCIe delays,
  adding about a second per PCIe link to boot.
- **Debugging needs a UART adapter.** u-boot logs only to the 3-pin debug
  header (`ttyS2`, 1500000 baud).
- **A split install takes over the SD card.** The installer erases its
  partition tables whenever Talos goes on the NVMe (or USB), so anything stored
  there is lost.
- **u-boot isn't covered by Talos' A/B rollback.** A rollback returns Talos to
  the old version, but u-boot on the SD card stays new. If an SD card write is
  interrupted, reflash the carrier by hand.
- **The rkbin blobs are Rockchip proprietary** (nixpkgs labels the repo
  `unfreeRedistributableFirmware`). They're fetched directly, so `ci.nix`
  builds `uboot` without `allowUnfree`. Keep that in mind before publishing
  the u-boot images anywhere public.
