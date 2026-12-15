// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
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

func TestFindEMMC(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []string
		want    string
		wantErr bool
	}{
		{
			name:    "no mmc",
			entries: []string{"nvme0n1", "loop0"},
		},
		{
			name:    "sd card only",
			entries: []string{"mmcblk0", "mmcblk0p1"},
		},
		{
			name: "sd card and emmc",
			entries: []string{
				"mmcblk0", "mmcblk0p1",
				"mmcblk1", "mmcblk1p1", "mmcblk1boot0", "mmcblk1boot1",
				"nvme0n1",
			},
			want: "mmcblk1",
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

			got, err := findEMMC()
			if (err != nil) != tc.wantErr {
				t.Fatalf("findEMMC() error = %v, wantErr %v", err, tc.wantErr)
			}

			if got != tc.want {
				t.Errorf("findEMMC() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPrepareEMMC(t *testing.T) {
	image := bytes.Repeat([]byte("u-boot"), 1000)
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		// Initial disk contents, built from a zeroed disk of the given size.
		size  int64
		setup func(disk []byte)
		// Whether prepareEMMC is expected to write to the disk.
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

			path := filepath.Join(t.TempDir(), "mmcblk1")
			if err := os.WriteFile(path, disk, 0o644); err != nil {
				t.Fatal(err)
			}

			if err := os.Chtimes(path, past, past); err != nil {
				t.Fatal(err)
			}

			err := prepareEMMC(path, image)
			if (err != nil) != tc.wantErr {
				t.Fatalf("prepareEMMC() error = %v, wantErr %v", err, tc.wantErr)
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
		// Whether u-boot is expected on the eMMC.
		emmcWritten bool
	}{
		{
			name:        "imager",
			installDisk: "loop0",
		},
		{
			name:        "nvme on the board",
			onBoard:     true,
			installDisk: "nvme0n1",
			emmcWritten: true,
		},
		{
			name:        "emmc on the board",
			onBoard:     true,
			installDisk: "mmcblk1",
			emmcWritten: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sysBlockPath = filepath.Join(root, "sys")
			devPath = filepath.Join(root, "dev")
			compatiblePath = filepath.Join(root, "compatible")
			artifacts := filepath.Join(root, "artifacts")
			mountPrefix := filepath.Join(root, "mnt")

			for _, entry := range []string{"mmcblk1", "mmcblk1boot0", tc.installDisk} {
				if err := os.MkdirAll(filepath.Join(sysBlockPath, entry), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			files := map[string][]byte{
				filepath.Join(devPath, "mmcblk1"):          make([]byte, diskSize),
				filepath.Join(devPath, tc.installDisk):     make([]byte, diskSize),
				filepath.Join(artifacts, uboot):            ubootImage,
				filepath.Join(artifacts, grubEFI):          grubImage,
				filepath.Join(artifacts, "arm64/dtb", dtb): dtbBlob,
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

			installer := &NanoPiR5SInstaller{}

			if err := installer.Install(context.Background(), overlay.InstallOptions[nanoPiR5SExtraOptions]{
				InstallDisk:   filepath.Join(devPath, tc.installDisk),
				MountPrefix:   mountPrefix,
				ArtifactsPath: artifacts,
			}); err != nil {
				t.Fatal(err)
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

			hasUBoot := func(name string) bool {
				disk, err := os.ReadFile(filepath.Join(devPath, name))
				if err != nil {
					t.Fatal(err)
				}

				return bytes.Equal(disk[ubootOffset:ubootOffset+int64(len(ubootImage))], ubootImage)
			}

			if !hasUBoot(tc.installDisk) {
				t.Error("u-boot not written to the install disk")
			}

			if got := hasUBoot("mmcblk1"); got != tc.emmcWritten {
				t.Errorf("u-boot on the eMMC = %v, want %v", got, tc.emmcWritten)
			}
		})
	}
}
