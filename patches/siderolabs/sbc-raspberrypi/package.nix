{
  lib,
  buildGoModule,
  fetchFromGitHub,
}:

# Builds the `rpi_generic` Talos SBC overlay installer from
# siderolabs/sbc-raspberrypi, patched to free up more RAM for workloads on
# the 1 GiB Raspberry Pi 3 family (3B, 3B+, 3A+, CM3), which the upstream
# `config.txt` does not split out from the newer, more memory-rich boards
# that `rpi_generic` otherwise targets generically.
#
# Scope: upstream builds this repo's u-boot, device-tree and firmware
# artifacts out-of-tree via Docker/bldr (see Pkgfile); only the Go overlay
# installer below is self-contained enough to build with Nix. Producing a
# flashable Talos image still requires upstream's own pipeline, with this
# binary dropped in at installers/rpi_generic in place of the stock one.
buildGoModule (finalAttrs: {
  pname = "sbc-raspberrypi-rpi-generic-installer";
  version = "0.3.0";

  src = fetchFromGitHub {
    owner = "siderolabs";
    repo = "sbc-raspberrypi";
    rev = "v${finalAttrs.version}";
    # nix build .#<name> --rebuild and copy the hash it reports.
    hash = lib.fakeHash;
  };

  patches = [
    ./0001-rpi3-reclaim-gpu-mem.patch
  ];

  modRoot = "installers/rpi_generic/src";
  # nix build .#<name> --rebuild and copy the hash it reports.
  vendorHash = lib.fakeHash;

  # Matches the CGO_ENABLED=0 build upstream performs in
  # installers/rpi_generic/pkg.yaml.
  env.CGO_ENABLED = 0;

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
})
