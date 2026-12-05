# Builds a GRUB arm64-efi BOOTAA64.efi for the single-microSD layout: the same
# GRUB 2.14 and module set Talos' grub-install uses (see
# internal/app/machined/.../bootloader/grub/install.go), plus siderolabs/pkgs'
# grub patches and a part_gpt patch that falls back to the backup GPT header
# when the primary one (at sector 1) is unavailable because the Amlogic FIP
# occupies it.
#
# One GRUB build is configured for the arm64-efi target: its host tools
# (grub-mkimage) are native x86-64 while grub-core/*.mod are arm64-efi, so the
# host grub-mkimage built here packs the arm64 modules into BOOTAA64.efi.
{
  lib,
  stdenv,
  fetchurl,
  pkgsCross,
  bison,
  flex,
  python3,
  autoconf,
  automake,
  autoconf-archive,
  gettext,
  texinfo,
  help2man,
  pkg-config,
  xz,
}:

let
  cross = pkgsCross.aarch64-multiplatform;
  tc = cross.stdenv.cc;
  bintools = tc.bintools.bintools;
  prefix = tc.targetPrefix; # e.g. "aarch64-unknown-linux-gnu-"

  # The module set Talos bakes into its arm64-efi grub image, so the overlay's
  # BOOTAA64.efi can run Talos' own grub.cfg unchanged, plus `search_label` for
  # the embedded prefix search below (Talos' own image hardcodes the disk).
  modules = [
    "part_gpt"
    "ext2"
    "fat"
    "xfs"
    "normal"
    "configfile"
    "linux"
    "boot"
    "search"
    "search_fs_uuid"
    "search_fs_file"
    "search_label"
    "ls"
    "cat"
    "echo"
    "test"
    "help"
    "reboot"
    "halt"
    "all_video"
  ];
in
stdenv.mkDerivation {
  pname = "odroid-c4-grub-efi";
  version = "2.14";

  src = fetchurl {
    url = "https://ftp.gnu.org/gnu/grub/grub-2.14.tar.xz";
    sha256 = "bc8d3c73535b8838d8c8e2654d73edc4e6ae8c8acdb45d5df5dc9a1547446d43";
  };

  patches = [
    # siderolabs/pkgs @ a1a4897 grub patches.
    ./patches/0001-efi-fat-serial-number.patch
    ./patches/0002-grub-2.14-revert-image-base.patch
    # Fall back to the backup GPT header when the primary is unavailable.
    ./patches/0003-part_gpt-backup-header-fallback.patch
  ];

  nativeBuildInputs = [
    bison
    flex
    python3
    autoconf
    automake
    autoconf-archive
    gettext
    texinfo
    help2man
    pkg-config
    tc
    bintools
  ];

  # liblzma, so the host grub-mkimage supports `--compression xz` (as Talos uses).
  buildInputs = [ xz ];

  # GRUB's EFI target is freestanding; the cc-wrapper's hardening flags break it
  # (siderolabs clears CFLAGS/LDFLAGS for the same reason).
  hardeningDisable = [ "all" ];

  strictDeps = true;
  enableParallelBuilding = true;

  postPatch = ''
    patchShebangs .
    PYTHON=python3 ./autogen.sh
  '';

  configurePhase = ''
    runHook preConfigure

    mkdir build-efi
    cd build-efi

    ../configure \
      --prefix=$out \
      --target=aarch64 \
      --with-platform=efi \
      --disable-efiemu \
      --disable-nls \
      --disable-werror \
      --disable-grub-mkfont \
      TARGET_CC=${prefix}gcc \
      TARGET_CPP="${prefix}gcc -E" \
      TARGET_OBJCOPY=${prefix}objcopy \
      TARGET_STRIP=${prefix}strip \
      TARGET_NM=${prefix}nm \
      TARGET_RANLIB=${prefix}ranlib

    runHook postConfigure
  '';

  buildPhase = ''
    runHook preBuild
    make -j$NIX_BUILD_CORES
    runHook postBuild
  '';

  # grub-mkimage is the native host tool just built; grub-core holds the
  # arm64-efi modules.
  #
  # Talos' own grub-install hardcodes the prefix to the disk it installs on
  # ((hd0,gpt3)/grub), which only works when the BOOT partition is on hd0. For
  # the single-microSD layout that is fine, but for the SD-carrier + USB-system
  # split the system lives on a different disk than the one u-boot numbers hd0.
  # So instead of a fixed disk, embed an early config that finds the BOOT
  # partition by its filesystem label (`BOOT`, stable across Talos installs) and
  # sets the prefix to it, wherever that partition happens to be.
  installPhase = ''
    runHook preInstall

    mkdir -p $out

    cat > early.cfg <<'EOF'
    search --no-floppy --label BOOT --set=root
    set prefix=($root)/grub
    EOF

    ./grub-mkimage \
      --directory grub-core \
      --format arm64-efi \
      --output $out/BOOTAA64.efi \
      --config early.cfg \
      --prefix '/grub' \
      --compression xz \
      ${lib.concatStringsSep " " modules}

    runHook postInstall
  '';

  dontFixup = true;

  meta = {
    description = "GRUB arm64-efi image for the ODROID-C4 single-microSD layout";
    license = lib.licenses.gpl3Plus;
    platforms = lib.platforms.linux;
  };
}
