# Single-microSD validation

What can be checked without the board, for the single-microSD layout (see the
overlay README's "Single microSD card" section). The Amlogic BootROM itself has
no emulator, so this covers everything up to it.

## `carrier` - build the u-boot carrier image

```bash
go run . carrier out.img
```

Writes an imager-shaped GPT (entries at LBA 4097, one empty ESP, no OS) - the
same geometry as a Talos single-microSD image minus the partitions. `package.nix`
uses this (as `carrierImage`) and `flashCarrier` finalises it onto a card
(relocate + FIP + backup GPT at the card end), so the ODROID-C4 boots u-boot from
the carrier and falls through to the USB system disk. Not a test; a build helper
that reuses the same `imagerTable` the tests below exercise.

## `go test` - the GPT transforms against real go-blockdevice

```bash
go test ./...
```

Both tests use the *real* go-blockdevice that Talos uses, with `WithSkipLBAs` so
the entries land at LBA 4097.

`invariant_test.go` builds an imager-shaped GPT, applies the overlay installer's
relocation + FIP write (the on-device install/upgrade path), then has
go-blockdevice read the table back and add an EPHEMERAL partition - exactly what
Talos does on first boot. `flash_test.go` instead runs the real
`flash/single-sd-gpt.sh` over a normal image written to a larger "card", then
does the same first-boot rewrite. Both assert that afterwards:

- the MBR boot code (bytes 0-439) and the FIP (sector 1 onwards) are
  byte-identical, and LBA 1 is still the FIP, not a GPT header;
- go-blockdevice found the partitions via the backup header and rewrote the
  primary at LBA 4096 (clear of the FIP) with a valid CRC.

This is the core guarantee that Talos won't overwrite u-boot at runtime.

## `boot-chain.sh` - u-boot and GRUB via the backup GPT

```bash
./boot-chain.sh
```

Requires `go` and `nix` (it builds the overlay's `grubEfi` and a cross-built
`ubootQemuAarch64` with nix, and runs `qemu`, `mtools` and `mke2fs` from a
`nix-shell`). It builds a 256 MiB normal GPT image (as `buildImage` produces),
runs the real `flash/single-sd-gpt.sh` over it with a stand-in FIP (relocating
the GPT and writing the FIP at sector 1), formats the overlay's patched
`BOOTAA64.efi` onto the ESP (gpt1) and a `grub.cfg` onto the BOOT partition
(gpt3), then boots `u-boot qemu_arm64` and checks the serial log.

A passing run shows:

- u-boot's `efi_mgr` loads `BOOTAA64.efi` from the ESP, i.e. u-boot's `part_efi`
  fell back to the backup GPT (the primary at sector 1 is garbage);
- the overlay's GRUB resolves `root=hd0,gpt3` and reads a file from gpt3, which
  only works with the `part_gpt` backup-header patch (`grub/patches`).

QEMU uses a generic u-boot loaded via `-bios`, not the signed FIP from sector 1,
so what still needs the real ODROID-C4 is the BootROM loading the FIP (and
whether it tolerates the GPT protective-MBR bytes 440-511), plus a full Talos
first boot on the board.
