// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/siderolabs/go-blockdevice/v2/partitioning/gpt"
)

// TestFIPSurvivesTalosRewrite reproduces, against the real go-blockdevice Talos
// uses, the invariant the single-microSD layout depends on: after the installer
// relocates the GPT and Talos' first-boot STATE/EPHEMERAL creation rewrites the
// partition table, the FIP at sector 1 and the MBR boot code are byte-identical.
func TestFIPSurvivesTalosRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.img")

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.Truncate(256 * 1024 * 1024); err != nil {
		t.Fatal(err)
	}

	f.Close() //nolint:errcheck

	// 1. imager-shaped table (entries at LBA 4097), then the installer transform.
	if _, err := imagerTable(path, []partSpec{{name: "BOOT", size: 64 * 1024 * 1024, typeGUID: typeLinux}}); err != nil {
		t.Fatal(err)
	}

	if err := relocateAndWriteFIP(path); err != nil {
		t.Fatal(err)
	}

	afterInstall, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Simulate first boot: go-blockdevice reads the table (via the backup
	//    header, since LBA 1 is the FIP) and adds the EPHEMERAL partition.
	dev, err := openDevice(path)
	if err != nil {
		t.Fatal(err)
	}

	table, err := gpt.Read(dev)
	if err != nil {
		t.Fatalf("go-blockdevice could not read the relocated table: %v", err)
	}

	if parts := table.Partitions(); len(parts) == 0 || parts[0] == nil {
		t.Fatal("go-blockdevice found no partitions via the backup header")
	}

	if _, _, err := table.AllocatePartition(128*1024*1024, "EPHEMERAL", uuid.New()); err != nil {
		t.Fatal(err)
	}

	if err := table.Write(); err != nil {
		t.Fatal(err)
	}

	dev.Close() //nolint:errcheck

	afterBoot, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// 3. The invariant: the FIP and MBR boot code are untouched by the rewrite.
	const fipLen = 1200 * 1024

	if !bytes.Equal(afterInstall[:440], afterBoot[:440]) {
		t.Error("MBR boot code (bytes 0-439) changed during the first-boot rewrite")
	}

	if !bytes.Equal(afterInstall[sectorSize:fipLen], afterBoot[sectorSize:fipLen]) {
		t.Error("FIP (sector 1 onwards) changed during the first-boot rewrite")
	}

	if string(afterBoot[sectorSize:sectorSize+11]) != "FIP@SECTOR1" {
		t.Error("FIP marker at sector 1 not intact")
	}

	// And the primary header is at H=4096 (where go-blockdevice rewrote it), not
	// over the FIP at LBA 1.
	if lba := binary.LittleEndian.Uint64(afterBoot[4096*sectorSize+24:]); lba != 4096 {
		t.Errorf("primary header my_lba = %d, want 4096", lba)
	}

	if sig := afterBoot[sectorSize : sectorSize+8]; bytes.Equal(sig, []byte("EFI PART")) {
		t.Error("LBA 1 holds a GPT header; it must stay the FIP")
	}

	// Sanity: the rewritten primary header's CRC is valid.
	ph := afterBoot[4096*sectorSize : 4096*sectorSize+sectorSize]
	size := binary.LittleEndian.Uint32(ph[12:])
	check := bytes.Clone(ph)
	binary.LittleEndian.PutUint32(check[16:], 0)

	if crc32.ChecksumIEEE(check[:size]) != binary.LittleEndian.Uint32(ph[16:]) {
		t.Error("rewritten primary header CRC invalid")
	}
}
