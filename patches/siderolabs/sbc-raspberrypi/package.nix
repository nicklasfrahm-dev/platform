{
  lib,
  buildGoModule,
  fetchFromGitHub,
  stdenvNoCC,
  gptfdisk,
  writeShellApplication,
  xz,
}:

# See README.md in this directory for why each of these exists.
let
  version = "0.3.0";
  # The Talos release these artifacts are built against. Keep in sync with
  # ghcr.io/siderolabs/imager's tag.
  talosVersion = "v1.14.7";
  # Where `publishInstaller` pushes to. Override at runtime with
  # SBC_RASPBERRYPI_INSTALLER_IMAGE if you don't want this one.
  installerImage = "ghcr.io/nicklasfrahm-dev/platform/images/siderolabs/sbc-raspberrypi";

  src = fetchFromGitHub {
    owner = "siderolabs";
    repo = "sbc-raspberrypi";
    rev = "v${version}";
    hash = "sha256-Lcd9fvDnRmo112lWsKoqqzEYd4V3HyLL4dKExS2rX1Q=";
  };

  # The `rpi_generic` Talos SBC overlay installer, patched to free up more
  # RAM on the Pi 3 family and fix USB (see 0002). Despite ending up in an
  # arm64-platform OCI image, this binary is *executed by `imager`* as part
  # of assembling the disk image (confirmed end to end: a cross-compiled
  # aarch64 build made `imager` fail with "exec format error" when run on
  # an amd64 host; a native build worked) — build it for whatever machine
  # runs `imager`, not for the target Pi.
  #
  # `installerWithDashboard` is the same thing plus 0003, which re-enables
  # Talos's on-node dashboard that upstream disables by default on this
  # overlay. It's a separate derivation (not a parameter on `installer`)
  # so both stay plain buildable derivations `ci.nix` picks up automatically
  # - see README's Known issues for why this is opt-in, not the default.
  mkInstaller =
    extraPatches:
    buildGoModule {
      pname = "sbc-raspberrypi-rpi-generic-installer";
      inherit version src;

      patches = [
        ./0001-rpi3-reclaim-gpu-mem.patch
        ./0002-pi3-usb-host-mode.patch
      ]
      ++ extraPatches;

      modRoot = "installers/rpi_generic/src";
      vendorHash = "sha256-xvoCqeAFesVLYseqV3xKEHavP8b1OQR2diWdOgff+yE=";

      # Matches the CGO_ENABLED=0 build upstream performs in
      # installers/rpi_generic/pkg.yaml. GOWORK=off is needed because the
      # repo root's go.work would otherwise pull in all 3 installer modules.
      env = {
        CGO_ENABLED = 0;
        GOWORK = "off";
      };

      meta = {
        description = "Talos rpi_generic SBC overlay installer, patched for the Raspberry Pi 3 family";
        homepage = "https://github.com/siderolabs/sbc-raspberrypi";
        license = lib.licenses.mpl20;
        mainProgram = "rpi_generic";
      };
    };

  installer = mkInstaller [ ];
  installerWithDashboard = mkInstaller [ ./0003-enable-dashboard.patch ];

  # Rewrites a built Talos disk image's protective-only MBR into a hybrid
  # MBR, so Raspberry Pi 3-family GPU firmware (MBR-only) can find the boot
  # partition on an otherwise GPT-partitioned image. Takes the image to fix
  # up as an argument, since (unlike `installer`) there's no fixed upstream
  # source to build it from.
  hybridizeImage =
    {
      image,
      # The 1-indexed GPT partition number of the FAT boot/firmware
      # partition (holding config.txt and u-boot.bin).
      bootPartitionNumber ? 1,
    }:
    stdenvNoCC.mkDerivation {
      pname = "sbc-raspberrypi-hybrid-mbr";
      inherit version;

      dontUnpack = true;
      nativeBuildInputs = [ gptfdisk ];

      buildPhase = ''
        runHook preBuild

        cp --reflink=auto ${image} ./disk.img
        chmod +w ./disk.img

        # Real entry #1 for the boot partition; the 0xEE protective entry
        # placed last (":EE") so the boot partition stays the *first*
        # entry, which is where the Pi's firmware looks. sgdisk can print
        # "Problem creating MBR!" and still exit 0, so check its output
        # rather than trusting the exit code alone.
        hybridOutput=$(sgdisk --hybrid "${toString bootPartitionNumber}:EE" ./disk.img 2>&1)
        echo "$hybridOutput"
        if echo "$hybridOutput" | grep -qi "Problem creating MBR"; then
          echo "sgdisk failed to build a hybrid MBR for partition ${toString bootPartitionNumber}" >&2
          exit 1
        fi

        # Force the hybridized entry's MBR type byte to 0x0c (FAT32, LBA),
        # overriding sgdisk's GPT-derived 0xEF. MBR partition entries start
        # at byte 446; each is 16 bytes, with the type byte at offset 4.
        typeByteOffset=$(( 446 + (${toString bootPartitionNumber} - 1) * 16 + 4 ))
        printf '\x0c' | dd of=./disk.img bs=1 seek="$typeByteOffset" count=1 conv=notrunc status=none

        runHook postBuild
      '';

      installPhase = ''
        runHook preInstall
        install -D -m 0644 ./disk.img "$out"
        runHook postInstall
      '';

      meta = {
        description = "Hybridizes a Talos SBC disk image's MBR so Raspberry Pi 3-family GPU firmware can boot it";
        license = lib.licenses.mpl20;
      };
    };

  # Shared by buildImage and publishInstaller: splices an already-built,
  # already-patched installer binary into upstream's published overlay
  # image, and pushes it to a throwaway local registry (started by whoever
  # calls this) so `imager` below has something real to pull `--overlay-image`
  # from. Not a Nix derivation — needs docker and the network, which can't
  # happen inside Nix's build sandbox (see README's Known issues) — so both
  # scripts below are plain shell, run outside any sandbox, not build-time
  # pure.
  #
  # Reads $installer_bin (a shell variable, not a Nix value) rather than
  # interpolating ${installer} directly, so callers can pick between
  # `installer` and `installerWithDashboard` at *runtime* via
  # ENABLE_DASHBOARD - both get built and baked into the script either way,
  # since the choice is made by a plain shell `if`, not by Nix.
  #
  # Caller must set a trap cleaning up $workdir and $registry_container
  # itself - a second `trap ... EXIT` here would silently replace the
  # caller's instead of adding to it.
  spliceOverlay = ''
    workdir="$(mktemp -d)"

    cat >"$workdir/Dockerfile" <<EOF
    FROM ghcr.io/siderolabs/sbc-raspberrypi:v${version}
    COPY rpi_generic /installers/rpi_generic
    EOF
    cp "$installer_bin" "$workdir/rpi_generic"

    docker run -d --name "$registry_container" -p "127.0.0.1:$registry_port:5000" registry:2 >/dev/null
    overlay_image="localhost:$registry_port/sbc-raspberrypi-patched:${version}"
    docker buildx build -t "$overlay_image" --load "$workdir"
    docker push "$overlay_image"
  '';

  # Both scripts below set this the same way; factored out so the
  # ENABLE_DASHBOARD contract can't drift between them.
  selectInstallerBin = ''
    if [ "''${ENABLE_DASHBOARD:-0}" = "1" ]; then
      installer_bin="${installerWithDashboard}/bin/rpi_generic"
    else
      installer_bin="${installer}/bin/rpi_generic"
    fi
  '';
in
{
  inherit installer installerWithDashboard hybridizeImage;

  # Produces a flashable Talos disk image for the Pi 3B+: splices
  # `installer` (or `installerWithDashboard`, with ENABLE_DASHBOARD=1) into
  # upstream's overlay, runs Talos's own `imager`, and hybridizes the
  # result's MBR (inlined here rather than reusing `hybridizeImage` as a
  # second build-time Nix call, which would need its own nixpkgs pin and
  # is simpler to just not do - see README).
  buildImage = writeShellApplication {
    name = "sbc-raspberrypi-build-image";
    runtimeInputs = [
      gptfdisk
      xz
    ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      out_dir="$(mkdir -p "''${OUT_DIR:-$PWD/_out}" && cd "''${OUT_DIR:-$PWD/_out}" && pwd)"
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="sbc-raspberrypi-build-registry-$$"
      workdir=""
      trap '[ -n "$workdir" ] && rm -rf "$workdir"; docker rm -f "$registry_container" >/dev/null 2>&1 || true' EXIT
      ${selectInstallerBin}

      echo "==> Splicing the patched installer into upstream's overlay image"
      ${spliceOverlay}

      echo "==> Running Talos's imager"
      docker run --rm -t --network host \
        -v "$out_dir:/out" \
        "ghcr.io/siderolabs/imager:$talos_version" \
        rpi_generic \
        --arch arm64 \
        --overlay-image "$overlay_image" \
        --overlay-name=rpi_generic

      echo "==> Hybridizing the MBR"
      xz -d -k -f "$out_dir/metal-arm64.raw.xz"
      cp "$out_dir/metal-arm64.raw" "$out_dir/metal-arm64-pi3bplus.raw"
      chmod +w "$out_dir/metal-arm64-pi3bplus.raw"
      hybridOutput=$(sgdisk --hybrid "1:EE" "$out_dir/metal-arm64-pi3bplus.raw" 2>&1)
      echo "$hybridOutput"
      if echo "$hybridOutput" | grep -qi "Problem creating MBR"; then
        echo "sgdisk failed to build a hybrid MBR" >&2
        exit 1
      fi
      printf '\x0c' | dd of="$out_dir/metal-arm64-pi3bplus.raw" bs=1 seek=450 count=1 conv=notrunc status=none

      echo
      echo "Done: $out_dir/metal-arm64-pi3bplus.raw"
      echo "Flash with: dd if=$out_dir/metal-arm64-pi3bplus.raw of=/dev/sdX bs=4M status=progress conv=fsync"
    '';
  };

  # Publishes the installer image (what machine.install.image /
  # talosctl upgrade --image actually need) to installerImage above,
  # tagged by Talos version. Same splice as buildImage, but runs `imager`
  # with output kind `installer` instead of `image`. With ENABLE_DASHBOARD=1
  # this tags with a "-dashboard" suffix instead of overwriting the real tag
  # with a debug build.
  publishInstaller = writeShellApplication {
    name = "sbc-raspberrypi-publish-installer";
    runtimeInputs = [ ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      image="''${SBC_RASPBERRYPI_INSTALLER_IMAGE:-${installerImage}}:$talos_version"
      if [ "''${ENABLE_DASHBOARD:-0}" = "1" ]; then
        image="$image-dashboard"
      fi
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="sbc-raspberrypi-publish-registry-$$"
      workdir=""
      trap '[ -n "$workdir" ] && rm -rf "$workdir"; docker rm -f "$registry_container" >/dev/null 2>&1 || true' EXIT
      ${selectInstallerBin}

      echo "==> Splicing the patched installer into upstream's overlay image"
      ${spliceOverlay}

      echo "==> Building the installer image with Talos's imager"
      # Reuses $workdir (spliceOverlay is done with its contents by now) -
      # the trap above already cleans it up either way.
      docker run --rm -t --network host \
        -v "$workdir:/out" \
        "ghcr.io/siderolabs/imager:$talos_version" \
        installer \
        --arch arm64 \
        --overlay-image "$overlay_image" \
        --overlay-name=rpi_generic

      echo "==> Pushing $image"
      docker load -i "$workdir/installer-arm64.tar"
      docker tag "ghcr.io/siderolabs/installer-base:$talos_version" "$image"
      docker push "$image"

      echo
      echo "Published: $image"
    '';
  };
}
