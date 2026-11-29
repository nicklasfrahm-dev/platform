# Builds every patches/<org>/<repo>/package.nix derivation output, so CI can
# verify they still build. See README.md for the convention this walks.
{
  pkgs ? import ./nixpkgs.nix,
}:
let
  inherit (pkgs) lib;

  # Outputs that are functions rather than derivations (parameterized over
  # an artifact supplied elsewhere, or deliberately local-only) can't be
  # built generically, so only derivations are kept.
  builds = lib.concatMap (
    { name, outputs }:
    map (drv: { inherit name drv; }) (lib.filter lib.isDerivation (builtins.attrValues outputs))
  ) (import ./discover.nix { inherit pkgs; });
in
assert lib.assertMsg (builds != [ ])
  "patches/ci.nix found no buildable package.nix outputs - check discover.nix still matches the layout in README.md";
pkgs.linkFarm "patches-build-check" (
  lib.imap0 (i: { name, drv }: {
    name = "${toString i}-${name}";
    path = drv;
  }) builds
)
