# Discovers every patches/<org>/<repo>/package.nix and builds its
# derivation outputs, so CI can verify they still build. See README.md for
# the convention this walks.
#
# Pins nixpkgs explicitly rather than relying on <nixpkgs> (a channel
# registered in NIX_PATH): that's impure, varies between machines, and
# install-nix-action's runners don't register one at all.
{
  pkgs ? import (fetchTarball {
    url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
    sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
  }) { },
}:
let
  inherit (pkgs) lib;

  patchesDir = ./.;

  dirsIn = dir: lib.filterAttrs (_: type: type == "directory") (builtins.readDir dir);

  repoPackageFiles = lib.flatten (
    lib.mapAttrsToList (
      org: _:
      let
        orgDir = patchesDir + "/${org}";
      in
      lib.mapAttrsToList (
        repo: _:
        let
          pkgFile = orgDir + "/${repo}/package.nix";
        in
        lib.optional (builtins.pathExists pkgFile) {
          name = "${org}-${repo}";
          inherit pkgFile;
        }
      ) (dirsIn orgDir)
    ) (dirsIn patchesDir)
  );

  # package.nix returns either a single derivation, or an attribute set of
  # outputs. Some outputs may be parameterized functions (e.g. operating on
  # a build artifact supplied elsewhere, rather than one fetched from
  # upstream) — those can't be built generically here, so only derivations
  # are kept.
  outputsOf =
    result: if lib.isDerivation result then [ result ] else lib.filter lib.isDerivation (builtins.attrValues result);

  builds = lib.concatMap (
    { name, pkgFile }: map (drv: { inherit name drv; }) (outputsOf (pkgs.callPackage pkgFile { }))
  ) repoPackageFiles;
in
assert lib.assertMsg (builds != [ ])
  "patches/ci.nix found no buildable package.nix outputs under ${toString patchesDir} - check the discovery logic still matches the layout in README.md";
pkgs.linkFarm "patches-build-check" (
  lib.imap0 (i: { name, drv }: {
    name = "${toString i}-${name}";
    path = drv;
  }) builds
)
