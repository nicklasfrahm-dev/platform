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
	"strconv"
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

	// The board's devicetree compatible string. Disks other than the install
	// disk are only touched when running on the board itself, never on the
	// machine running imager.
	compatible = "friendlyarm,nanopi-r5s"

	sectorSize = 512
	// Where a bootloader on the eMMC ends at the latest: idbloader at sector 64
	// and u-boot.itb at 8 MiB, before the first partition at 16 MiB.
	loaderAreaEnd = 16 * 1024 * 1024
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
// The RK3568 BootROM loads u-boot from sector 64 of the eMMC, then the SD card,
// but can't boot NVMe or USB. This overlay's u-boot boots the SD card, then
// NVMe, then USB, skipping the eMMC. The installer picks the layout from the
// install disk:
//
//   - an SD card (or imager's loop device): single disk. u-boot goes at
//     sector 64 of the install disk, as upstream does.
//   - anything else on the board (NVMe, USB): split. The SD card becomes a
//     u-boot carrier with no partition table.
//
// The eMMC is refused as an install disk. On a split install its bootloader
// area is cleared, since the BootROM would run a bootloader there before the
// SD card's; its partitions are left alone.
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
			// Turn off NVMe and PCIe link power saving: the Kingston NV1 drives in
			// these boards drop off the bus with them on ("controller is down",
			// I/O errors), which fails the install and every boot after it.
			"nvme_core.default_ps_max_latency_us=0",
			"pcie_aspm=off",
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

	onBoard, err := isBoard()
	if err != nil {
		return err
	}

	if onBoard {
		emmc, err := findMMC(true)
		if err != nil {
			return err
		}

		if emmc != "" && emmc == filepath.Base(options.InstallDisk) {
			return fmt.Errorf("%s is the eMMC, which this overlay's u-boot doesn't boot; install to the SD card or NVMe", options.InstallDisk)
		}
	}

	if onBoard && !mmcDisk.MatchString(filepath.Base(options.InstallDisk)) {
		if err := prepareSplitBoot(options.InstallDisk, image); err != nil {
			return err
		}
	} else if err := writeAt(options.InstallDisk, image, ubootOffset); err != nil {
		return err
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

// prepareSplitBoot makes the SD card a u-boot carrier for booting Talos from
// installDisk: u-boot at sector 64 and no partition table, so u-boot finds
// nothing to boot on it (such as the Talos it may have booted from) and moves
// on. On the eMMC only the bootloader area is cleared (emmcLoaderRegions); u-boot
// skips the eMMC (see package.nix).
func prepareSplitBoot(installDisk string, image []byte) error {
	sd, err := findMMC(false)
	if err != nil {
		return err
	}

	if sd == "" {
		return fmt.Errorf("%s can't hold u-boot and there is no SD card to carry it", installDisk)
	}

	if err := writeRegions(filepath.Join(devPath, sd), append(gptRegions(), region{data: image, off: ubootOffset})); err != nil {
		return err
	}

	emmc, err := findMMC(true)
	if err != nil {
		return err
	}

	if emmc == "" {
		return nil
	}

	loader, err := emmcLoaderRegions(emmc)
	if err != nil {
		return err
	}

	return writeRegions(filepath.Join(devPath, emmc), loader)
}

// emmcLoaderRegions returns the zeroes that clear any bootloader from the eMMC
// named emmc: everything from sector 64 up to its first partition, at most
// loaderAreaEnd, and never the GPT at either end. There's nothing to clear if
// a partition starts at sector 64 or before, as no bootloader fits there. The BootROM checks the eMMC
// before the SD card, so a bootloader left there (such as the one a vendor or
// Ubuntu image installs) would run instead of the SD card's u-boot. The
// eMMC's partitions are left alone.
func emmcLoaderRegions(emmc string) ([]region, error) {
	end := int64(loaderAreaEnd)

	partitions, err := filepath.Glob(filepath.Join(sysBlockPath, emmc, emmc+"p*", "start"))
	if err != nil {
		return nil, err
	}

	for _, path := range partitions {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}

		start, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("failed to parse %s: %w", path, err)
		}

		end = min(end, start*sectorSize)
	}

	f, err := os.Open(filepath.Join(devPath, emmc))
	if err != nil {
		return nil, err
	}

	defer f.Close() //nolint:errcheck

	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("failed to get the size of %s: %w", emmc, err)
	}

	end = min(end, size-backupGPTSectors*sectorSize)
	if end <= ubootOffset {
		return nil, nil
	}

	return []region{{data: make([]byte, end-ubootOffset), off: ubootOffset}}, nil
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

// findMMC returns the block device name of the eMMC (emmc: the MMC device with
// boot0 hardware partitions) or the SD card (the one without), or "" if there
// is none.
func findMMC(emmc bool) (string, error) {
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

		_, err := os.Stat(filepath.Join(sysBlockPath, name+"boot0"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}

		if (err == nil) == emmc {
			found = append(found, name)
		}
	}

	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("found more than one MMC device of a kind: %v", found)
	}
}

// region is data to write at off, or off bytes before the end of the disk if
// off is negative.
type region struct {
	data []byte
	off  int64
}

// gptRegions erases both GPT copies and the protective MBR.
func gptRegions() []region {
	return []region{
		{data: make([]byte, primaryGPTSectors*sectorSize), off: 0},
		{data: make([]byte, backupGPTSectors*sectorSize), off: -backupGPTSectors * sectorSize},
	}
}

// writeRegions writes regions to the disk at path. Regions that already hold
// the right contents aren't rewritten, so most upgrades don't write at all,
// and a disk that needs writing must not be in use.
//
// If a u-boot write is interrupted, the SD card needs reflashing by hand.
func writeRegions(path string, regions []region) error {
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_CLOEXEC, 0o666)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", path, err)
	}

	defer f.Close() //nolint:errcheck

	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return fmt.Errorf("failed to get the size of %s: %w", path, err)
	}

	resolved := make([]region, len(regions))

	for i, r := range regions {
		if r.off < 0 {
			r.off += size
		}

		if r.off < 0 || r.off+int64(len(r.data)) > size {
			return fmt.Errorf("%s is too small: %d bytes", path, size)
		}

		for _, prev := range resolved[:i] {
			if r.off < prev.off+int64(len(prev.data)) && prev.off < r.off+int64(len(r.data)) {
				return fmt.Errorf("%s is too small: %d bytes", path, size)
			}
		}

		resolved[i] = r
	}

	var stale []region

	for _, r := range resolved {
		current := make([]byte, len(r.data))
		if _, err := f.ReadAt(current, r.off); err != nil {
			return fmt.Errorf("failed to read %s: %w", path, err)
		}

		if !bytes.Equal(current, r.data) {
			stale = append(stale, r)
		}
	}

	if len(stale) == 0 {
		return nil
	}

	if err := ensureNotInUse(path); err != nil {
		return err
	}

	for _, r := range stale {
		if _, err := f.WriteAt(r.data, r.off); err != nil {
			return fmt.Errorf("failed to write %s: %w", path, err)
		}
	}

	return f.Sync()
}

// ensureNotInUse fails if disk or any of its partitions is mounted or
// otherwise claimed: the kernel refuses an exclusive open of a whole disk
// while one of its partitions is held. Keeps the installer from rewriting a
// disk the running system still uses.
func ensureNotInUse(disk string) error {
	fd, err := unix.Open(disk, unix.O_RDONLY|unix.O_EXCL|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.EBUSY) {
		return fmt.Errorf("%s is in use; unmount it or remove it and install again", disk)
	} else if err != nil {
		return fmt.Errorf("failed to open %s: %w", disk, err)
	}

	return unix.Close(fd)
}
