# siderolabs/sbc-raspberrypi

Upstream: https://github.com/siderolabs/sbc-raspberrypi — the Talos overlay
for Raspberry Pi (and RevolutionPi) SBCs.

`package.nix` has four outputs:

- `installer` — just the patched `rpi_generic` Go binary. A plain, pure Nix
  derivation.
- `hybridizeImage` — a function that fixes an *existing* Talos disk image's
  MBR. Also pure, but needs an image to operate on (there isn't one until
  `buildImage` below makes one).
- `buildImage` / `publishInstaller` — these two actually drive Docker and
  Talos's own `imager` to produce something real: a flashable disk image,
  and the installer image Talos's upgrade path needs, respectively. They're
  still built by Nix (`nix-build -A buildImage`, no network, pure,
  shellcheck-verified at build time — this is what `patches/ci.nix` already
  checks on every PR, no separate CI workflow needed), but *running* the
  result isn't pure: it needs `docker` on `PATH` and talks to the network
  and an ephemeral local registry it starts. That's an intentional
  trade-off, not an oversight — see Known issues for why this doesn't try
  to be a from-scratch Nix reimplementation of `imager` instead.

## Quickstart

```bash
nix-build -A buildImage -E '
  let pkgs = import (fetchTarball {
    url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
    sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
  }) { };
  in pkgs.callPackage ./patches/siderolabs/sbc-raspberrypi/package.nix { }
'
./result/bin/sbc-raspberrypi-build-image
```

Requires `nix` and `docker` (with `buildx`) on your `PATH`. Verified
end-to-end in this repo's own dev environment, start to finish, against the
real upstream images (not mocked). Running it:

1. Splices the already-built `installer` binary into upstream's published
   `sbc-raspberrypi` overlay image (no need to rebuild u-boot/firmware/dtb —
   see Known issues for why that'd be a much bigger undertaking, and when
   it would stop being optional).
2. Pushes the patched overlay to a throwaway local registry it starts.
3. Runs `ghcr.io/siderolabs/imager`, Talos's own image builder, against that
   overlay, to produce a real Talos disk image.
4. Hybridizes that image's MBR (the same fix `hybridizeImage` is, inlined
   here directly rather than making a second `nix-build` call at runtime
   — see `package.nix`).

Output: `$OUT_DIR/metal-arm64-pi3bplus.raw` (default `./_out`). Flash it —

```bash
dd if=_out/metal-arm64-pi3bplus.raw of=/dev/sdX bs=4M status=progress conv=fsync
```

(or Raspberry Pi Imager's "Use custom image", or balenaEtcher) — insert the
SD card into the Pi 3B+ and power it on. First boot comes up in Talos's
maintenance mode; apply a machine config the normal Talos way
(`talosctl apply-config --insecure -n <node-ip> -f controlplane.yaml`) — that
part is unrelated to anything in this directory.

Override `TALOS_VERSION`, `OUT_DIR`, or `REGISTRY_PORT` as environment
variables if you need a different pin than `package.nix`'s defaults.

## Upgrading

`talosctl upgrade` doesn't take a disk image — it takes an **installer**
container image, and for an overlay/SBC board that installer has to be
built with the overlay baked in (same requirement as Quickstart's disk
image, different `imager` output kind). As of Talos 1.14, `imager` is also
the only way to get one: `ghcr.io/siderolabs/installer` is no longer
published, and upgrades go through either a schematic ID on Talos's hosted
Image Factory, or a self-built installer image.

Image Factory is not an option here for the same reason as Quickstart: its
schematic's `overlay:` block only accepts an official overlay by name, not
our patched image.

Run `publishInstaller` whenever this directory changes or `TALOS_VERSION`
bumps — it builds and pushes to:

```
ghcr.io/nicklasfrahm-dev/platform/images/siderolabs/sbc-raspberrypi:v1.14.7
```

```bash
nix-build -A publishInstaller -E '
  let pkgs = import (fetchTarball {
    url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
    sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
  }) { };
  in pkgs.callPackage ./patches/siderolabs/sbc-raspberrypi/package.nix { }
'
./result/bin/sbc-raspberrypi-publish-installer
```

(tagged by `TALOS_VERSION`, matching `ghcr.io/siderolabs/imager`'s own tag —
re-running it with a bumped `TALOS_VERSION` publishes a new tag; re-running
it for the same Talos version, e.g. after a `config.txt` patch change,
overwrites that tag. Override the destination with
`SBC_RASPBERRYPI_INSTALLER_IMAGE` if you don't want the default above.)

This isn't wired into CI as a publish step — nothing currently pushes this
automatically on merge. Run it yourself when you need a new tag published.

Point `talosctl upgrade` or a machine config at the tag it pushes:

```bash
talosctl upgrade --nodes <node-ip> \
  --image ghcr.io/nicklasfrahm-dev/platform/images/siderolabs/sbc-raspberrypi:v1.14.7
```

```yaml
machine:
  install:
    image: ghcr.io/nicklasfrahm-dev/platform/images/siderolabs/sbc-raspberrypi:v1.14.7
```

Internally this runs the exact same splice as `buildImage`, then
`imager`'s `installer` output kind instead of `image` — verified to produce
a real, pushable Talos installer image (`/bin/installer` entrypoint,
`alpha.talos.dev/version` label). One thing the upstream docs' example
command glossed over, confirmed by actually running this: the resulting
tar embeds the *base* installer's own name
(`ghcr.io/siderolabs/installer-base:<version>`), not a name of your
choosing, so the script does `docker load` + `docker tag` before pushing —
plain `crane push` onto a custom tag, as the docs show, does not work.

**`config.txt` changes are not preserved across upgrades.** Talos's own
docs state this explicitly for `rpi_generic`: "Customizations to
`config.txt` are not preserved automatically during upgrades... Changing
`config.txt` on a running system is not supported. To apply any changes,
you must generate new installation media." Since `0001-rpi3-reclaim-gpu-mem.patch`
*is* a `config.txt` change, every upgrade has to go through a freshly built
installer image carrying it — there's no way to apply just the patch to an
already-running node.

Talos upgrades otherwise behave the same as on any other platform: an A/B
scheme with automatic rollback on boot failure, and a `kexec` reboot rather
than a full firmware boot (unless SecureBoot is enabled, which the stock
`rpi_generic` overlay doesn't use).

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
   does, via `sgdisk --hybrid`. Verified against a *real* `imager`-produced
   Talos image (not just a synthetic fixture): the hybridized MBR's entry 1
   exactly matches the real EFI partition's start LBA and size, typed
   `0x0c`, with the `0xEE` protective entry placed second, not first.

## Known issues / limitations

- **Unverified on real hardware:** `sgdisk` derives the hybridized entry's
  MBR type byte from the GPT type (Talos's boot partition is typed as an EFI
  System Partition, so `sgdisk` would write `0xEF`), but Raspberry Pi
  firmware has historically expected `0x0c` (FAT32, LBA), as stock Raspberry
  Pi OS images use. `hybridizeImage` forces that byte to `0x0c`; if a given
  firmware revision turns out to accept `0xEF` directly, dropping that step
  is harmless. Everything about the Nix/MBR logic itself is now verified
  (correct bytes against a real `imager`-produced image; a failed `sgdisk`
  hybridization — which can report failure on stderr while still exiting
  0 — is caught); what's unverified is only whether real Pi 3B+ firmware
  needs exactly `0x0c`, which needs a physical board to confirm.
- **Not an issue, investigated anyway:** the same old GitHub report that
  flagged the boot problem above also mentioned the Pi 3B+'s onboard
  USB-Ethernet chip not working. That chip uses the `lan78xx` driver, which
  is already compiled directly into the kernel (`CONFIG_USB_LAN78XX=y` in
  `siderolabs/pkgs`'s `kernel/build/config-arm64`, not even as a module) —
  nothing to patch or ship as a system extension.
- **The installer binary's architecture is counter-intuitive.** It ends up
  inside an arm64-platform OCI image, but `imager` actually *executes* it
  as part of assembling the disk image — on whatever machine runs `imager`,
  not on the Pi. Confirmed by testing both ways: a cross-compiled aarch64
  build made `imager` fail with "exec format error" on an amd64 host; a
  native build worked and produced a correct image end to end. If you run
  `buildImage`/`publishInstaller` on an arm64 machine, `installer` in
  `package.nix` will correctly build native arm64 automatically — nothing
  to change.
- **Scope:** upstream builds this repo's u-boot, device-tree and firmware
  artifacts out-of-tree via Docker/`bldr` (see its `Pkgfile`) — rebuilding
  those with Nix would mean cross-compiling u-boot and a Linux kernel, well
  beyond what this patch needs. We only rebuild the one Go binary our patch
  touches, and splice it into upstream's already-published overlay image
  rather than rebuilding that image from scratch. If a future patch needs to
  touch firmware/u-boot/dtb, that splicing trick won't cover it and this
  directory would need to shell out to upstream's own Docker/`bldr`
  pipeline instead.
- **Talos's Image Factory (factory.talos.dev) was considered and ruled
  out** as a way to serve this patched overlay: it only serves overlay
  images it already knows about via its own `overlayManifest` discovery
  (the hosted instance's schematic format has no field for an arbitrary
  self-hosted overlay image). A self-hosted Image Factory instance *can* be
  pointed at a custom `artifacts.core.components.overlayManifest`, but that
  means building and hosting your own overlay-manifest OCI artifact in the
  same shape as upstream's `siderolabs/overlays` — a meaningfully bigger
  undertaking than `buildImage`/`publishInstaller`, which were enough for
  what this patch needs.
- **`buildImage`/`publishInstaller` are pure to build, not to run.** Nix
  builds them deterministically (no network, shellcheck-verified — this is
  what `patches/ci.nix` already checks on every PR), but *running* the
  resulting script needs `docker` on `PATH` and talks to the network and a
  local registry it starts. Producing the real disk image or installer
  image needs Talos's own `imager`, which is a container, not something
  this reimplements in Nix — that's a deliberate boundary, not a gap to
  close later (see Scope above).
