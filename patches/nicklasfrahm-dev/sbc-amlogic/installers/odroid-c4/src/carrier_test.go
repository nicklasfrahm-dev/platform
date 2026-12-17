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

	"github.com/google/uuid"
	"github.com/siderolabs/go-blockdevice/v2/partitioning/gpt"
	"github.com/siderolabs/talos/pkg/machinery/overlay"
)

const (
	testDiskSize = 64 * 1024 * 1024
	// Stands in for a FAT boot sector on a Talos ESP.
	espMarker = "TALOS-ESP"
)

var typeLinux = uuid.MustParse("0FC63DAF-8483-4772-8E79-3D69D8477DE4")

// testFIP returns a stand-in FIP of the real one's size (~1.2 MiB).
func testFIP(fill byte) []byte {
	return bytes.Repeat([]byte{fill}, 1200*1024)
}

// talosDisk writes a disk image at path laid out the way imager partitions an
// install disk (entries at LBA 4097), with a marker at the start of the ESP.
// With relocate it is also finalised like a booted single-microSD card: GPT
// relocated, FIP at sector 1.
func talosDisk(t *testing.T, path string, relocate bool) {
	t.Helper()

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	defer f.Close() //nolint:errcheck

	if err := f.Truncate(testDiskSize); err != nil {
		t.Fatal(err)
	}

	table, err := gpt.New(&fileDevice{f: f, size: testDiskSize}, gpt.WithSkipLBAs(partitionOffset))
	if err != nil {
		t.Fatal(err)
	}

	var esp gpt.Partition

	for i, p := range []struct {
		name     string
		size     uint64
		typeGUID uuid.UUID
	}{
		{"EFI", 16 * 1024 * 1024, typeESP},
		{"BIOS", 1024 * 1024, uuid.MustParse("21686148-6449-6E6F-744E-656564454649")},
		{"BOOT", 16 * 1024 * 1024, typeLinux},
		{"META", 1024 * 1024, typeLinux},
	} {
		_, entry, err := table.AllocatePartition(p.size, p.name, p.typeGUID)
		if err != nil {
			t.Fatal(err)
		}

		if i == 0 {
			esp = entry
		}
	}

	if err := table.Write(); err != nil {
		t.Fatal(err)
	}

	if _, err := f.WriteAt([]byte(espMarker), int64(esp.FirstLBA)*sectorSize); err != nil {
		t.Fatal(err)
	}

	if relocate {
		if err := writeFIPAndRelocateGPT(path, testFIP(0xcd)); err != nil {
			t.Fatal(err)
		}
	}
}

// partitionNames reads the GPT on path the way Talos and u-boot do (falling
// back to the backup header) and returns its partition names.
func partitionNames(t *testing.T, path string) []string {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	defer f.Close() //nolint:errcheck

	table, err := gpt.Read(&fileDevice{f: f, size: testDiskSize})
	if err != nil {
		t.Fatal(err)
	}

	var names []string

	for _, p := range table.Partitions() {
		if p != nil {
			names = append(names, p.Name)
		}
	}

	return names
}

// assertCarrier checks path is a booting u-boot carrier holding fip: one empty
// ESP in a relocated GPT, the FIP at sector 1.
func assertCarrier(t *testing.T, path string, fip []byte) {
	t.Helper()

	if names := partitionNames(t, path); len(names) != 1 || names[0] != "EFI" {
		t.Errorf("partitions = %v, want [EFI]", names)
	}

	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(disk[sectorSize:len(fip)], fip[sectorSize:]) {
		t.Error("FIP not at sector 1")
	}

	if bytes.Contains(disk, []byte(espMarker)) {
		t.Error("the old ESP is still there")
	}

	if _, altLBA := validHeader(t, readSector(t, path, testDiskSize/sectorSize-1)); altLBA != relocatedHeaderLBA {
		t.Errorf("backup header points at LBA %d, want %d", altLBA, relocatedHeaderLBA)
	}
}

func TestConvertToCarrier(t *testing.T) {
	fip := testFIP(0xab)

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, path string)
	}{
		{
			name: "single-microSD Talos card",
			setup: func(t *testing.T, path string) {
				talosDisk(t, path, true)
			},
		},
		{
			name: "card with a standard GPT",
			setup: func(t *testing.T, path string) {
				talosDisk(t, path, false)
			},
		},
		{
			name: "blank card",
			setup: func(t *testing.T, path string) {
				if err := os.WriteFile(path, make([]byte, testDiskSize), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mmcblk0")
			tc.setup(t, path)

			if err := convertToCarrier(path, fip); err != nil {
				t.Fatal(err)
			}

			assertCarrier(t, path, fip)

			// An upgrade with the same FIP leaves the carrier byte-identical.
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			if err := convertToCarrier(path, fip); err != nil {
				t.Fatal(err)
			}

			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(before, after) {
				t.Error("converting a carrier again changed it")
			}

			// An upgrade with a new FIP only replaces the FIP.
			newFIP := testFIP(0xef)
			if err := convertToCarrier(path, newFIP); err != nil {
				t.Fatal(err)
			}

			assertCarrier(t, path, newFIP)
		})
	}
}

func TestInstallLayout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		onBoard     bool
		installDisk string
		// Whether a microSD card holding a single-microSD Talos install exists.
		withSD  bool
		wantErr bool
		// Checks on the disks after Install.
		check func(t *testing.T, devPath string, fip []byte)
	}{
		{
			name:        "imager",
			installDisk: "loop0",
			withSD:      true,
			check: func(t *testing.T, devPath string, _ []byte) {
				// The loop device has no GPT yet, so it's left alone, and so is the
				// host's microSD card.
				if disk, _ := os.ReadFile(filepath.Join(devPath, "loop0")); !bytes.Equal(disk, make([]byte, testDiskSize)) {
					t.Error("loop device was written")
				}

				if names := partitionNames(t, filepath.Join(devPath, "mmcblk0")); len(names) != 4 {
					t.Errorf("microSD partitions = %v, want it untouched", names)
				}
			},
		},
		{
			name:        "single microSD",
			onBoard:     true,
			installDisk: "mmcblk0",
			withSD:      true,
			check: func(t *testing.T, devPath string, fip []byte) {
				disk, err := os.ReadFile(filepath.Join(devPath, "mmcblk0"))
				if err != nil {
					t.Fatal(err)
				}

				if !bytes.Equal(disk[sectorSize:len(fip)], fip[sectorSize:]) {
					t.Error("FIP not at sector 1 of the install disk")
				}

				if names := partitionNames(t, filepath.Join(devPath, "mmcblk0")); len(names) != 4 {
					t.Errorf("partitions = %v, want Talos' four", names)
				}
			},
		},
		{
			name:        "usb with a Talos microSD",
			onBoard:     true,
			installDisk: "sda",
			withSD:      true,
			check: func(t *testing.T, devPath string, fip []byte) {
				assertCarrier(t, filepath.Join(devPath, "mmcblk0"), fip)

				// The USB disk keeps its standard GPT: primary header at LBA 1.
				if !isGPTHeader(readSector(t, filepath.Join(devPath, "sda"), 1), 1) {
					t.Error("USB disk's primary GPT header moved")
				}
			},
		},
		{
			name:        "usb without a microSD",
			onBoard:     true,
			installDisk: "sda",
			wantErr:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sysBlockPath = filepath.Join(root, "sys")
			devPath = filepath.Join(root, "dev")
			compatiblePath = filepath.Join(root, "compatible")
			artifacts := filepath.Join(root, "artifacts")
			fipImage := testFIP(0xab)

			for _, dir := range []string{sysBlockPath, devPath} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			if tc.onBoard {
				if err := os.WriteFile(compatiblePath, []byte(compatible+"\x00amlogic,sm1\x00"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if tc.withSD {
				if err := os.Mkdir(filepath.Join(sysBlockPath, "mmcblk0"), 0o755); err != nil {
					t.Fatal(err)
				}

				talosDisk(t, filepath.Join(devPath, "mmcblk0"), true)
			}

			// What a fresh Talos install leaves on the install disk: imager's GPT
			// with the primary header at LBA 1 (none yet on imager's loop device).
			switch tc.installDisk {
			case "loop0":
				if err := os.WriteFile(filepath.Join(devPath, "loop0"), make([]byte, testDiskSize), 0o644); err != nil {
					t.Fatal(err)
				}
			case "mmcblk0":
				talosDisk(t, filepath.Join(devPath, "mmcblk0"), false)
			default:
				talosDisk(t, filepath.Join(devPath, tc.installDisk), false)
			}

			for path, contents := range map[string][]byte{
				filepath.Join(artifacts, fip):              fipImage,
				filepath.Join(artifacts, grubEFI):          []byte("grub"),
				filepath.Join(artifacts, "arm64/dtb", dtb): []byte("dtb"),
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(path, contents, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			err := (&OdroidC4Installer{}).Install(context.Background(), overlay.InstallOptions[odroidC4ExtraOptions]{
				InstallDisk:   filepath.Join(devPath, tc.installDisk),
				MountPrefix:   filepath.Join(root, "mnt"),
				ArtifactsPath: artifacts,
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Install() error = %v, wantErr %v", err, tc.wantErr)
			}

			if tc.check != nil {
				tc.check(t, devPath, fipImage)
			}
		})
	}
}
