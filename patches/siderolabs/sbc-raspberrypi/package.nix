{
  lib,
  stdenv,
  buildGoModule,
  pkgsCross,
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
  installerImage = "ghcr.io/nicklasfrahm-dev/images/talos-installer/rpi-generic";

  src = fetchFromGitHub {
    owner = "siderolabs";
    repo = "sbc-raspberrypi";
    rev = "v${version}";
    hash = "sha256-Lcd9fvDnRmo112lWsKoqqzEYd4V3HyLL4dKExS2rX1Q=";
  };

  # The `rpi_generic` Talos SBC overlay installer, patched to free up more
  # RAM on the Pi 3 family and fix USB (see 0002).
  #
  # It has to exist for *both* architectures, because `imager` pulls the
  # overlay image twice (talos v1.14.7):
  #  - pkg/imager/imager.go: for runtime.GOARCH, to *execute* it on the
  #    machine running `imager` while assembling a disk image.
  #  - pkg/imager/out.go: for the profile's arch (arm64), to *embed* it in
  #    the installer image, where Talos runs it on the Pi during install
  #    and upgrade.
  # A single-arch amd64 overlay built a working disk image but an installer
  # image with an x86-64 overlay/installers/default inside - which would
  # fail with "exec format error" on the node mid-upgrade. Upstream ships a
  # multi-arch overlay for exactly this reason; spliceOverlay below does
  # the same.
  #
  # Each arch is built natively when the build machine matches and
  # cross-compiled otherwise (CGO is off, so this is cheap). A plain
  # GOARCH in `env` doesn't work - nixpkgs' Go setup hook resets it.
  goFor = {
    amd64 = if stdenv.buildPlatform.isx86_64 then buildGoModule else pkgsCross.gnu64.buildGoModule;
    arm64 =
      if stdenv.buildPlatform.isAarch64 then
        buildGoModule
      else
        pkgsCross.aarch64-multiplatform.buildGoModule;
  };

  mkInstaller =
    { arch, extraPatches }:
    goFor.${arch} {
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

      # Force Go's internal linker. nixpkgs' cross toolchain otherwise links
      # externally through the cross gcc even with CGO off, producing a
      # binary that needs libc.so.6 at a /nix/store loader path - which
      # doesn't exist on a Talos node. Internal + CGO off is fully static,
      # matching upstream's own build.
      ldflags = [ "-linkmode=internal" ];

      meta = {
        description = "Talos rpi_generic SBC overlay installer, patched for the Raspberry Pi 3 family";
        homepage = "https://github.com/siderolabs/sbc-raspberrypi";
        license = lib.licenses.mpl20;
        mainProgram = "rpi_generic";
      };
    };

  mkInstallers = extraPatches: {
    amd64 = mkInstaller {
      arch = "amd64";
      inherit extraPatches;
    };
    arm64 = mkInstaller {
      arch = "arm64";
      inherit extraPatches;
    };
  };

  installers = mkInstallers [ ];

  # Debug-only, local-only: the installers plus 0003, re-enabling Talos's
  # on-node dashboard (upstream disables it on this overlay). A function
  # rather than a derivation so `ci.nix` skips it - see README.
  installersWithDashboard = { }: mkInstallers [ ./0003-enable-dashboard.patch ];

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

  # Shared by the image/installer scripts below: splices each arch's
  # already-built, already-patched installer binary into the matching arch
  # of upstream's published overlay image, and publishes the two as one
  # multi-arch manifest to a throwaway local registry (started here) so
  # `imager` has something real to pull `--overlay-image` from, and gets
  # the right binary for each of its two pulls (see `goFor` above). Not a
  # Nix derivation — needs docker and the network, which can't happen
  # inside Nix's build sandbox (see README's Known issues).
  #
  # Both per-arch builds are only a FROM + COPY, so no emulation is needed
  # to build the foreign-arch one. --provenance=false keeps each push a
  # plain image manifest; an attestation index would make
  # `docker manifest create` refuse it.
  #
  # Caller must set a trap cleaning up $workdir and $registry_container
  # itself - a second `trap ... EXIT` here would silently replace the
  # caller's instead of adding to it.
  spliceOverlay = installerSet: ''
    workdir="$(mktemp -d)"

    docker run -d --name "$registry_container" -p "127.0.0.1:$registry_port:5000" registry:2 >/dev/null
    # 127.0.0.1, not localhost: `docker manifest` resolves localhost to ::1
    # first, and this registry only listens on IPv4.
    overlay_image="127.0.0.1:$registry_port/sbc-raspberrypi-patched:${version}"

    splice_arch() {
      local arch="$1" bin="$2"
      mkdir -p "$workdir/$arch"
      cp "$bin" "$workdir/$arch/rpi_generic"
      printf '%s\n' \
        "FROM ghcr.io/siderolabs/sbc-raspberrypi:v${version}" \
        "COPY rpi_generic /installers/rpi_generic" \
        >"$workdir/$arch/Dockerfile"
      docker buildx build --provenance=false --platform "linux/$arch" \
        -t "$overlay_image-$arch" --load "$workdir/$arch"
      docker push "$overlay_image-$arch"
    }
    splice_arch amd64 "${installerSet.amd64}/bin/rpi_generic"
    splice_arch arm64 "${installerSet.arm64}/bin/rpi_generic"

    docker manifest rm "$overlay_image" >/dev/null 2>&1 || true
    docker manifest create --insecure "$overlay_image" "$overlay_image-amd64" "$overlay_image-arm64"
    docker manifest push --insecure "$overlay_image"
  '';

  # Produces a flashable Talos disk image for the Pi 3B+: splices the given
  # installer into upstream's overlay, runs Talos's own `imager`, and
  # hybridizes the result's MBR (inlined here rather than reusing
  # `hybridizeImage` as a second build-time Nix call, which would need its
  # own nixpkgs pin and is simpler to just not do - see README).
  mkBuildImage =
    { name, installerSet }:
    writeShellApplication {
      inherit name;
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

      echo "==> Splicing the patched installer into upstream's overlay image"
      ${spliceOverlay installerSet}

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
in
{
  inherit hybridizeImage installersWithDashboard;

  # Plain derivations, so `ci.nix` builds (and cross-compiles) both.
  installerAmd64 = installers.amd64;
  installerArm64 = installers.arm64;

  buildImage = mkBuildImage {
    name = "sbc-raspberrypi-build-image";
    installerSet = installers;
  };

  # Debug-only, local-only: same as buildImage but with the on-node
  # dashboard enabled, for a board with no network and only HDMI attached.
  # A function rather than a derivation so `ci.nix` skips it, and nothing
  # CI builds references it - see README.
  buildDebugImage =
    { }:
    mkBuildImage {
      name = "sbc-raspberrypi-build-debug-image";
      installerSet = installersWithDashboard { };
    };

  # Publishes the installer image (what machine.install.image /
  # talosctl upgrade --image actually need) to installerImage above,
  # tagged by Talos version without its leading `v`. Same splice as buildImage, but runs `imager`
  # with output kind `installer` instead of `image`.
  publishInstaller = writeShellApplication {
    name = "sbc-raspberrypi-publish-installer";
    runtimeInputs = [ ];
    text = ''
      talos_version="''${TALOS_VERSION:-${talosVersion}}"
      image="''${SBC_RASPBERRYPI_INSTALLER_IMAGE:-${installerImage}}:''${talos_version#v}"
      registry_port="''${REGISTRY_PORT:-5050}"
      registry_container="sbc-raspberrypi-publish-registry-$$"
      workdir=""
      trap '[ -n "$workdir" ] && rm -rf "$workdir"; docker rm -f "$registry_container" >/dev/null 2>&1 || true' EXIT

      echo "==> Splicing the patched installer into upstream's overlay image"
      ${spliceOverlay installers}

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
