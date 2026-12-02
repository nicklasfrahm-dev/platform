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
  # The Talos release these artifacts are built against. Keep in sync with
  # ghcr.io/siderolabs/imager's tag.
  talosVersion = "v1.14.7";
  # The siderolabs/pkgs version that Talos release is built from
  # (pkg/machinery/gendata/data/pkgs in siderolabs/talos). Its kernel image
  # ships the DTB, the same way upstream's overlays source theirs.
  pkgsVersion = "v1.14.0-66-ga1a4897";
  # Where `publishInstaller` pushes to. Override at runtime with
  # ODROID_C4_INSTALLER_IMAGE if you don't want this one.
  installerImage = "ghcr.io/nicklasfrahm-dev/platform/images/nicklasfrahm-dev/sbc-amlogic/odroid-c4";

  # Signed Amlogic BL2/BL30/BL31 blobs and the x86-64-only signing tool.
  amlogicBootFip = fetchFromGitHub {
    owner = "LibreELEC";
    repo = "amlogic-boot-fip";
    rev = "c592f26d9927719ec68096538dc19b1cf4d031c2";
    hash = "sha256-PNZhsr3ZPXCDihq+iVsigrN9rRD5Ad7c18n8Vv4jTyk=";
  };

  # Same reasoning as sbc-raspberrypi's package.nix: imager pulls the
  # overlay for its own arch (to run the installer) and for arm64 (to embed
  # it in the installer image), so both arches are built, natively when the
  # build machine matches and cross-compiled otherwise.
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
      vendorHash = "sha256-9I93UUBj+AB59npSvZ/Lj7VGMXcigVVGkah0BnjZRjk=";

      env.CGO_ENABLED = 0;

      # Fully static on both arches, see sbc-raspberrypi's package.nix.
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

  # A microSD card image holding nothing but u-boot: an MBR without
  # partitions, with the FIP from sector 1 onwards. u-boot then boots Talos
  # from another disk. The first partition offset Armbian uses (4 MiB) is
  # kept as the image size, well above the FIP's size.
  ubootSdImage = runCommand "odroid-c4-u-boot-sd.img" { } ''
    fip=${uboot}/u-boot.bin.sd.bin
    if [ "$(stat -c %s "$fip")" -gt $(( 4 * 1024 * 1024 )) ]; then
      echo "$fip doesn't fit into 4 MiB" >&2
      exit 1
    fi

    truncate -s 4M "$out"
    # The first 440 bytes are the MBR's boot code area; the disk signature
    # and partition table after it are left alone.
    dd if="$fip" of="$out" bs=1 count=440 conv=notrunc status=none
    dd if="$fip" of="$out" bs=512 skip=1 seek=1 conv=notrunc status=none
    printf '\x55\xaa' | dd of="$out" bs=1 seek=510 count=2 conv=notrunc status=none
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
  inherit uboot ubootSdImage grubEfi;

  # Plain derivations, so `ci.nix` builds (and cross-compiles) both.
  installerAmd64 = installers.amd64;
  installerArm64 = installers.arm64;

  # Produces a Talos disk image (normal GPT, the patched GRUB and DTB on its EFI
  # partition) and a copy of the u-boot-only microSD image next to it. For the
  # single-microSD layout the image is finalised by flashCard, not here.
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
      install -m 0644 ${ubootSdImage} "$out_dir/odroid-c4-u-boot-sd.img"

      echo
      echo "Done:"
      echo "  Talos:  $out_dir/metal-arm64-odroid-c4.raw (eMMC, USB or microSD)"
      echo "  u-boot: $out_dir/odroid-c4-u-boot-sd.img (microSD only)"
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

  # Publishes the installer image (what machine.install.image /
  # talosctl upgrade --image actually need) to installerImage above,
  # tagged by Talos version. Also what writes u-boot to eMMC boot0/boot1.
  publishInstaller = writeShellApplication {
    name = "odroid-c4-publish-installer";
    runtimeInputs = [ ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      image="''${ODROID_C4_INSTALLER_IMAGE:-${installerImage}}:$talos_version"
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="odroid-c4-publish-registry-$$"
      workdir=""
      trap '[ -n "$workdir" ] && rm -rf "$workdir"; docker rm -f "$registry_container" >/dev/null 2>&1 || true' EXIT

      echo "==> Building the overlay image"
      ${buildOverlay}

      echo "==> Building the installer image with Talos's imager"
      docker run --rm -t --network host \
        -v "$workdir:/out" \
        "ghcr.io/siderolabs/imager:$talos_version" \
        installer \
        --arch arm64 \
        --overlay-image "$overlay_image" \
        --overlay-name=odroid-c4

      echo "==> Pushing $image"
      docker load -i "$workdir/installer-arm64.tar"
      docker tag "ghcr.io/siderolabs/installer-base:$talos_version" "$image"
      docker push "$image"

      echo
      echo "Published: $image"
    '';
  };
}
