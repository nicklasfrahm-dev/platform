# Wraps every `publish*` derivation output of every
# patches/<org>/<repo>/package.nix into one script, which CI runs on pushes
# to main. Each publish output is a script (its meta.mainProgram) that
# pushes something, already authenticated against its registry by the
# caller. See README.md.
{
  pkgs ? import ./nixpkgs.nix,
}:
let
  inherit (pkgs) lib;

  publishers = lib.concatMap (
    { name, outputs }:
    lib.mapAttrsToList (attr: drv: {
      label = "${name}.${attr}";
      inherit drv;
    }) (lib.filterAttrs (attr: v: lib.hasPrefix "publish" attr && lib.isDerivation v) outputs)
  ) (import ./discover.nix { inherit pkgs; });
in
assert lib.assertMsg (publishers != [ ])
  "patches/publish.nix found no publish* outputs - check discover.nix still matches the layout in README.md";
pkgs.writeShellApplication {
  name = "patches-publish";
  text = lib.concatMapStrings (p: ''
    echo "==> ${p.label}"
    ${lib.getExe p.drv}
  '') publishers;
}
