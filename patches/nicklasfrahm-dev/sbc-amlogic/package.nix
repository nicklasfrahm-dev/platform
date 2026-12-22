{
  lib,
  stdenv,
  buildGoModule,
  pkgsCross,
  callPackage,
  fetchFromGitHub,
  runCommand,
  writeShellApplication,
  coreutils,
  gzip,
  util-linux,
  xz,
}:

# See README.md in this directory for why each of these exists.
let
  version = "0.1.0";
  # The Talos release these artifacts are built against (ghcr.io/siderolabs/
  # imager's tag), the siderolabs/pkgs version it is built from (its kernel
  # image ships the DTB, the same way upstream's overlays source theirs) and
  # the installer's vendorHash. up's PatchUpgrade task keeps them current,
  # see ../../README.md.
  inherit (lib.importJSON ../talos.json) talosVersion pkgsVersion vendorHashes;
  # Where `publishInstaller` pushes to. Override at runtime with
  # ODROID_C4_INSTALLER_IMAGE if you don't want this one.
  installerImage = "ghcr.io/nicklasfrahm-dev/images/talos-installer/odroid-c4";

  # Signed Amlogic BL2/BL30/BL31 blobs and the x86-64-only signing tool.
  amlogicBootFip = fetchFromGitHub {
    owner = "LibreELEC";
    repo = "amlogic-boot-fip";
    rev = "c592f26d9927719ec68096538dc19b1cf4d031c2";
    hash = "sha256-PNZhsr3ZPXCDihq+iVsigrN9rRD5Ad7c18n8Vv4jTyk=";
  };

  # imager pulls the overlay twice: for its own arch, to run the installer
  # while assembling a disk image, and for arm64, to embed it in the
  # installer image that Talos runs on the board during install and upgrade.
  # An amd64-only overlay builds a working disk image but an installer image
  # that fails with "exec format error" mid-upgrade, so both arches are
  # built, natively when the build machine matches and cross-compiled
  # otherwise. A plain GOARCH in `env` doesn't work - nixpkgs' Go setup hook
  # resets it.
  goFor = {
    amd64 = if stdenv.buildPlatform.isx86_64 then buildGoModule else pkgsCross.gnu64.buildGoModule;
    arm64 =
      if stdenv.buildPlatform.isAarch64 then
        buildGoModule
      else
        pkgsCross.aarch64-multiplatform.buildGoModule;
  };

  mkInstaller =
    arch:
    goFor.${arch} {
      pname = "sbc-amlogic-odroid-c4-installer";
      inherit version;

      src = ./installers/odroid-c4/src;
      vendorHash = vendorHashes."sbc-amlogic/installers/odroid-c4/src";

      env.CGO_ENABLED = 0;

      # Force Go's internal linker. nixpkgs' cross toolchain otherwise links
      # externally through the cross gcc even with CGO off, producing a
      # binary that needs libc.so.6 at a /nix/store loader path - which
      # doesn't exist on a Talos node. Internal + CGO off is fully static.
      ldflags = [ "-linkmode=internal" ];

      meta = {
        description = "Talos SBC overlay installer for the Hardkernel ODROID-C4";
        homepage = "https://github.com/nicklasfrahm-dev/platform/tree/main/patches/nicklasfrahm-dev/sbc-amlogic";
        license = lib.licenses.mpl20;
        mainProgram = "odroid-c4";
      };
    };

  installers = {
    amd64 = mkInstaller "amd64";
    arm64 = mkInstaller "arm64";
  };

  # Mainline u-boot, signed into an Amlogic FIP image the same way
  # amlogic-boot-fip's build-fip.sh does, with BL33 LZ4-compressed as in
  # u-boot's own doc/board/amlogic/odroid-c4.rst.
  uboot = pkgsCross.aarch64-multiplatform.buildUBoot {
    defconfig = "odroid-c4_defconfig";
    # Power the ODROID-C4's VL817 USB hub 5V rail early so u-boot can enumerate
    # and boot from a USB disk (the 4 Type-A ports hang off that hub). See the
    # patch header and README (USB layout).
    extraPatches = [ ./uboot/0001-odroid-c4-power-usb-hub-regulator.patch ];
    filesToInstall = [ "fip-out/u-boot.bin.sd.bin" ];
    postBuild = ''
      cp -r ${amlogicBootFip}/odroid-c4 fip
      chmod -R u+w fip
      patchShebangs fip/blx_fix.sh
      mkdir fip-out fip-tmp
      make -C fip -f ${amlogicBootFip}/g12a.inc BL33="$PWD/u-boot.bin" O="$PWD/fip-out" TMP="$PWD/fip-tmp" COMPRESS_LZ4=1
    '';
    extraMeta = {
      # aml_encrypt_g12a is a statically linked x86-64 binary.
      broken = !stdenv.buildPlatform.isx86_64;
      platforms = [ "aarch64-linux" ];
    };
  };

  # The odroid-c4-validation tool, built here for its `carrier` subcommand (the
  # rest of it is a `go test` harness). `carrier` writes an imager-shaped GPT -
  # entries at LBA 4097, one empty ESP, no OS - the same geometry as the proven
  # single-microSD card minus the Talos partitions. See validation/main.go.
  carrierTool = buildGoModule {
    pname = "odroid-c4-carrier-tool";
    inherit version;
    src = ./validation;
    vendorHash = "sha256-c6/+RiWPhnFWrqHUreV/XrdUAttmyvJwKpPnmhW7sow=";
    env.CGO_ENABLED = 0;
    # The test files shell out to flash/single-sd-gpt.sh and qemu; only the
    # carrier binary is wanted here, so don't run them at build time.
    doCheck = false;
    meta.mainProgram = "odroid-c4-validation";
  };

  # A microSD u-boot carrier for the USB (off-disk-bootloader) layout: a full
  # GPT with the FIP at sector 1 and no OS, so the Amlogic BootROM loads u-boot,
  # which then boots Talos from the USB system disk. Unlike a bare FIP+MBR image,
  # this carries a real (relocated) GPT - the structure the board actually boots
  # (the bare-MBR variant never booted on hardware). flashCarrier finalises it on
  # the card (relocate + FIP + backup GPT at the card end), like flashCard does
  # for a Talos image; this is the pre-flash, standard-GPT form.
  carrierImage = runCommand "odroid-c4-u-boot-carrier.img" { } ''
    ${lib.getExe carrierTool} carrier "$out"
  '';

  # Builds the overlay image from scratch (there is no upstream one to
  # splice into) for both arches, and publishes it as one multi-arch
  # manifest to a throwaway local registry (started here) for `imager` to
  # pull. Not a Nix derivation - needs docker and the network.
  #
  # Caller must set a trap cleaning up $workdir and $registry_container
  # itself - a second `trap ... EXIT` here would silently replace the
  # caller's instead of adding to it.
  buildOverlay = ''
    workdir="$(mktemp -d)"

    docker run -d --name "$registry_container" -p "127.0.0.1:$registry_port:5000" registry:2 >/dev/null
    # 127.0.0.1, not localhost: `docker manifest` resolves localhost to ::1
    # first, and this registry only listens on IPv4.
    overlay_image="127.0.0.1:$registry_port/sbc-amlogic-odroid-c4:${version}"

    build_arch() {
      local arch="$1" bin="$2"
      mkdir -p "$workdir/$arch"
      cp "$bin" "$workdir/$arch/odroid-c4"
      cp ${uboot}/u-boot.bin.sd.bin "$workdir/$arch/"
      cp ${grubEfi}/BOOTAA64.efi "$workdir/$arch/"
      cp ${./profiles/odroid-c4/odroid-c4.yaml} "$workdir/$arch/odroid-c4.yaml"
      # The DTB and GRUB image are arm64 artifacts for both arches' images,
      # hence the constant --platform buildx would otherwise warn about.
      printf '%s\n' \
        "# check=skip=FromPlatformFlagConstDisallowed" \
        "FROM --platform=linux/arm64 ghcr.io/siderolabs/kernel:${pkgsVersion} AS kernel" \
        "FROM scratch" \
        "COPY --from=kernel /dtb/amlogic/meson-sm1-odroid-c4.dtb /artifacts/arm64/dtb/amlogic/meson-sm1-odroid-c4.dtb" \
        "COPY u-boot.bin.sd.bin /artifacts/arm64/u-boot/odroid-c4/u-boot.bin.sd.bin" \
        "COPY BOOTAA64.efi /artifacts/arm64/grub/odroid-c4/BOOTAA64.efi" \
        "COPY odroid-c4.yaml /profiles/odroid-c4.yaml" \
        "COPY odroid-c4 /installers/odroid-c4" \
        >"$workdir/$arch/Dockerfile"
      docker buildx build --provenance=false --platform "linux/$arch" \
        -t "$overlay_image-$arch" --load "$workdir/$arch"
      docker push "$overlay_image-$arch"
    }
    build_arch amd64 "${lib.getExe installers.amd64}"
    build_arch arm64 "${lib.getExe installers.arm64}"

    docker manifest rm "$overlay_image" >/dev/null 2>&1 || true
    docker manifest create --insecure "$overlay_image" "$overlay_image-amd64" "$overlay_image-arm64"
    docker manifest push --insecure "$overlay_image"
  '';
  # A GRUB arm64-efi BOOTAA64.efi that falls back to the backup GPT header, for
  # the single-microSD layout. The overlay installer copies it over Talos'
  # grub-install output. See grub/grub.nix.
  grubEfi = callPackage ./grub/grub.nix { };
in
{
  inherit uboot grubEfi carrierImage;

  # Plain derivations, so `ci.nix` builds (and cross-compiles) both.
  installerAmd64 = installers.amd64;
  installerArm64 = installers.arm64;

  # Produces the Talos disk image and a copy of the u-boot carrier image. The
  # image is a standard GPT with the partition entries offset to leave room for
  # the FIP, carrying the patched GRUB and the DTB on its EFI partition. flashCard
  # finalises it for a single microSD card (relocates the GPT, writes the FIP at
  # sector 1); written as-is to a USB disk, it boots from the u-boot carrier.
  buildImage = writeShellApplication {
    name = "odroid-c4-build-image";
    runtimeInputs = [ xz ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      out_dir="$(mkdir -p "''${OUT_DIR:-$PWD/_out}" && cd "''${OUT_DIR:-$PWD/_out}" && pwd)"
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="odroid-c4-build-registry-$$"
      workdir=""
      trap '[ -n "$workdir" ] && rm -rf "$workdir"; docker rm -f "$registry_container" >/dev/null 2>&1 || true' EXIT

      echo "==> Building the overlay image"
      ${buildOverlay}

      echo "==> Running Talos's imager"
      docker run --rm -t --network host \
        -v "$out_dir:/out" \
        "ghcr.io/siderolabs/imager:$talos_version" \
        odroid-c4 \
        --arch arm64 \
        --overlay-image "$overlay_image" \
        --overlay-name=odroid-c4
      xz -d -f "$out_dir/metal-arm64.raw.xz"
      mv -f "$out_dir/metal-arm64.raw" "$out_dir/metal-arm64-odroid-c4.raw"

      install -m 0644 ${carrierImage} "$out_dir/odroid-c4-u-boot-carrier.img"

      echo
      echo "Done:"
      echo "  Talos:  $out_dir/metal-arm64-odroid-c4.raw          (microSD: flash with odroid-c4-flash; USB: dd as-is)"
      echo "  u-boot: $out_dir/odroid-c4-u-boot-carrier.img     (microSD u-boot carrier for a USB system disk; flash with odroid-c4-flash-carrier)"
    '';
  };

  # Flashes a Talos image to a microSD card and lays it out for single-microSD
  # boot: relocates the GPT primary header clear of the FIP, writes the signed
  # FIP at sector 1, and moves the backup GPT to the card's real last LBA. The
  # imager can't do this (it runs the overlay installer before the image is
  # partitioned), so it happens here. See flash/single-sd-gpt.sh.
  flashCard = writeShellApplication {
    name = "odroid-c4-flash";
    runtimeInputs = [
      coreutils
      gzip
      util-linux
    ];
    text = ''
      if [ "$#" -ne 2 ]; then
        echo "usage: odroid-c4-flash <image> <device>" >&2
        echo "  <image>  a metal-arm64-odroid-c4.raw built by buildImage" >&2
        echo "  <device> the microSD card, e.g. /dev/sdX (written in full)" >&2
        exit 2
      fi

      image="$1"
      device="$2"

      echo "==> Writing $image to $device"
      dd if="$image" of="$device" bs=4M conv=fsync status=progress

      echo "==> Laying out the single-microSD GPT and FIP on $device"
      bash ${./flash/single-sd-gpt.sh} "$device" ${uboot}/u-boot.bin.sd.bin

      echo
      echo "Done. $device is ready for the ODROID-C4."
    '';
  };

  # Flashes the u-boot carrier (carrierImage) to a microSD card for the USB
  # layout: writes the standard-GPT carrier, then relocates the GPT, writes the
  # FIP at sector 1 and moves the backup GPT to the card's real last LBA - the
  # same finalise as flashCard, but onto a carrier with no OS. The card then
  # boots u-boot, which falls through to the USB system disk. See
  # flash/single-sd-gpt.sh.
  flashCarrier = writeShellApplication {
    name = "odroid-c4-flash-carrier";
    runtimeInputs = [
      coreutils
      gzip
      util-linux
    ];
    text = ''
      if [ "$#" -ne 1 ]; then
        echo "usage: odroid-c4-flash-carrier <device>" >&2
        echo "  <device> the microSD u-boot carrier, e.g. /dev/sdX (written in full)" >&2
        exit 2
      fi

      device="$1"

      echo "==> Writing the u-boot carrier to $device"
      dd if=${carrierImage} of="$device" bs=4M conv=fsync status=progress

      echo "==> Laying out the carrier GPT and FIP on $device"
      bash ${./flash/single-sd-gpt.sh} "$device" ${uboot}/u-boot.bin.sd.bin

      echo
      echo "Done. $device is a u-boot carrier; boot Talos from the USB system disk."
    '';
  };

  # Publishes the installer image (what machine.install.image / talosctl
  # upgrade --image need) to installerImage above, tagged by Talos version
  # without its leading `v`. One image serves every layout: the installer picks
  # single-microSD or USB-plus-carrier from the install disk.
  publishInstaller = writeShellApplication {
    name = "odroid-c4-publish-installer";
    runtimeInputs = [ ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      image="''${ODROID_C4_INSTALLER_IMAGE:-${installerImage}}:''${talos_version#v}"
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="odroid-c4-publish-registry-$$"
      workdir=""
      trap '[ -n "$workdir" ] && rm -rf "$workdir"; docker rm -f "$registry_container" >/dev/null 2>&1 || true' EXIT

      echo "==> Building the overlay image"
      ${buildOverlay}

      echo "==> Building and pushing the installer image"
      docker run --rm -t --network host \
        -v "$workdir:/out" \
        "ghcr.io/siderolabs/imager:$talos_version" \
        installer \
        --arch arm64 \
        --overlay-image "$overlay_image" \
        --overlay-name=odroid-c4
      docker load -i "$workdir/installer-arm64.tar"
      docker tag "ghcr.io/siderolabs/installer-base:$talos_version" "$image"
      docker push "$image"

      echo
      echo "Published: $image"
    '';
  };
}
