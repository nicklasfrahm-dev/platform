# siderolabs/sbc-raspberrypi

Upstream: https://github.com/siderolabs/sbc-raspberrypi — the Talos overlay
for Raspberry Pi (and RevolutionPi) SBCs.

`package.nix` does **not** produce a flashable image by itself. It returns:

- `installer` — just the patched `rpi_generic` Go binary that Talos's own
  image-building pipeline (`imager`) embeds as the Pi-model-specific
  installer. Confirmed by extracting the real published
  `ghcr.io/siderolabs/sbc-raspberrypi:v0.3.0` image: it ships this exact
  binary at `/installers/rpi_generic`, alongside u-boot/firmware/dtb that
  our patch doesn't touch.
- `hybridizeImage` — a function that takes an *already-built* Talos disk
  image and returns a copy with a fixed-up MBR. It has nothing to operate
  on until `imager` has produced one.

Getting an actual bootable image means feeding `installer`'s output into
Talos's own `imager`, then feeding *that* output into `hybridizeImage`. The
Quickstart below is the whole chain, commands included.

## Quickstart

All commands assume you're at the repo root and have `nix` and `docker`
available.

**1. Build the patched installer.**

```bash
nix-build -E '
  let
    pkgs = import (fetchTarball {
      url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
      sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
    }) { };
  in
  (pkgs.callPackage ./patches/siderolabs/sbc-raspberrypi/package.nix { }).installer
'
```

This produces `./result/bin/rpi_generic` — an **aarch64** binary (it runs on
the Talos node itself during install, not on whatever machine builds it;
confirmed against the real published image above). It is not a flashable
image yet.

**2. Splice it into upstream's published overlay image.**

Upstream's `sbc-raspberrypi` image bundles u-boot, firmware, dtb *and* this
installer binary for every board profile, built via its own Docker/`bldr`
pipeline (see Scope below for why we don't reproduce that in Nix). Since our
patch only changes this one binary, there's no need to rebuild the whole
image — copy the patched binary over the stock one instead:

```bash
mkdir -p /tmp/sbc-splice && cp ./result/bin/rpi_generic /tmp/sbc-splice/
cat > /tmp/sbc-splice/Dockerfile <<'EOF'
FROM ghcr.io/siderolabs/sbc-raspberrypi:v0.3.0
COPY rpi_generic /installers/rpi_generic
EOF
docker buildx build --platform linux/arm64 \
  -t <your-registry>/sbc-raspberrypi-patched:v0.3.0-pi3bplus \
  --push \
  /tmp/sbc-splice
```

(Verified: the resulting image's `/installers/rpi_generic` is byte-identical
to `./result/bin/rpi_generic`, while `rpi_5` and `revpi_generic` are
untouched.) `--push` needs a registry you control — `imager` below pulls
this image itself, it doesn't read your local Docker daemon's images.

**3. Run Talos's `imager` against your patched overlay.**

Adapted from
[the official "Raspberry Pi overlay with Imager" example](https://docs.siderolabs.com/talos/latest/platform-specific-installations/boot-assets/#example-raspberry-pi-overlay-with-imager)
(not independently re-run in this repo — match `ghcr.io/siderolabs/imager`'s
tag to the Talos version you're installing):

```bash
mkdir -p _out
docker run --rm -t \
  -v "$PWD/_out:/out" \
  ghcr.io/siderolabs/imager:v1.14.7 \
  rpi_generic \
  --arch arm64 \
  --overlay-image <your-registry>/sbc-raspberrypi-patched:v0.3.0-pi3bplus \
  --overlay-name=rpi_generic
```

This writes `_out/metal-arm64.raw.xz`.

**4. Hybridize the MBR.**

```bash
xz -d -k _out/metal-arm64.raw.xz
nix-build -E '
  let
    pkgs = import (fetchTarball {
      url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
      sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
    }) { };
  in
  (pkgs.callPackage ./patches/siderolabs/sbc-raspberrypi/package.nix { }).hybridizeImage {
    image = ./_out/metal-arm64.raw;
  }
'
```

`./result` is now the image with a hybrid MBR.

**5. Flash and boot.**

```bash
dd if=./result of=/dev/sdX bs=4M status=progress conv=fsync
```

(or Raspberry Pi Imager's "Use custom image", or balenaEtcher). Insert the
SD card into the Pi 3B+ and power it on. First boot comes up in Talos's
maintenance mode; apply a machine config the normal Talos way
(`talosctl apply-config --insecure -n <node-ip> -f controlplane.yaml`) — that
part is unrelated to anything in this directory.

## Motivation

Running Talos on a Raspberry Pi 3B+ specifically runs into two problems
`rpi_generic`'s generic profile doesn't account for:

1. **`gpu_mem` is too high for a 1 GiB board.** `config.txt` always reserves
   32 MiB of RAM for the GPU, regardless of model. On boards with several
   GiB of RAM that's noise; on the Pi 3 family (3B, 3B+, 3A+, CM3), which
   top out at 1 GiB, it's a meaningfully larger fraction of what's left for
   Kubernetes/Talos. `0001-rpi3-reclaim-gpu-mem.patch` adds a `[pi3]`-scoped
   override dropping it to 16 MiB (the firmware minimum), without touching
   any other board profile.

2. **Talos images aren't bootable on a Pi 3B+ at all via SD card.** This is
   the bigger problem, and it isn't in `sbc-raspberrypi`'s source. Every
   Talos disk image is partitioned with GPT by `siderolabs/go-blockdevice`,
   which has no legacy-MBR support at all — it only ever writes a
   *protective* MBR (a single `0xEE` entry spanning the whole disk, per the
   GPT spec). The Pi 3 generation's GPU boot ROM, unlike the Pi 4/5's, can
   only read a legacy MBR to find the first-stage FAT boot partition; it
   can't parse GPT. A protective-only MBR has no real partition entry it
   recognizes, so it finds nothing to load — matching reports of Talos on Pi
   3 showing no HDMI signal at all (siderolabs/talos#6583).

   The fix is a "hybrid MBR": real MBR partition entries mirroring the GPT
   for just the boot partition, while the GPT stays authoritative for
   everything else. Because the partitioning happens in Talos's imager, in a
   different repo, this can't be a source patch to `sbc-raspberrypi` — it has
   to operate on the already-built disk image. That's what `hybridizeImage`
   does, via `sgdisk --hybrid`, confirmed byte-for-byte correct against a
   synthetic GPT fixture (real MBR entry #1 for the boot partition, matching
   its actual start LBA and size; the `0xEE` protective entry placed second,
   not first).

## Known issues / limitations

- **Unverified on real hardware:** `sgdisk` derives the hybridized entry's
  MBR type byte from the GPT type (Talos's boot partition is typed as an EFI
  System Partition, so `sgdisk` would write `0xEF`), but Raspberry Pi
  firmware has historically expected `0x0c` (FAT32, LBA), as stock Raspberry
  Pi OS images use. `hybridizeImage` forces that byte to `0x0c`; if a given
  firmware revision turns out to accept `0xEF` directly, dropping that step
  is harmless. The Nix logic itself is verified (correct bytes, and a failed
  `sgdisk` hybridization — which can report failure on stderr while still
  exiting 0 — is now caught); what's unverified is only whether real Pi 3B+
  firmware needs exactly `0x0c`.
- **Not an issue, investigated anyway:** the same old GitHub report that
  flagged the boot problem above also mentioned the Pi 3B+'s onboard
  USB-Ethernet chip not working. That chip uses the `lan78xx` driver, which
  is already compiled directly into the kernel (`CONFIG_USB_LAN78XX=y` in
  `siderolabs/pkgs`'s `kernel/build/config-arm64`, not even as a module) —
  nothing to patch or ship as a system extension.
- **Scope:** upstream builds this repo's u-boot, device-tree and firmware
  artifacts out-of-tree via Docker/`bldr` (see its `Pkgfile`) — rebuilding
  those with Nix would mean cross-compiling u-boot and a Linux kernel, well
  beyond what this patch needs. We only rebuild the one Go binary our patch
  touches, and splice it into upstream's already-published overlay image
  (Quickstart step 2) rather than rebuilding that image from scratch. If a
  future patch needs to touch firmware/u-boot/dtb, that splicing trick won't
  cover it and this directory would need to shell out to upstream's own
  Docker/`bldr` pipeline instead.
- **Three separate toolchains, not one `nix build`:** Nix only covers steps
  1 and 4 of the Quickstart. Steps 2–3 need Docker and Talos's own `imager`
  image. This directory doesn't (yet) wrap that into one command.
