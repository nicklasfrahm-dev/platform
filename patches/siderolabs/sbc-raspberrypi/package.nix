{
  lib,
  buildGoModule,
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
  # RAM on the Pi 3 family. Despite ending up in an arm64-platform OCI
  # image, this binary is *executed by `imager`* as part of assembling the
  # disk image (confirmed end to end: a cross-compiled aarch64 build made
  # `imager` fail with "exec format error" when run on an amd64 host; a
  # native build worked) — build it for whatever machine runs `imager`, not
  # for the target Pi.
  installer = buildGoModule {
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
