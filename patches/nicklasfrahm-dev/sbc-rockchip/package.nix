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
  util-linux,
  xz,
}:

# See README.md in this directory for why each of these exists.
let
  version = "0.1.0";
  # The Talos release these artifacts are built against. Keep in sync with
  # ghcr.io/siderolabs/imager's tag.
  talosVersion = "v1.14.8";
  # The siderolabs/pkgs version that Talos release is built from
  # (pkg/machinery/gendata/data/pkgs in siderolabs/talos). Its kernel image
  # ships the DTB, the same way upstream's overlays source theirs.
  pkgsVersion = "v1.14.0-70-g192ef25";
  # Where `publishInstaller` pushes to. Override at runtime with
  # NANOPI_R5S_INSTALLER_IMAGE if you don't want this one.
  installerImage = "ghcr.io/nicklasfrahm-dev/images/talos-installer/nanopi-r5s";

  # Rockchip's DDR init (TPL) and BL31 blobs, the same rev nixpkgs' rkbin
  # uses. Fetched directly rather than through `rkbin`, whose unfree license
  # would need allowUnfree in ci.nix.
  rkbin = fetchFromGitHub {
    owner = "rockchip-linux";
    repo = "rkbin";
    rev = "3e288fe814e059dd06833495f845cab04ac20a5c";
    hash = "sha256-CgGTTGsR0ptrCffYw6A1iujOeQHvVEywqtiqTnxsZjw=";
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
      pname = "sbc-rockchip-nanopi-r5s-installer";
      inherit version;

      src = ./installers/nanopi-r5s/src;
      vendorHash = "sha256-DcEn3lHpA7iLEDcCfw6rjWmEbtsC8IThiJXVaLB+s8E=";

      env.CGO_ENABLED = 0;

      # Fully static on both arches, see sbc-raspberrypi's package.nix.
      ldflags = [ "-linkmode=internal" ];

      meta = {
        description = "Talos SBC overlay installer for the FriendlyElec NanoPi R5S";
        homepage = "https://github.com/nicklasfrahm-dev/platform/tree/main/patches/nicklasfrahm-dev/sbc-rockchip";
        license = lib.licenses.mpl20;
        mainProgram = "nanopi-r5s";
      };
    };

  installers = {
    amd64 = mkInstaller "amd64";
    arm64 = mkInstaller "arm64";
  };

  # Mainline u-boot, as nixpkgs' ubootNanoPiR5S, plus:
  #   - the PCIe 3.0 PHY: the M.2 slot hangs off pcie3x2, and without the PHY
  #     driver u-boot can't see the NVMe it has to boot from.
  #   - a boot order of SD card (mmc1), NVMe, USB, skipping the eMMC (mmc0), so
  #     whatever the eMMC holds never boots ahead of the NVMe.
  # u-boot-rockchip.bin is idbloader.img and u-boot.itb in one image, written at
  # sector 64.
  uboot = pkgsCross.aarch64-multiplatform.buildUBoot {
    defconfig = "nanopi-r5s-rk3568_defconfig";
    extraConfig = ''
      CONFIG_PHY_ROCKCHIP_SNPS_PCIE3=y
      CONFIG_USE_PREBOOT=y
      CONFIG_PREBOOT="setenv boot_targets mmc1 nvme usb"
    '';
    env = {
      BL31 = "${rkbin}/bin/rk35/rk3568_bl31_v1.46.elf";
      ROCKCHIP_TPL = "${rkbin}/bin/rk35/rk3568_ddr_1056MHz_v1.26.bin";
    };
    filesToInstall = [ "u-boot-rockchip.bin" ];
    extraMeta.platforms = [ "aarch64-linux" ];
  };

  # The label-search GRUB from sbc-amlogic: nothing in it is board-specific.
  # See installers/nanopi-r5s/src/main.go for why the stock one doesn't boot
  # from the NVMe.
  grubEfi = callPackage ../sbc-amlogic/grub/grub.nix { };

  # A u-boot carrier for the SD card: u-boot at sector 64 and no partition
  # table, so u-boot finds nothing to boot on the card and moves on to the NVMe.
  # The overlay installer lays out the SD card the same way; this is the
  # fallback for writing it by hand (flashCarrier).
  carrierImage = runCommand "nanopi-r5s-u-boot-carrier.img" { } ''
    truncate -s 16M "$out"
    dd if=${uboot}/u-boot-rockchip.bin of="$out" bs=512 seek=64 conv=notrunc
  '';

  # Builds the overlay image from scratch (there is no upstream one with this
  # installer to splice into) for both arches, and publishes it as one
  # multi-arch manifest to a throwaway local registry (started here) for
  # `imager` to pull. Not a Nix derivation - needs docker and the network.
  #
  # Caller must set a trap cleaning up $workdir and $registry_container
  # itself - a second `trap ... EXIT` here would silently replace the
  # caller's instead of adding to it.
  buildOverlay = ''
    workdir="$(mktemp -d)"

    docker run -d --name "$registry_container" -p "127.0.0.1:$registry_port:5000" registry:2 >/dev/null
    # 127.0.0.1, not localhost: `docker manifest` resolves localhost to ::1
    # first, and this registry only listens on IPv4.
    overlay_image="127.0.0.1:$registry_port/sbc-rockchip-nanopi-r5s:${version}"

    build_arch() {
      local arch="$1" bin="$2"
      mkdir -p "$workdir/$arch"
      cp "$bin" "$workdir/$arch/nanopi-r5s"
      cp ${uboot}/u-boot-rockchip.bin "$workdir/$arch/"
      cp ${grubEfi}/BOOTAA64.efi "$workdir/$arch/"
      cp ${./profiles/nanopi-r5s/nanopi-r5s.yaml} "$workdir/$arch/nanopi-r5s.yaml"
      # The DTB and GRUB image are arm64 artifacts for both arches' images,
      # hence the constant --platform buildx would otherwise warn about.
      printf '%s\n' \
        "# check=skip=FromPlatformFlagConstDisallowed" \
        "FROM --platform=linux/arm64 ghcr.io/siderolabs/kernel:${pkgsVersion} AS kernel" \
        "FROM scratch" \
        "COPY --from=kernel /dtb/rockchip/rk3568-nanopi-r5s.dtb /artifacts/arm64/dtb/rockchip/rk3568-nanopi-r5s.dtb" \
        "COPY u-boot-rockchip.bin /artifacts/arm64/u-boot/nanopi-r5s/u-boot-rockchip.bin" \
        "COPY BOOTAA64.efi /artifacts/arm64/grub/nanopi-r5s/BOOTAA64.efi" \
        "COPY nanopi-r5s.yaml /profiles/nanopi-r5s.yaml" \
        "COPY nanopi-r5s /installers/nanopi-r5s" \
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
in
{
  inherit uboot grubEfi carrierImage;

  # Plain derivations, so `ci.nix` builds (and cross-compiles) both.
  installerAmd64 = installers.amd64;
  installerArm64 = installers.arm64;

  # Produces the Talos disk image and a copy of the SD card u-boot carrier
  # image. The disk image carries u-boot at sector 64 like upstream's, so it
  # boots on its own from an SD card; on the board, its installer turns that
  # card into the u-boot carrier once Talos is installed to the NVMe.
  buildImage = writeShellApplication {
    name = "nanopi-r5s-build-image";
    runtimeInputs = [ xz ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      out_dir="$(mkdir -p "''${OUT_DIR:-$PWD/_out}" && cd "''${OUT_DIR:-$PWD/_out}" && pwd)"
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="nanopi-r5s-build-registry-$$"
      workdir=""
      trap '[ -n "$workdir" ] && rm -rf "$workdir"; docker rm -f "$registry_container" >/dev/null 2>&1 || true' EXIT

      echo "==> Building the overlay image"
      ${buildOverlay}

      echo "==> Running Talos's imager"
      docker run --rm -t --network host \
        -v "$out_dir:/out" \
        "ghcr.io/siderolabs/imager:$talos_version" \
        nanopi-r5s \
        --arch arm64 \
        --overlay-image "$overlay_image" \
        --overlay-name=nanopi-r5s
      xz -d -f "$out_dir/metal-arm64.raw.xz"
      mv -f "$out_dir/metal-arm64.raw" "$out_dir/metal-arm64-nanopi-r5s.raw"

      install -m 0644 ${carrierImage} "$out_dir/nanopi-r5s-u-boot-carrier.img"

      echo
      echo "Done:"
      echo "  Talos:  $out_dir/metal-arm64-nanopi-r5s.raw          (SD card or NVMe)"
      echo "  u-boot: $out_dir/nanopi-r5s-u-boot-carrier.img       (SD card u-boot carrier; flash with nanopi-r5s-flash-carrier)"
    '';
  };

  # Writes the u-boot carrier (carrierImage) to an SD card by hand, for when the
  # overlay installer can't do it: erases every partition table signature
  # first (including the backup GPT at the end, which the carrier doesn't
  # cover), so u-boot finds nothing to boot there and falls through to NVMe.
  flashCarrier = writeShellApplication {
    name = "nanopi-r5s-flash-carrier";
    runtimeInputs = [
      coreutils
      util-linux
    ];
    text = ''
      if [ "$#" -ne 1 ]; then
        echo "usage: nanopi-r5s-flash-carrier <device>" >&2
        echo "  <device> the SD card, e.g. /dev/sdX (its partition tables are erased)" >&2
        exit 2
      fi

      device="$1"

      echo "==> Erasing partition tables on $device"
      wipefs --all "$device"

      echo "==> Writing the u-boot carrier to $device"
      dd if=${carrierImage} of="$device" bs=4M conv=fsync status=progress

      echo
      echo "Done. $device is a u-boot carrier; boot Talos from the NVMe."
    '';
  };

  # Publishes the installer image (what machine.install.image / talosctl
  # upgrade --image need) to installerImage above, tagged by Talos version
  # without its leading `v`.
  publishInstaller = writeShellApplication {
    name = "nanopi-r5s-publish-installer";
    runtimeInputs = [ ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      image="''${NANOPI_R5S_INSTALLER_IMAGE:-${installerImage}}:''${talos_version#v}"
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="nanopi-r5s-publish-registry-$$"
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
        --overlay-name=nanopi-r5s
      docker load -i "$workdir/installer-arm64.tar"
      docker tag "ghcr.io/siderolabs/installer-base:$talos_version" "$image"
      docker push "$image"

      echo
      echo "Published: $image"
    '';
  };
}
