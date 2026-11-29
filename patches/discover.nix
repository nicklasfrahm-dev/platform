# Finds every patches/<org>/<repo>/package.nix and returns its outputs, so
# ci.nix and publish.nix walk the same layout. See README.md.
{ pkgs }:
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
in
map (
  { name, pkgFile }:
  let
    result = pkgs.callPackage pkgFile { };
  in
  {
    inherit name;
    # package.nix returns either a single derivation or an attribute set of
    # outputs; normalize to the latter.
    outputs = if lib.isDerivation result then { default = result; } else result;
  }
) repoPackageFiles
