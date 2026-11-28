{
  lib,
  pkgsCross,
  fetchFromGitHub,
  stdenvNoCC,
  gptfdisk,
}:

# See README.md in this directory for why each of these exists.
let
  version = "0.3.0";

  src = fetchFromGitHub {
    owner = "siderolabs";
    repo = "sbc-raspberrypi";
    rev = "v${version}";
    hash = "sha256-Lcd9fvDnRmo112lWsKoqqzEYd4V3HyLL4dKExS2rX1Q=";
  };
in
{
  # The `rpi_generic` Talos SBC overlay installer, patched to free up more
  # RAM on the Pi 3 family. This binary runs on the Talos node itself during
  # install (confirmed by pulling the real ghcr.io/siderolabs/sbc-raspberrypi
  # image and checking: it's aarch64, not the build host's arch), so it has
  # to be cross-compiled for arm64 regardless of what's building it.
  # pkgsCross.aarch64-multiplatform gets this right; plain `GOARCH = "arm64"`
  # in `env` does not — nixpkgs' Go setup hook overrides it back to the
  # native arch for a non-cross buildGoModule.
  installer = pkgsCross.aarch64-multiplatform.buildGoModule {
    pname = "sbc-raspberrypi-rpi-generic-installer";
    inherit version src;

    patches = [
      ./0001-rpi3-reclaim-gpu-mem.patch
    ];

    modRoot = "installers/rpi_generic/src";
    vendorHash = "sha256-xvoCqeAFesVLYseqV3xKEHavP8b1OQR2diWdOgff+yE=";

    # Matches the CGO_ENABLED=0 build upstream performs in
    # installers/rpi_generic/pkg.yaml. GOWORK=off is needed because the
    # repo root's go.work would otherwise pull in all 3 installer modules.
    env = {
      CGO_ENABLED = 0;
      GOWORK = "off";
    };

    postInstall = ''
      # buildGoModule names the output after modRoot's directory ("src");
      # rename it to match upstream's own installer binary name.
      if [ -e "$out/bin/src" ]; then
        mv "$out/bin/src" "$out/bin/rpi_generic"
      fi
    '';

    meta = {
      description = "Talos rpi_generic SBC overlay installer, patched for the Raspberry Pi 3 family";
      homepage = "https://github.com/siderolabs/sbc-raspberrypi";
      license = lib.licenses.mpl20;
      mainProgram = "rpi_generic";
    };
  };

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
}
