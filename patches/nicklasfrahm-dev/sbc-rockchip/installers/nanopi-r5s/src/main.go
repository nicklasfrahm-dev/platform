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
	"regexp"
	"slices"
	"strings"

	"github.com/siderolabs/go-copy/copy"
	"github.com/siderolabs/talos/pkg/machinery/overlay"
	"github.com/siderolabs/talos/pkg/machinery/overlay/adapter"
	"golang.org/x/sys/unix"
)

const (
	dtb = "rockchip/rk3568-nanopi-r5s.dtb"
	// idbloader (TPL+SPL) followed by u-boot.itb at +8 MiB, written at
	// sector 64, where the RK3568 BootROM looks for it on eMMC and SD.
	uboot             = "arm64/u-boot/nanopi-r5s/u-boot-rockchip.bin"
	ubootOffset int64 = 64 * 512

	// A GRUB arm64-efi image that finds the BOOT partition by label
	// (sbc-amlogic/grub/grub.nix), copied over Talos' grub-install output,
	// which hardcodes (hd0,gpt3). u-boot numbers the eMMC before the NVMe, so
	// the stock image can't find its config when Talos lives on the NVMe.
	grubEFI    = "arm64/grub/nanopi-r5s/BOOTAA64.efi"
	grubEFIDst = "/boot/EFI/EFI/boot/BOOTAA64.efi"

	// Room before the first partition for u-boot-rockchip.bin, as upstream's
	// sbc-rockchip overlay does.
	partitionOffset = 2048 * 10

	// The board's devicetree compatible string. The eMMC is only touched when
	// running on the board itself, never on the machine running imager.
	compatible = "friendlyarm,nanopi-r5s"

	sectorSize = 512
	// Protective MBR, primary GPT header and 32 sectors of partition entries.
	primaryGPTSectors = 34
	// Backup partition entries and backup GPT header at the end of the disk.
	backupGPTSectors = 33
)

// Paths read by the installer; variables so tests can point them elsewhere.
var (
	sysBlockPath   = "/sys/block"
	devPath        = "/dev"
	compatiblePath = "/sys/firmware/devicetree/base/compatible"
)

// The user area of an MMC device, not one of its partitions.
var mmcDisk = regexp.MustCompile(`^mmcblk[0-9]+$`)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	adapter.Execute(ctx, &NanoPiR5SInstaller{})
}

// References:
//   - https://docs.u-boot.org/en/latest/board/rockchip/rockchip.html
//   - https://github.com/siderolabs/sbc-rockchip/tree/main/installers/nanopi-r5s
//
// The RK3568 BootROM loads u-boot from sector 64 of the eMMC (checked before
// the SD card), but can't boot NVMe. So u-boot lives on the eMMC, which is
// kept free of any partition table, and boots Talos from the NVMe: its boot
// order is SD, eMMC, NVMe, so an empty eMMC falls through to the NVMe.
type NanoPiR5SInstaller struct{}

type nanoPiR5SExtraOptions struct{}

func (i *NanoPiR5SInstaller) GetOptions(_ context.Context, _ nanoPiR5SExtraOptions) (overlay.Options, error) {
	return overlay.Options{
		Name: "nanopi-r5s",
		KernelArgs: []string{
			"console=tty0",
			"console=ttyS2,1500000n8",
			"sysctl.kernel.kexec_load_disabled=1",
			"talos.dashboard.disabled=1",
		},
		PartitionOptions: overlay.PartitionOptions{
			Offset: partitionOffset,
		},
	}, nil
}

func (i *NanoPiR5SInstaller) Install(_ context.Context, options overlay.InstallOptions[nanoPiR5SExtraOptions]) error {
	image, err := os.ReadFile(filepath.Join(options.ArtifactsPath, uboot))
	if err != nil {
		return err
	}

	// u-boot on the install disk itself, as upstream does, so the same image
	// also boots on its own from an SD card or the eMMC.
	if err := writeAt(options.InstallDisk, image, ubootOffset); err != nil {
		return err
	}

	onBoard, err := isBoard()
	if err != nil {
		return err
	}

	if onBoard {
		emmc, err := findEMMC()
		if err != nil {
			return err
		}

		if emmc != "" && emmc != filepath.Base(options.InstallDisk) {
			if err := prepareEMMC(filepath.Join(devPath, emmc), image); err != nil {
				return err
			}
		}
	}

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

// writeAt writes data to path at off and syncs it. The sync matters for the
// loop device imager installs to, which is detached right after.
func writeAt(path string, data []byte, off int64) error {
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_CLOEXEC, 0o666)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", path, err)
	}

	defer f.Close() //nolint:errcheck

	if _, err = f.WriteAt(data, off); err != nil {
		return fmt.Errorf("failed to write u-boot to %s: %w", path, err)
	}

	return f.Sync()
}

// isBoard reports whether the installer runs on a NanoPi R5S, going by the
// devicetree. Anywhere without one (imager on an x86-64 host) it is false.
func isBoard() (bool, error) {
	data, err := os.ReadFile(compatiblePath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	return slices.Contains(strings.Split(string(data), "\x00"), compatible), nil
}

// findEMMC returns the block device name of the eMMC (the MMC device with
// boot0 hardware partitions, which an SD card lacks), or "" if there is none.
func findEMMC() (string, error) {
	entries, err := os.ReadDir(sysBlockPath)
	if err != nil {
		return "", err
	}

	var found []string

	for _, entry := range entries {
		name := entry.Name()
		if !mmcDisk.MatchString(name) {
			continue
		}

		if _, err := os.Stat(filepath.Join(sysBlockPath, name+"boot0")); err == nil {
			found = append(found, name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}

	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("found more than one eMMC: %v", found)
	}
}

// prepareEMMC turns the eMMC at path into a u-boot carrier: it erases both
// GPT copies (and the protective MBR), so u-boot finds nothing to boot there
// and moves on to the NVMe, and writes u-boot at sector 64. Regions that
// already hold the right contents aren't rewritten, so most upgrades don't
// write to the eMMC at all.
//
// If a write is interrupted and leaves a broken u-boot, the BootROM falls
// back to the SD card.
func prepareEMMC(path string, image []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_CLOEXEC, 0o666)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", path, err)
	}

	defer f.Close() //nolint:errcheck

	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return fmt.Errorf("failed to get the size of %s: %w", path, err)
	}

	if size < ubootOffset+int64(len(image))+backupGPTSectors*sectorSize {
		return fmt.Errorf("%s is too small for u-boot: %d bytes", path, size)
	}

	head := make([]byte, primaryGPTSectors*sectorSize)
	tail := make([]byte, backupGPTSectors*sectorSize)

	for _, region := range []struct {
		data []byte
		off  int64
	}{
		{head, 0},
		{tail, size - int64(len(tail))},
		{image, ubootOffset},
	} {
		current := make([]byte, len(region.data))
		if _, err := f.ReadAt(current, region.off); err != nil {
			return fmt.Errorf("failed to read %s: %w", path, err)
		}

		if bytes.Equal(current, region.data) {
			continue
		}

		if _, err := f.WriteAt(region.data, region.off); err != nil {
			return fmt.Errorf("failed to write %s: %w", path, err)
		}
	}

	return f.Sync()
}
