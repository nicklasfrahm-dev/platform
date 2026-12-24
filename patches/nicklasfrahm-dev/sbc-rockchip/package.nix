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
  dosfstools,
  mtools,
  util-linux,
  xz,
  zstd,
}:

# See README.md in this directory for why each of these exists.
let
  version = "0.1.0";
  # The Talos release these artifacts are built against (ghcr.io/siderolabs/
  # imager's tag), the siderolabs/pkgs version it is built from (its kernel
  # image ships the DTB, the same way upstream's overlays source theirs) and
  # the installer's vendorHash. up's TalosRelease task keeps them current,
  # see ../../README.md.
  inherit (lib.importJSON ../talos.json) talosVersion pkgsVersion vendorHashes;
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

  # Same reasoning as sbc-amlogic's package.nix: imager pulls the overlay
  # for its own arch (to run the installer) and for arm64 (to embed it in
  # the installer image), so both arches are built, natively when the build
  # machine matches and cross-compiled otherwise.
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
      vendorHash = vendorHashes."sbc-rockchip/installers/nanopi-r5s/src";

      env.CGO_ENABLED = 0;

      # Fully static on both arches, see sbc-amlogic's package.nix.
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
  #   - a patch that resets the NVMe with #PERST even when the link is still up
  #     after a warm reset, with longer PCIe delays; without it, warm reboots
  #     hang in PCI enumeration until the board is power-cycled.
  # u-boot-rockchip.bin is idbloader.img and u-boot.itb in one image, written at
  # sector 64.
  uboot = pkgsCross.aarch64-multiplatform.buildUBoot {
    defconfig = "nanopi-r5s-rk3568_defconfig";
    extraPatches = [ ./uboot/0001-pci-pcie_dw_rockchip-reset-the-endpoint-on-warm-boot.patch ];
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
  # boots on its own from an SD card.
  #
  # It also produces the installer SD: Talos booting from its kernel and
  # initramfs alone, with no META partition, so Talos counts as not installed
  # and runs the install from the machine config. That's how Talos first gets
  # onto the NVMe: a node booted from the Talos image counts as installed on its
  # SD card and never installs elsewhere. The installer then turns the card into
  # the u-boot carrier. The card holds u-boot at sector 64 and one FAT partition
  # with an extlinux.conf, the kernel and initramfs from imager with the
  # overlay's kernel args, and the DTB. u-boot boots the kernel with booti, not
  # through EFI: Talos' installer picks systemd-boot whenever
  # /sys/firmware/efi exists, which needs writable EFI variables u-boot doesn't
  # have, and GRUB otherwise. booti can't load the EFI zboot kernel imager
  # ships, so the raw Image is unpacked from its zstd payload.
  buildImage = writeShellApplication {
    name = "nanopi-r5s-build-image";
    runtimeInputs = [
      coreutils
      dosfstools
      mtools
      util-linux
      xz
      zstd
    ];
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

      echo "==> Building the installer SD"
      sd="$workdir/installer-sd"
      mkdir -p "$sd"
      for kind in cmdline kernel initramfs; do
        docker run --rm -t --network host \
          -v "$sd:/out" \
          "ghcr.io/siderolabs/imager:$talos_version" \
          metal \
          --arch arm64 \
          --output-kind "$kind" \
          --overlay-image "$overlay_image" \
          --overlay-name=nanopi-r5s
      done
      zstd -d -q -f "$sd/cmdline-metal-arm64.zst" -o "$sd/cmdline"
      zstd -d -q -f "$sd/kernel-arm64.zst" -o "$sd/vmlinuz"
      zstd -d -q -f "$sd/initramfs-metal-arm64.xz.zst" -o "$sd/initramfs.xz"

      # Unpack the raw Image from the EFI zboot kernel: its header holds the
      # magic "zimg" at 4, the payload offset at 8 and size at 12, and the
      # compression at 24.
      if [ "$(head -c 8 "$sd/vmlinuz" | tail -c 4)" != "zimg" ] ||
        [ "$(head -c 28 "$sd/vmlinuz" | tail -c 4)" != "zstd" ]; then
        echo "kernel-arm64 is not a zstd EFI zboot image" >&2
        exit 1
      fi
      payload_offset="$(od -An -tu4 -j8 -N4 "$sd/vmlinuz" | tr -d ' ')"
      payload_size="$(od -An -tu4 -j12 -N4 "$sd/vmlinuz" | tr -d ' ')"
      dd if="$sd/vmlinuz" bs=1M iflag=skip_bytes,count_bytes skip="$payload_offset" count="$payload_size" status=none |
        zstd -d -q -o "$sd/Image"

      kernel_container="$(docker create --platform linux/arm64 "ghcr.io/siderolabs/kernel:${pkgsVersion}" /none)"
      docker cp "$kernel_container:/dtb/rockchip/rk3568-nanopi-r5s.dtb" "$sd/rk3568-nanopi-r5s.dtb"
      docker rm "$kernel_container" >/dev/null

      printf '%s\n' \
        "default talos" \
        "timeout 0" \
        "label talos" \
        "  kernel /Image" \
        "  initrd /initramfs.xz" \
        "  fdt /dtb/rockchip/rk3568-nanopi-r5s.dtb" \
        "  append $(cat "$sd/cmdline")" \
        >"$sd/extlinux.conf"

      # u-boot at sector 64 (up to ~9.2 MiB), the ESP from 16 MiB.
      img="$out_dir/nanopi-r5s-installer-sd.img"
      esp_start=32768
      esp_kib=262144
      rm -f "$img"
      truncate -s $(( (esp_start / 2 + esp_kib + 1024) * 1024 )) "$img"
      printf '%s\n' \
        "label: gpt" \
        "start=$esp_start, size=$(( esp_kib * 2 )), type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B, name=\"EFI\"" \
        | sfdisk --quiet "$img"
      mkfs.vfat -F 32 -n TALOSINST --offset "$esp_start" "$img" "$esp_kib" >/dev/null
      esp="$img@@$(( esp_start * 512 ))"
      mmd -i "$esp" ::/extlinux ::/dtb ::/dtb/rockchip
      mcopy -i "$esp" "$sd/extlinux.conf" ::/extlinux/extlinux.conf
      mcopy -i "$esp" "$sd/Image" ::/Image
      mcopy -i "$esp" "$sd/initramfs.xz" ::/initramfs.xz
      mcopy -i "$esp" "$sd/rk3568-nanopi-r5s.dtb" ::/dtb/rockchip/rk3568-nanopi-r5s.dtb
      dd if=${uboot}/u-boot-rockchip.bin of="$img" bs=512 seek=64 conv=notrunc status=none

      echo
      echo "Done:"
      echo "  Talos:     $out_dir/metal-arm64-nanopi-r5s.raw          (SD card; boots Talos from the card itself)"
      echo "  Installer: $out_dir/nanopi-r5s-installer-sd.img         (SD card; installs Talos to the NVMe and becomes the u-boot carrier)"
      echo "  u-boot:    $out_dir/nanopi-r5s-u-boot-carrier.img       (SD card u-boot carrier; flash with nanopi-r5s-flash-carrier)"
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
