# patches

Nix-based patches for third-party repositories we need to modify but don't
want to maintain as real forks.

## Layout

```
patches/<org>/<repo>/package.nix
patches/<org>/<repo>/*.patch
```

Each `<org>/<repo>` directory mirrors a GitHub repository and contains:

- `package.nix` — a Nix expression (in `pkgs.callPackage` form) that fetches
  the upstream source at a pinned revision, applies the patches in the same
  directory, and builds the result.
- `*.patch` — unified diffs against the upstream source tree, applied by
  `package.nix` via `patches`.

This keeps the diff we carry against upstream small, explicit, and reviewable
in this repo, without the overhead of maintaining a full fork (syncing
branches, rebasing, hosting a mirror, etc.). `package.nix` pins the exact
upstream revision the patches were written against, so upgrading upstream is
a matter of bumping the revision/hash and re-checking the patches still
apply.

Not every upstream repository can be rebuilt with Nix as-is (e.g. one driven
by its own Docker/Make pipeline). Where only part of a repository is
practically buildable with Nix, scope `package.nix` to that part and say so
in a comment at the top of the file.

Some fixes don't live in the upstream repo's source at all — the bug may be
in how a *different* project's tooling builds that repo's output (e.g. how
an image gets partitioned). For those, a directory may also contain an
artifact-postprocessing derivation (see
`siderolabs/sbc-raspberrypi/hybridize-image.nix`) that takes an already-built
output as input and returns a fixed-up version. Say so in a comment at the
top of that file too, since it's a different shape from "fetch, patch,
build" and needs the actual root cause spelled out.
