// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/siderolabs/go-blockdevice/v2/partitioning/gpt"
)

// TestFlashScriptProducesBootableLayout runs the real flash/single-sd-gpt.sh
// over a normal GPT image written to a larger "card" and checks, with the real
// go-blockdevice, that the result is a valid single-microSD layout and that
// Talos' first-boot rewrite then leaves the FIP intact.
func TestFlashScriptProducesBootableLayout(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	script, err := filepath.Abs("../flash/single-sd-gpt.sh")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "card.img")

	// A normal 256 MiB image (primary @ LBA 1, entries @ 4097), then written to
	// a larger 384 MiB card so the backup must move.
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.Truncate(256 * 1024 * 1024); err != nil {
		t.Fatal(err)
	}

	f.Close() //nolint:errcheck

	if _, err := imagerTable(path, []partSpec{
		{name: "EFI", size: 32 * 1024 * 1024, typeGUID: typeESP},
		{name: "BIOS", size: 1 * 1024 * 1024, typeGUID: typeBIOS},
		{name: "BOOT", size: 100 * 1024 * 1024, typeGUID: typeLinux},
	}); err != nil {
		t.Fatal(err)
	}

	if err := os.Truncate(path, 384*1024*1024); err != nil {
		t.Fatal(err)
	}

	cardLastLBA := uint64(384*1024*1024/sectorSize - 1)

	// Stand-in FIP: garbage with a recognisable marker, no GPT signature.
	fipPath := filepath.Join(dir, "fip.bin")
	fip := bytes.Repeat([]byte{0xAB}, 1200*1024)
	copy(fip, []byte("UBOOTFIP"))
	copy(fip[sectorSize:], []byte("FIP@SECTOR1"))

	if err := os.WriteFile(fipPath, fip, 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bash, script, path, fipPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("single-sd-gpt.sh failed: %v\n%s", err, out)
	}

	afterFlash, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Primary relocated to LBA 4096; backup at the card's last LBA; FIP at
	// sector 1 (LBA 1 is no longer a GPT header).
	if !isHeaderAt(afterFlash, relocatedHeaderLBA, relocatedHeaderLBA) {
		t.Error("no valid relocated primary header at LBA 4096")
	}

	if !isHeaderAt(afterFlash, cardLastLBA, cardLastLBA) {
		t.Error("no valid backup header at the card's last LBA")
	}

	if string(afterFlash[sectorSize:sectorSize+11]) != "FIP@SECTOR1" {
		t.Error("FIP not written at sector 1")
	}

	if bytes.Equal(afterFlash[sectorSize:sectorSize+8], []byte("EFI PART")) {
		t.Error("LBA 1 is a GPT header; it must be the FIP")
	}

	// go-blockdevice reads it (via the backup header) and a first-boot rewrite
	// keeps the FIP byte-identical.
	dev, err := openDevice(path)
	if err != nil {
		t.Fatal(err)
	}

	table, err := gpt.Read(dev)
	if err != nil {
		t.Fatalf("go-blockdevice could not read the flashed card: %v", err)
	}

	if parts := table.Partitions(); len(parts) < 3 {
		t.Fatalf("go-blockdevice saw %d partitions, want 3", len(parts))
	}

	if _, _, err := table.AllocatePartition(64*1024*1024, "EPHEMERAL", uuid.New()); err != nil {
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

	const fipLen = 1200 * 1024
	if !bytes.Equal(afterFlash[:440], afterBoot[:440]) || !bytes.Equal(afterFlash[sectorSize:fipLen], afterBoot[sectorSize:fipLen]) {
		t.Error("the FIP or MBR boot code changed during the first-boot rewrite")
	}
}

// isHeaderAt reports whether the sector at lba is a GPT header with my_lba.
func isHeaderAt(disk []byte, lba, myLBA uint64) bool {
	off := int(lba) * sectorSize
	if off+sectorSize > len(disk) {
		return false
	}

	sector := disk[off : off+sectorSize]

	return bytes.Equal(sector[0:8], []byte("EFI PART")) &&
		binary.LittleEndian.Uint64(sector[24:]) == myLBA
}
