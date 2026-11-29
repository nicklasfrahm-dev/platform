# siderolabs/sbc-raspberrypi

Upstream: https://github.com/siderolabs/sbc-raspberrypi — the Talos overlay
for Raspberry Pi (and RevolutionPi) SBCs.

`package.nix` has these outputs:

- `installerAmd64` / `installerArm64` — just the patched `rpi_generic` Go
  binary, statically linked, for each arch (see Known issues for why both
  are needed). Plain, pure Nix derivations.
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
- `installersWithDashboard { }` / `buildDebugImage { }` — **local debugging
  only, never built in CI.** The same as the installers/`buildImage`, plus
  `0003`, which re-enables Talos's on-node dashboard (upstream disables it
  on this overlay). They're functions rather than derivations so
  `patches/ci.nix` skips them, and nothing CI does build references them.
  See Debugging below.

**All of this is now verified against real hardware, not just in a
sandbox**: a patched image built with `buildImage`, flashed to a Pi 3B+,
boots Talos, brings up its onboard Ethernet, gets a DHCP lease, and is
reachable with `talosctl`.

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

1. Splices the already-built installer binaries into the matching arch of
   upstream's published `sbc-raspberrypi` overlay image, as one multi-arch
   image (no need to rebuild u-boot/firmware/dtb —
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

### Debugging

For a board that boots but you can't reach over the network, build a debug
image with Talos's on-node dashboard enabled, so an HDMI monitor shows boot
stage, readiness, and network state directly:

```bash
nix-build -E '
  let pkgs = import (fetchTarball {
    url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
    sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
  }) { };
  in (pkgs.callPackage ./patches/siderolabs/sbc-raspberrypi/package.nix { }).buildDebugImage { }
'
./result/bin/sbc-raspberrypi-build-debug-image
```

Same output path and env vars as `buildImage`. This is for local debugging
only — don't flash it as a real node (see Known issues for the RAM cost),
and there's deliberately no debug variant of `publishInstaller`, so a
dashboard build can never end up as an upgrade image.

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

Running Talos on a Raspberry Pi 3B+ specifically runs into three problems
`rpi_generic`'s generic profile doesn't account for:

1. **USB — and therefore Ethernet — never comes up at all.** This was the
   big one: a board that boots fine (Talos's own dashboard shows
   `stage: maintenance`, `ready: true`) but with *no* USB device working,
   Ethernet and even a USB keyboard alike, because they all hang off the
   same controller. The firmware-shipped `bcm2710-rpi-3-b-plus.dtb` (the
   only Pi 3B+ devicetree `raspberrypi/firmware`'s release actually ships —
   confirmed directly in its `boot/` directory) never sets `dr_mode = "host"`
   on the SoC's dwc2 USB controller anywhere in its include chain. A newer,
   differently-named devicetree source (`bcm2837-rpi-3-b-plus.dts`, not
   shipped by the firmware release) does set it, via a dedicated
   `bcm283x-rpi-usb-host.dtsi` fragment — confirmed by diffing the two in
   `raspberrypi/linux` directly. Talos's kernel builds dwc2 as dual-role
   (`CONFIG_USB_DWC2_DUAL_ROLE=y`), so without an explicit `dr_mode`, the
   controller never activates as a host and nothing downstream ever
   enumerates. `0002-pi3-usb-host-mode.patch` adds the standard, official
   RPi overlay for exactly this (`dtoverlay=dwc2,dr_mode=host`, bundled as
   `dwc2.dtbo` in the firmware release already — no custom dtb needed)
   under `[pi3]`. **Verified on real hardware**: before this patch, no link
   LEDs at all and no USB device recognized on two different physical
   boards; after it, the onboard NIC (`enu1u1u1`) comes up, gets a real DHCP
   lease, and the node is reachable with `talosctl`.

2. **`gpu_mem` is too high for a 1 GiB board.** `config.txt` always reserves
   32 MiB of RAM for the GPU, regardless of model. On boards with several
   GiB of RAM that's noise; on the Pi 3 family (3B, 3B+, 3A+, CM3), which
   top out at 1 GiB, it's a meaningfully larger fraction of what's left for
   Kubernetes/Talos. `0001-rpi3-reclaim-gpu-mem.patch` adds a `[pi3]`-scoped
   override dropping it to 16 MiB (the firmware minimum), without touching
   any other board profile.

3. **Talos images aren't bootable on a Pi 3B+ at all via SD card.** This
   isn't in `sbc-raspberrypi`'s source either. Every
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
   does, via `sgdisk --hybrid`. **Verified on real hardware**, not just
   against a synthetic fixture or in isolation: the same image this produces
   is the one that booted successfully above.

## Known issues / limitations

- **The MBR type byte is proven to work, but only as the one combination
  tested.** `sgdisk` derives the hybridized entry's MBR type byte from the
  GPT type (Talos's boot partition is typed as an EFI System Partition, so
  `sgdisk` would write `0xEF`), but Raspberry Pi firmware has historically
  expected `0x0c` (FAT32, LBA), as stock Raspberry Pi OS images use.
  `hybridizeImage` forces that byte to `0x0c`, and *that* combination is now
  confirmed to boot on real Pi 3B+ hardware. Whether `0xEF` alone would also
  have worked was never tested — not worth finding out now that something
  works.
- **The onboard USB-Ethernet chip's own driver was never the problem.** The
  same old GitHub report that flagged the boot issue above also mentioned
  the Pi 3B+'s Ethernet not working, which pointed at the chip's `lan78xx`
  driver first. That driver is fine and was always compiled directly into
  the kernel (`CONFIG_USB_LAN78XX=y`, confirmed in `siderolabs/pkgs`'s
  `kernel/build/config-arm64`) — the actual blocker was the dwc2 USB host
  controller never activating at all (see Motivation #1), which just also
  happens to explain why Ethernet looked broken.
- **The on-node dashboard is debug-only (`buildDebugImage`), never the
  default and never in CI, because it isn't free on a 1 GiB board.** It's a genuine
  separate process, not a goroutine sharing `machined`'s memory, confined
  to its own cgroup with a hard 128 MiB memory cap
  (`CgroupDashboardMaxMemory` in Talos's `constants.go`) and a ~102.4 MiB
  soft `GOMEMLIMIT`. That's a ceiling, not a measured steady-state cost —
  no real RSS figure is documented anywhere in Talos's source, docs, or
  issue tracker — but up to ~12.5% of this board's total RAM is a real
  enough risk that it shouldn't be on by default on the one board in this
  repo where every MiB was worth patching for (`0001`). It's genuinely
  useful for debugging without network access, though, which is how
  `0002` above got found: `console=ttyAMA0,115200`/HDMI-only access made
  "is this even booting" hard to tell without it.
- **The overlay installer is needed for two architectures at once, so the
  spliced overlay is multi-arch.** `imager` pulls `--overlay-image` twice
  ([talos v1.14.7](https://github.com/siderolabs/talos/tree/v1.14.7/pkg/imager)):
  `imager.go` pulls it for `runtime.GOARCH` to *execute* it on the machine
  running `imager` while assembling a disk image, and `out.go` pulls it for
  the target arch (`arm64`) to *embed* it in the installer image, where
  Talos runs it on the Pi during install and upgrade. An earlier version of
  this directory built only the host's arch: `buildImage` worked, but
  `publishInstaller` produced an installer image whose
  `overlay/installers/default` was x86-64, which would have failed with
  `exec format error` on the node mid-upgrade. `package.nix` now builds
  `installerAmd64` and `installerArm64` (natively, or cross-compiled when
  the build machine differs) and publishes them as one manifest list, the
  same shape upstream's own overlay image has. Verified: the installer
  image embeds a static aarch64 binary, which answers `get-options`
  correctly under `qemu-aarch64`, and `buildImage` still produces a
  correctly hybridized disk image.
- **The cross-compiled installer has to be forced to link internally.**
  nixpkgs' cross Go toolchain otherwise links through the cross gcc even
  with `CGO_ENABLED=0`, producing a binary that needs `libc.so.6` via a
  `/nix/store/...` loader path that doesn't exist on a Talos node.
  `-linkmode=internal` makes both arches fully static, like upstream's.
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
