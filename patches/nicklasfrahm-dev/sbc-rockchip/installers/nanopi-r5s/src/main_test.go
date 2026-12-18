// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/overlay"
)

const diskSize = 16 << 20

func TestIsBoard(t *testing.T) {
	for _, tc := range []struct {
		name string
		// Contents of the compatible file; nil means it doesn't exist.
		compatible []byte
		want       bool
	}{
		{
			name: "no devicetree",
		},
		{
			name:       "nanopi r5s",
			compatible: []byte("friendlyarm,nanopi-r5s\x00rockchip,rk3568\x00"),
			want:       true,
		},
		{
			name:       "other board",
			compatible: []byte("friendlyarm,nanopi-r5c\x00rockchip,rk3568\x00"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compatiblePath = filepath.Join(t.TempDir(), "compatible")

			if tc.compatible != nil {
				if err := os.WriteFile(compatiblePath, tc.compatible, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			got, err := isBoard()
			if err != nil {
				t.Fatal(err)
			}

			if got != tc.want {
				t.Errorf("isBoard() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFindMMC(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entries  []string
		wantEMMC string
		wantSD   string
		wantErr  bool
	}{
		{
			name:    "no mmc",
			entries: []string{"nvme0n1", "loop0"},
		},
		{
			name:    "sd card only",
			entries: []string{"mmcblk0", "mmcblk0p1"},
			wantSD:  "mmcblk0",
		},
		{
			name: "sd card and emmc",
			entries: []string{
				"mmcblk0", "mmcblk0p1",
				"mmcblk1", "mmcblk1p1", "mmcblk1boot0", "mmcblk1boot1",
				"nvme0n1",
			},
			wantEMMC: "mmcblk1",
			wantSD:   "mmcblk0",
		},
		{
			name:    "two emmcs",
			entries: []string{"mmcblk0", "mmcblk0boot0", "mmcblk1", "mmcblk1boot0"},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sysBlockPath = t.TempDir()

			for _, entry := range tc.entries {
				if err := os.MkdirAll(filepath.Join(sysBlockPath, entry), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			gotEMMC, err := findMMC(true)
			if (err != nil) != tc.wantErr {
				t.Fatalf("findMMC(true) error = %v, wantErr %v", err, tc.wantErr)
			}

			if gotEMMC != tc.wantEMMC {
				t.Errorf("findMMC(true) = %q, want %q", gotEMMC, tc.wantEMMC)
			}

			gotSD, err := findMMC(false)
			if err != nil {
				t.Fatal(err)
			}

			if gotSD != tc.wantSD {
				t.Errorf("findMMC(false) = %q, want %q", gotSD, tc.wantSD)
			}
		})
	}
}

// The regions of a split install's SD card: both GPTs erased, u-boot at sector 64.
func TestWriteRegions(t *testing.T) {
	image := bytes.Repeat([]byte("u-boot"), 1000)
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		// Initial disk contents, built from a zeroed disk of the given size.
		size  int64
		setup func(disk []byte)
		// Whether writeRegions is expected to write to the disk.
		written bool
		wantErr bool
	}{
		{
			name: "gpt and old u-boot",
			size: diskSize,
			setup: func(disk []byte) {
				copy(disk[sectorSize:], "EFI PART")
				copy(disk[len(disk)-sectorSize:], "EFI PART")
				copy(disk[ubootOffset:], "old u-boot")
			},
			written: true,
		},
		{
			name:    "blank",
			size:    diskSize,
			written: true,
		},
		{
			name: "up to date",
			size: diskSize,
			setup: func(disk []byte) {
				copy(disk[ubootOffset:], image)
			},
		},
		{
			name:    "too small",
			size:    ubootOffset + int64(len(image)),
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disk := make([]byte, tc.size)
			if tc.setup != nil {
				tc.setup(disk)
			}

			path := filepath.Join(t.TempDir(), "mmcblk0")
			if err := os.WriteFile(path, disk, 0o644); err != nil {
				t.Fatal(err)
			}

			if err := os.Chtimes(path, past, past); err != nil {
				t.Fatal(err)
			}

			err := writeRegions(path, append(gptRegions(), region{data: image, off: ubootOffset}))
			if (err != nil) != tc.wantErr {
				t.Fatalf("writeRegions() error = %v, wantErr %v", err, tc.wantErr)
			}

			if tc.wantErr {
				return
			}

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			want := make([]byte, tc.size)
			copy(want[ubootOffset:], image)

			if !bytes.Equal(got, want) {
				t.Error("disk doesn't hold just u-boot at sector 64 with both GPTs erased")
			}

			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}

			if written := !info.ModTime().Equal(past); written != tc.written {
				t.Errorf("written = %v, want %v", written, tc.written)
			}
		})
	}
}

func TestInstall(t *testing.T) {
	ubootImage := []byte("u-boot-rockchip")
	grubImage := []byte("grub")
	dtbBlob := []byte("dtb")

	for _, tc := range []struct {
		name        string
		onBoard     bool
		installDisk string
		// Which of the SD card (mmcblk0) and the eMMC (mmcblk1) exist.
		withSD, withEMMC bool
		wantErr          bool
		// Disks expected to hold u-boot at sector 64, and disks expected to have
		// lost their partition tables.
		wantUBoot  []string
		wantErased []string
		// eMMCs expected to have lost the bootloader before their first
		// partition, but kept their partition tables.
		wantLoaderCleared []string
	}{
		{
			name:        "imager",
			installDisk: "loop0",
			withSD:      true,
			withEMMC:    true,
			wantUBoot:   []string{"loop0"},
		},
		{
			name:        "eMMC refused",
			onBoard:     true,
			installDisk: "mmcblk1",
			withSD:      true,
			withEMMC:    true,
			wantErr:     true,
		},
		{
			name:        "single SD card",
			onBoard:     true,
			installDisk: "mmcblk0",
			withSD:      true,
			withEMMC:    true,
			wantUBoot:   []string{"mmcblk0"},
		},
		{
			name:              "NVMe clears the eMMC bootloader",
			onBoard:           true,
			installDisk:       "nvme0n1",
			withSD:            true,
			withEMMC:          true,
			wantUBoot:         []string{"mmcblk0"},
			wantErased:        []string{"mmcblk0"},
			wantLoaderCleared: []string{"mmcblk1"},
		},
		{
			name:        "NVMe without an eMMC",
			onBoard:     true,
			installDisk: "nvme0n1",
			withSD:      true,
			wantUBoot:   []string{"mmcblk0"},
			wantErased:  []string{"mmcblk0"},
		},
		{
			name:        "NVMe without an SD card",
			onBoard:     true,
			installDisk: "nvme0n1",
			withEMMC:    true,
			wantErr:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sysBlockPath = filepath.Join(root, "sys")
			devPath = filepath.Join(root, "dev")
			compatiblePath = filepath.Join(root, "compatible")
			artifacts := filepath.Join(root, "artifacts")
			mountPrefix := filepath.Join(root, "mnt")

			disks := []string{tc.installDisk}
			if tc.withSD {
				disks = append(disks, "mmcblk0")
			}

			if tc.withEMMC {
				disks = append(disks, "mmcblk1")

				if err := os.MkdirAll(filepath.Join(sysBlockPath, "mmcblk1boot0"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			files := map[string][]byte{
				filepath.Join(artifacts, uboot):            ubootImage,
				filepath.Join(artifacts, grubEFI):          grubImage,
				filepath.Join(artifacts, "arm64/dtb", dtb): dtbBlob,
			}

			for _, disk := range disks {
				if err := os.MkdirAll(filepath.Join(sysBlockPath, disk), 0o755); err != nil {
					t.Fatal(err)
				}

				// Stand-ins for a primary and a backup GPT header.
				contents := make([]byte, diskSize)
				copy(contents[sectorSize:], "EFI PART")
				copy(contents[diskSize-sectorSize:], "EFI PART")

				// Stand-ins for a vendor bootloader on the eMMC.
				if disk == "mmcblk1" {
					copy(contents[ubootOffset:], "IDBLOADER")
					copy(contents[8<<20:], "UBOOT-ITB")
				}
				files[filepath.Join(devPath, disk)] = contents
			}

			if tc.onBoard {
				files[compatiblePath] = []byte(compatible + "\x00rockchip,rk3568\x00")
			}

			for path, contents := range files {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(path, contents, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			err := (&NanoPiR5SInstaller{}).Install(context.Background(), overlay.InstallOptions[nanoPiR5SExtraOptions]{
				InstallDisk:   filepath.Join(devPath, tc.installDisk),
				MountPrefix:   mountPrefix,
				ArtifactsPath: artifacts,
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Install() error = %v, wantErr %v", err, tc.wantErr)
			}

			if tc.wantErr {
				return
			}

			for path, want := range map[string][]byte{
				filepath.Join(mountPrefix, grubEFIDst):           grubImage,
				filepath.Join(mountPrefix, "/boot/EFI/dtb", dtb): dtbBlob,
			} {
				got, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}

				if !bytes.Equal(got, want) {
					t.Errorf("%s = %q, want %q", path, got, want)
				}
			}

			for _, disk := range disks {
				contents, err := os.ReadFile(filepath.Join(devPath, disk))
				if err != nil {
					t.Fatal(err)
				}

				hasUBoot := bytes.Equal(contents[ubootOffset:ubootOffset+int64(len(ubootImage))], ubootImage)
				if want := slices.Contains(tc.wantUBoot, disk); hasUBoot != want {
					t.Errorf("u-boot on %s = %v, want %v", disk, hasUBoot, want)
				}

				erased := !bytes.Contains(contents[:sectorSize*2], []byte("EFI PART")) &&
					!bytes.Contains(contents[diskSize-sectorSize:], []byte("EFI PART"))
				loaderCleared := disk == "mmcblk1" &&
					!bytes.Contains(contents, []byte("IDBLOADER")) && !bytes.Contains(contents, []byte("UBOOT-ITB"))
				if want := slices.Contains(tc.wantLoaderCleared, disk); loaderCleared != want {
					t.Errorf("%s bootloader cleared = %v, want %v", disk, loaderCleared, want)
				}

				if want := slices.Contains(tc.wantErased, disk); erased != want {
					t.Errorf("%s partition tables erased = %v, want %v", disk, erased, want)
				}
			}
		})
	}
}

func TestEMMCLoaderRegions(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int64
		// Start sectors of the eMMC's partitions.
		partitions []int64
		// The expected end of the cleared area; 0 means nothing to clear.
		wantEnd int64
	}{
		{
			name:    "no partitions",
			size:    32 << 20,
			wantEnd: loaderAreaEnd,
		},
		{
			name:       "partition at 16 MiB",
			size:       32 << 20,
			partitions: []int64{32768},
			wantEnd:    loaderAreaEnd,
		},
		{
			name:       "partition at 1 MiB",
			size:       32 << 20,
			partitions: []int64{65536, 2048},
			wantEnd:    1 << 20,
		},
		{
			name:       "partition at sector 64",
			size:       32 << 20,
			partitions: []int64{64},
		},
		{
			name:    "small disk keeps its backup GPT",
			size:    4 << 20,
			wantEnd: 4<<20 - backupGPTSectors*sectorSize,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sysBlockPath = filepath.Join(root, "sys")
			devPath = filepath.Join(root, "dev")

			for i, start := range tc.partitions {
				dir := filepath.Join(sysBlockPath, "mmcblk1", fmt.Sprintf("mmcblk1p%d", i+1))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(filepath.Join(dir, "start"), []byte(fmt.Sprintf("%d\n", start)), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if err := os.MkdirAll(devPath, 0o755); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(devPath, "mmcblk1"), make([]byte, tc.size), 0o644); err != nil {
				t.Fatal(err)
			}

			regions, err := emmcLoaderRegions("mmcblk1")
			if err != nil {
				t.Fatal(err)
			}

			if tc.wantEnd == 0 {
				if len(regions) != 0 {
					t.Errorf("regions = %d, want none", len(regions))
				}

				return
			}

			if len(regions) != 1 {
				t.Fatalf("regions = %d, want 1", len(regions))
			}

			if got := regions[0].off; got != ubootOffset {
				t.Errorf("start = %d, want %d", got, ubootOffset)
			}

			if got := regions[0].off + int64(len(regions[0].data)); got != tc.wantEnd {
				t.Errorf("end = %d, want %d", got, tc.wantEnd)
			}
		})
	}
}

// The NVMe on pcie3x2 drops off the bus with power saving on, so the kernel
// args must turn it off.
func TestGetOptions(t *testing.T) {
	opts, err := (&NanoPiR5SInstaller{}).GetOptions(context.Background(), nanoPiR5SExtraOptions{})
	if err != nil {
		t.Fatal(err)
	}

	for _, arg := range []string{"nvme_core.default_ps_max_latency_us=0", "pcie_aspm=off", "console=ttyS2,1500000n8"} {
		if !slices.Contains(opts.KernelArgs, arg) {
			t.Errorf("kernel args %v lack %q", opts.KernelArgs, arg)
		}
	}

	if opts.PartitionOptions.Offset != partitionOffset {
		t.Errorf("offset = %d, want %d", opts.PartitionOptions.Offset, partitionOffset)
	}
}
