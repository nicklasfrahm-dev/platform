# The nixpkgs every patches/ entry point builds against. Pinned explicitly
# rather than relying on <nixpkgs> (a channel registered in NIX_PATH): that's
# impure, varies between machines, and install-nix-action's runners don't
# register one at all.
import (fetchTarball {
  url = "https://github.com/NixOS/nixpkgs/archive/332be32d7d0c4a8958a51915e145e99171b16107.tar.gz";
  sha256 = "0az5k06rxpdp5nbffimmdwh06pbm64jp5lgmxy1m1k9p14mpavhr";
}) { }
