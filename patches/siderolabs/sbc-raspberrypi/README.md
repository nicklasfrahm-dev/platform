# siderolabs/sbc-raspberrypi

Upstream: https://github.com/siderolabs/sbc-raspberrypi — the Talos overlay
for Raspberry Pi (and RevolutionPi) SBCs. Its `rpi_generic` profile targets
"all Pi models before Pi 5" generically, but running Talos on a Raspberry Pi
3B+ specifically runs into two problems that generic profile doesn't account
for.

## What's patched, and why

1. **`gpu_mem` is too high for a 1 GiB board.** `config.txt` always reserves
   32 MiB of RAM for the GPU, regardless of model. On boards with several
   GiB of RAM that's noise; on the Pi 3 family (3B, 3B+, 3A+, CM3), which
   top out at 1 GiB, it's a meaningfully larger fraction of what's left for
   Kubernetes/Talos. `0001-rpi3-reclaim-gpu-mem.patch` adds a `[pi3]`-scoped
   override dropping it to 16 MiB (the firmware minimum), without touching
   any other board profile.

2. **Talos images aren't bootable on a Pi 3B+ at all via SD card.** This is
   the real blocker, and it isn't in `sbc-raspberrypi`'s source. Every Talos
   disk image is partitioned with GPT by `siderolabs/go-blockdevice`, which
   has no legacy-MBR support at all — it only ever writes a *protective* MBR
   (a single `0xEE` entry spanning the whole disk, per the GPT spec). The Pi
   3 generation's GPU boot ROM, unlike the Pi 4/5's, can only read a legacy
   MBR to find the first-stage FAT boot partition; it can't parse GPT. A
   protective-only MBR has no real partition entry it recognizes, so it
   finds nothing to load — matching reports of Talos on Pi 3 showing no HDMI
   signal at all (siderolabs/talos#6583).

   The fix is a "hybrid MBR": real MBR partition entries mirroring the GPT
   for just the boot partition, while the GPT stays authoritative for
   everything else. Because the partitioning happens in Talos's imager, in a
   different repo, this can't be a source patch to `sbc-raspberrypi` — it has
   to operate on the already-built disk image. That's what the
   `hybridizeImage` output of `package.nix` does, via `sgdisk --hybrid`.

   Caveat, unverified on real hardware: `sgdisk` derives the hybridized
   entry's MBR type byte from the GPT type (Talos's boot partition is typed
   as an EFI System Partition, so `sgdisk` would write `0xEF`), but
   Raspberry Pi firmware has historically expected `0x0c` (FAT32, LBA), as
   stock Raspberry Pi OS images use. `hybridizeImage` forces that byte to
   `0x0c`; if a given firmware revision turns out to accept `0xEF` directly,
   dropping that step is harmless.

## Investigated, turned out not to be an issue

The same old GitHub report that flagged the boot problem above also
mentioned the Pi 3B+'s onboard USB-Ethernet chip not working. That chip uses
the `lan78xx` driver, which is already compiled directly into the kernel
(`CONFIG_USB_LAN78XX=y` in `siderolabs/pkgs`'s `kernel/build/config-arm64`,
not even as a module) — nothing to patch or ship as a system extension.

## Scope

Upstream builds this repo's u-boot, device-tree and firmware artifacts
out-of-tree via Docker/`bldr` (see its `Pkgfile`); only the Go-based overlay
installer (`installers/rpi_generic/src`) is self-contained enough to build
with Nix. Producing a flashable Talos image still needs upstream's own
pipeline — this patched installer binary slots in at `installers/rpi_generic`
in place of the stock one, and `hybridizeImage` runs on the pipeline's final
disk image.
