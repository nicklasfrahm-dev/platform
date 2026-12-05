// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestWriteEMMCBootPartitions(t *testing.T) {
	image := []byte("fip image")
	stale := []byte("old image")
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		// Initial contents of each boot partition; a missing key means the
		// partition doesn't exist.
		partitions map[string][]byte
		// Partitions expected to be written.
		written []string
		wantErr bool
	}{
		{
			name: "not an eMMC",
		},
		{
			name: "empty boot partitions",
			partitions: map[string][]byte{
				"mmcblk0boot0": make([]byte, 64),
				"mmcblk0boot1": make([]byte, 64),
			},
			written: []string{"mmcblk0boot0", "mmcblk0boot1"},
		},
		{
			name: "up to date",
			partitions: map[string][]byte{
				"mmcblk0boot0": append(bytes.Clone(image), make([]byte, 64)...),
				"mmcblk0boot1": append(bytes.Clone(image), make([]byte, 64)...),
			},
		},
		{
			name: "only boot1 stale",
			partitions: map[string][]byte{
				"mmcblk0boot0": append(bytes.Clone(image), make([]byte, 64)...),
				"mmcblk0boot1": append(bytes.Clone(stale), make([]byte, 64)...),
			},
			written: []string{"mmcblk0boot1"},
		},
		{
			name: "partition smaller than image",
			partitions: map[string][]byte{
				"mmcblk0boot0": make([]byte, 4),
				"mmcblk0boot1": make([]byte, 4),
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sysBlockPath = filepath.Join(root, "sys")
			devPath = filepath.Join(root, "dev")

			for _, dir := range []string{sysBlockPath, devPath} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			for name, contents := range tc.partitions {
				if err := os.MkdirAll(filepath.Join(sysBlockPath, name), 0o755); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(filepath.Join(sysBlockPath, name, "force_ro"), []byte("1"), 0o644); err != nil {
					t.Fatal(err)
				}

				dev := filepath.Join(devPath, name)

				if err := os.WriteFile(dev, contents, 0o644); err != nil {
					t.Fatal(err)
				}

				if err := os.Chtimes(dev, past, past); err != nil {
					t.Fatal(err)
				}
			}

			fipPath := filepath.Join(root, "u-boot.bin.sd.bin")
			if err := os.WriteFile(fipPath, image, 0o644); err != nil {
				t.Fatal(err)
			}

			err := writeEMMCBootPartitions("/dev/mmcblk0", fipPath)
			if (err != nil) != tc.wantErr {
				t.Fatalf("writeEMMCBootPartitions() error = %v, wantErr %v", err, tc.wantErr)
			}

			if tc.wantErr {
				return
			}

			for name := range tc.partitions {
				dev := filepath.Join(devPath, name)

				info, err := os.Stat(dev)
				if err != nil {
					t.Fatal(err)
				}

				wasWritten := !info.ModTime().Equal(past)
				if want := slices.Contains(tc.written, name); wasWritten != want {
					t.Errorf("%s written = %v, want %v", name, wasWritten, want)
				}

				got, err := readPrefix(dev, len(image))
				if err != nil {
					t.Fatal(err)
				}

				if !bytes.Equal(got, image) && wasWritten {
					t.Errorf("%s starts with %q, want %q", name, got, image)
				}

				forceRO, err := os.ReadFile(filepath.Join(sysBlockPath, name, "force_ro"))
				if err != nil {
					t.Fatal(err)
				}

				if string(forceRO) != "1" {
					t.Errorf("%s force_ro = %q, want it restored to \"1\"", name, forceRO)
				}
			}
		})
	}
}

func TestGetOptionsMode(t *testing.T) {
	inst := &OdroidC4Installer{}

	for _, tc := range []struct {
		name       string
		mode       string
		wantGPTArg bool
		wantOffset uint64
	}{
		{name: "default is single-sd", mode: "", wantGPTArg: true, wantOffset: partitionOffset},
		{name: "explicit sd", mode: "sd", wantGPTArg: true, wantOffset: partitionOffset},
		{name: "usb is plain gpt", mode: "usb", wantGPTArg: false, wantOffset: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := inst.GetOptions(context.Background(), odroidC4ExtraOptions{Mode: tc.mode})
			if err != nil {
				t.Fatal(err)
			}

			if got := slices.Contains(opts.KernelArgs, "gpt"); got != tc.wantGPTArg {
				t.Errorf("gpt kernel arg = %v, want %v", got, tc.wantGPTArg)
			}

			if opts.PartitionOptions.Offset != tc.wantOffset {
				t.Errorf("offset = %d, want %d", opts.PartitionOptions.Offset, tc.wantOffset)
			}
		})
	}
}
