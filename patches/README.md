# patches

Nix-based patches for third-party repositories we need to modify but don't
want to maintain as real forks.

## Layout

```
patches/<org>/<repo>/README.md
patches/<org>/<repo>/package.nix
patches/<org>/<repo>/*.patch
```

Each `<org>/<repo>` directory mirrors a GitHub repository and contains:

- `README.md` — the motivation: what we need from this repo that upstream
  doesn't provide, and a short explanation of each fix. Keep the "why" here,
  not as prose in `package.nix` — the Nix file should only need short,
  implementation-level comments.
- `package.nix` — a single `pkgs.callPackage`-form entry point for this
  repo. It fetches the upstream source at a pinned revision and applies the
  patches in the same directory. If the repo needs one build output, it
  returns that derivation directly; if it needs more than one (e.g. a built
  package *and* a tool that post-processes one of its build artifacts), it
  returns an attribute set of them instead of spreading them across several
  top-level files — `package.nix` is always the one file to call.
- `*.patch` — unified diffs against the upstream source tree, applied via
  `patches`.

This keeps the diff we carry against upstream small, explicit, and reviewable
in this repo, without the overhead of maintaining a full fork (syncing
branches, rebasing, hosting a mirror, etc.). `package.nix` pins the exact
upstream revision the patches were written against, so upgrading upstream is
a matter of bumping the revision/hash and re-checking the patches still
apply.

Where there's no upstream to patch at all, e.g. a Talos overlay for a board
siderolabs doesn't support, `<org>` is `nicklasfrahm-dev` and the directory
holds the sources itself, laid out like the repository it would otherwise
be (see `nicklasfrahm-dev/sbc-amlogic`). `package.nix` and `README.md` stay
the same.

Not every upstream repository can be rebuilt with Nix as-is (e.g. one driven
by its own Docker/Make pipeline), and not every fix even lives in the
upstream repo's source — the bug may be in how a *different* project's
tooling builds that repo's output (e.g. how an image gets partitioned).
Where only part of a repository is practically buildable, or an output needs
post-build fixing up rather than a source patch, scope `package.nix`
accordingly and explain it in the repo's `README.md`.

When getting a usable end result needs tools beyond Nix too (e.g. Docker and
a vendor's own image-building container), a repo's `package.nix` may also
export a `pkgs.writeShellApplication`-built script as one of its outputs
(see `nicklasfrahm-dev/sbc-amlogic`'s `buildImage` and `publishInstaller`)
rather than a bare `.sh` file alongside it. Nix still builds the script
itself deterministically — no network, shellcheck-checked, picked up by
`ci.nix` like any other derivation — only *running* the result is impure.
Keep it short enough to read end to end rather than growing its own
abstractions; inline duplication between two such scripts (see
`buildOverlay` in that `package.nix`) beats introducing a second
indirection layer just to share a dozen lines.

## Talos versions

The `nicklasfrahm-dev` overlays build against one Talos release, pinned in
`nicklasfrahm-dev/talos.json` rather than in each `package.nix`:

- `talosVersion` — the Talos release, which is also `ghcr.io/siderolabs/imager`'s
  tag and the tag `publishInstaller` pushes (without its `v`).
- `pkgsVersion` — the siderolabs/pkgs version that release is built from
  (`pkg/machinery/gendata/data/pkgs` in siderolabs/talos at that tag).
- `vendorHashes` — the `vendorHash` of each overlay installer, keyed by its
  Go module's directory relative to `nicklasfrahm-dev/`. Each of these
  modules requires the `talos/pkg/machinery` of `talosVersion`.

up's `TalosRelease` task keeps the file current: when a newer stable Talos
release is out, it opens a pull request that bumps both versions, upgrades
`talos/pkg/machinery` in every installer module listed in `vendorHashes`
(`go get` and `go mod tidy`), recomputes their `vendorHash` from
`go mod vendor`, upgrades `talos/pkg/machinery` in the root module, so that
up knows which upgrades the release supports, and enables auto-merge, so the
pull request merges once CI built every output. To upgrade by hand, do the
same and take the `vendorHash` Nix reports on a mismatch.

## CI

`ci.nix` discovers every `patches/<org>/<repo>/package.nix` and builds its
derivation outputs (CI runs `nix-build patches/ci.nix`) — this covers
`writeShellApplication` outputs too (building one just writes the script
and checks it with shellcheck; no network or Docker involved at build
time). An output that's a function rather than a derivation — e.g. one
parameterized over an artifact supplied elsewhere —
can't be built generically and is skipped; verify those yourself against a
real input before relying on them.

On pushes to `main` that touch `patches/`, CI also runs `publish.nix`, which
collects every output whose name starts with `publish` (and is a
derivation) across all `package.nix` files, and runs each one's
`meta.mainProgram` in turn — `writeShellApplication` sets that
automatically. CI logs in to GHCR first, so a publish script only has to
push. Debug-only variants stay functions, so neither `ci.nix` nor
`publish.nix` ever picks them up.

Both files find `package.nix` files the same way, through `discover.nix`,
and build against the same pinned nixpkgs, from `nixpkgs.nix`.
