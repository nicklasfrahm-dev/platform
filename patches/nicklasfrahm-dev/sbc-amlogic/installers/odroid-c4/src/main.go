// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/siderolabs/go-copy/copy"
	"github.com/siderolabs/talos/pkg/machinery/overlay"
	"github.com/siderolabs/talos/pkg/machinery/overlay/adapter"
	"golang.org/x/sys/unix"
)

const (
	dtb = "amlogic/meson-sm1-odroid-c4.dtb"
	// The signed Amlogic FIP image: a 512-byte stub followed by the FIP the
	// BootROM expects at sector 1.
	fip = "arm64/u-boot/odroid-c4/u-boot.bin.sd.bin"

	// A GRUB arm64-efi image patched to read the backup GPT header (grub.nix),
	// copied over Talos' grub-install output so GRUB can find its partition when
	// the FIP sits on the primary header. The EFI partition is mounted at
	// /boot/EFI; the UEFI removable-media path within it is EFI/boot/BOOTAA64.efi.
	grubEFI    = "arm64/grub/odroid-c4/BOOTAA64.efi"
	grubEFIDst = "/boot/EFI/EFI/boot/BOOTAA64.efi"

	// LBAs to leave free before the partition entries, so the FIP at sector 1
	// has room and the GPT can be relocated clear of it. Talos maps this to
	// gpt.WithSkipLBAs, which puts the entries at LBA 1+1+partitionOffset
	// (4097) and the first partition 1 MiB-aligned after (6144 = 3 MiB). The
	// FIP (~1.2 MiB) ends well before the relocated header at LBA 4096. See
	// gpt.go.
	partitionOffset = 4095
)

// Where eMMC boot partitions show up; variables so tests can point them
// elsewhere.
var (
	sysBlockPath = "/sys/block"
	devPath      = "/dev"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	adapter.Execute(ctx, &OdroidC4Installer{})
}

// References:
//   - https://docs.u-boot.org/en/latest/board/amlogic/odroid-c4.html
//   - https://docs.u-boot.org/en/latest/board/amlogic/boot-flow.html
//
// The BootROM reads the FIP from sector 1 of the main eMMC area or SD card,
// which is where the GPT header lives, so u-boot can't share a disk with
// Talos. It's written to the eMMC boot0/boot1 hardware partitions instead
// (checked after the main area), or lives on a separate SD card.
type OdroidC4Installer struct{}

// modeUSB selects the layout where the install disk is the Talos system disk
// (e.g. a USB SSD) and u-boot boots from elsewhere - a separate microSD or the
// eMMC boot0 partition. The disk carries no FIP, so it is a plain standard GPT:
// no partition offset, no `gpt` kernel arg, no header relocation. The default
// (empty or "sd") is the single-microSD layout where the FIP shares the disk.
const modeUSB = "usb"

type odroidC4ExtraOptions struct {
	// Mode is "sd" (default) for the single-microSD layout or "usb" for a
	// USB (or other) system disk whose bootloader lives off-disk.
	Mode string `yaml:"mode,omitempty"`
}

func (i *OdroidC4Installer) GetOptions(_ context.Context, extra odroidC4ExtraOptions) (overlay.Options, error) {
	opts := overlay.Options{
		Name: "odroid-c4",
		KernelArgs: []string{
			"console=tty0",
			"console=ttyAML0,115200",
			"sysctl.kernel.kexec_load_disabled=1",
			"talos.dashboard.disabled=1",
		},
	}

	if extra.Mode != modeUSB {
		// Single-microSD: the FIP overwrites the primary GPT header at LBA 1, so
		// leave room for it (partition entries at LBA 4097, first partition at
		// 3 MiB) and tell the kernel to read the backup header. See gpt.go.
		opts.KernelArgs = append(opts.KernelArgs, "gpt")
		opts.PartitionOptions.Offset = partitionOffset
	}

	return opts, nil
}

func (i *OdroidC4Installer) Install(_ context.Context, options overlay.InstallOptions[odroidC4ExtraOptions]) error {
	fipPath := filepath.Join(options.ArtifactsPath, fip)

	// Write u-boot to the eMMC boot partitions if the install disk has them, so
	// the eMMC-boot0 layout keeps working.
	if err := writeEMMCBootPartitions(options.InstallDisk, fipPath); err != nil {
		return err
	}

	// Single-microSD only: lay out the FIP at sector 1 and relocate the GPT clear
	// of it. In USB mode the install disk is a plain standard GPT and the FIP
	// lives off-disk, so it must be left untouched. See gpt.go.
	if options.ExtraOptions.Mode != modeUSB {
		stub, err := os.ReadFile(fipPath)
		if err != nil {
			return err
		}

		if err := writeFIPAndRelocateGPT(options.InstallDisk, stub); err != nil {
			return err
		}
	}

	// Replace Talos' grub-install output with the backup-GPT-aware GRUB, so it
	// can find (hd0,gpt3) once the FIP occupies the primary header.
	grubDst := filepath.Join(options.MountPrefix, grubEFIDst)
	if err := os.MkdirAll(filepath.Dir(grubDst), 0o700); err != nil {
		return err
	}

	if err := copy.File(filepath.Join(options.ArtifactsPath, grubEFI), grubDst); err != nil {
		return err
	}

	src := filepath.Join(options.ArtifactsPath, "arm64/dtb", dtb)
	dst := filepath.Join(options.MountPrefix, "/boot/EFI/dtb", dtb)

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}

	return copy.File(src, dst)
}

// writeEMMCBootPartitions writes the FIP image to the boot1 and then the
// boot0 hardware partition of the install disk, if it is an eMMC. Any other
// disk (an SD card, USB, or the loop device imager uses) has neither and is
// left alone.
//
// The BootROM falls back to boot1 if boot0 doesn't hold a valid FIP, so
// writing boot1 first keeps the board bootable if a write is interrupted.
func writeEMMCBootPartitions(installDisk, fipPath string) error {
	image, err := os.ReadFile(fipPath)
	if err != nil {
		return err
	}

	disk := filepath.Base(installDisk)

	for _, name := range []string{disk + "boot1", disk + "boot0"} {
		if err := writeBootPartition(name, image); err != nil {
			return err
		}
	}

	return nil
}

// writeBootPartition writes image to the start of the named eMMC boot
// partition, unless it doesn't exist or already holds it. Skipping identical
// writes means most upgrades never touch the boot partitions at all.
func writeBootPartition(name string, image []byte) error {
	forceRO := filepath.Join(sysBlockPath, name, "force_ro")

	if _, err := os.Stat(forceRO); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	dev := filepath.Join(devPath, name)

	current, err := readPrefix(dev, len(image))
	if err != nil {
		return err
	}

	if bytes.Equal(current, image) {
		return nil
	}

	if err = os.WriteFile(forceRO, []byte("0"), 0o644); err != nil {
		return fmt.Errorf("failed to make %s writable: %w", name, err)
	}

	defer os.WriteFile(forceRO, []byte("1"), 0o644) //nolint:errcheck

	f, err := os.OpenFile(dev, os.O_RDWR|unix.O_CLOEXEC, 0o666)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", name, err)
	}

	defer f.Close() //nolint:errcheck

	if _, err = f.WriteAt(image, 0); err != nil {
		return fmt.Errorf("failed to write u-boot to %s: %w", name, err)
	}

	return f.Sync()
}

// readPrefix reads the first n bytes of the file at path.
func readPrefix(path string, n int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %w", path, err)
	}

	defer f.Close() //nolint:errcheck

	buf := make([]byte, n)

	if _, err = io.ReadFull(f, buf); err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}

	return buf, nil
}
