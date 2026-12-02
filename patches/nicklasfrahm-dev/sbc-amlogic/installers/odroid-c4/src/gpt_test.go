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
)

// diskSectors is the size of the synthetic test disk. It must be large enough to
// hold the relocated header (LBA 4096), its entries and the first partition at
// LBA 6144, plus the backup GPT at the end.
const diskSectors = 8192

// makeHeader builds a 512-byte GPT header sector with a valid CRC.
func makeHeader(myLBA, altLBA, entriesLBA uint64) []byte {
	h := make([]byte, sectorSize)
	copy(h[gptSignatureOff:], gptSignature)
	binary.LittleEndian.PutUint32(h[gptHeaderSizeOff:], gptMinHeaderSize)
	binary.LittleEndian.PutUint64(h[gptMyLBAOff:], myLBA)
	binary.LittleEndian.PutUint64(h[gptAlternateLBAOff:], altLBA)
	binary.LittleEndian.PutUint64(h[gptEntriesLBAOff:], entriesLBA)
	// first/last usable LBA, a couple of fields the transform doesn't touch.
	binary.LittleEndian.PutUint64(h[40:], 6144)
	binary.LittleEndian.PutUint64(h[48:], diskSectors-33)
	_ = putHeaderCRC(h)

	return h
}

// imagerDisk writes a fresh, imager-style GPT disk (primary @ LBA 1, entries @
// LBA 4097, backup @ last LBA) into a temp file and returns its path. The
// protective MBR carries the 0xEE entry and 0x55AA signature the imager leaves.
func imagerDisk(t *testing.T, entriesLBA uint64) string {
	t.Helper()

	disk := make([]byte, diskSectors*sectorSize)
	lastLBA := uint64(diskSectors - 1)

	// protective MBR
	disk[446] = 0x00
	disk[446+4] = 0xEE
	disk[510], disk[511] = 0x55, 0xAA

	copy(disk[1*sectorSize:], makeHeader(1, lastLBA, entriesLBA))
	copy(disk[lastLBA*sectorSize:], makeHeader(lastLBA, 1, diskSectors-33))

	path := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(path, disk, 0o644); err != nil {
		t.Fatal(err)
	}

	return path
}

// readSector reads one 512-byte sector at the given LBA.
func readSector(t *testing.T, path string, lba uint64) []byte {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	defer f.Close() //nolint:errcheck

	buf := make([]byte, sectorSize)
	if _, err := f.ReadAt(buf, int64(lba)*sectorSize); err != nil {
		t.Fatal(err)
	}

	return buf
}

// validHeader checks a GPT header's signature and CRC and returns my_lba /
// alternate_lba.
func validHeader(t *testing.T, sector []byte) (myLBA, altLBA uint64) {
	t.Helper()

	if !bytes.Equal(sector[gptSignatureOff:gptSignatureOff+8], gptSignature) {
		t.Fatalf("not a GPT header: %q", sector[:8])
	}

	size := binary.LittleEndian.Uint32(sector[gptHeaderSizeOff:])
	stored := binary.LittleEndian.Uint32(sector[gptHeaderCRCOff:])

	check := bytes.Clone(sector)
	binary.LittleEndian.PutUint32(check[gptHeaderCRCOff:], 0)

	if got := crc32.ChecksumIEEE(check[:size]); got != stored {
		t.Errorf("header CRC = %#x, want %#x", stored, got)
	}

	return binary.LittleEndian.Uint64(sector[gptMyLBAOff:]), binary.LittleEndian.Uint64(sector[gptAlternateLBAOff:])
}

func TestWriteFIPAndRelocateGPT(t *testing.T) {
	// A synthetic FIP: a distinctive stub whose boot code and sector-1 payload
	// we can recognise on disk.
	stub := bytes.Repeat([]byte{0xAB}, 4096)
	copy(stub, []byte("BOOTCODE"))
	copy(stub[sectorSize:], []byte("FIP-SECTOR-1"))

	const (
		goodEntriesLBA = 4097 // → H = 4096
		wantH          = goodEntriesLBA - 1
		lastLBA        = diskSectors - 1
	)

	t.Run("fresh image relocates and writes FIP", func(t *testing.T) {
		path := imagerDisk(t, goodEntriesLBA)

		if err := writeFIPAndRelocateGPT(path, stub); err != nil {
			t.Fatal(err)
		}

		// Relocated primary header at H, valid, my_lba==H.
		myLBA, altLBA := validHeader(t, readSector(t, path, wantH))
		if myLBA != wantH {
			t.Errorf("relocated my_lba = %d, want %d", myLBA, wantH)
		}

		if altLBA != lastLBA {
			t.Errorf("relocated alternate_lba = %d, want %d", altLBA, lastLBA)
		}

		// Backup header points at H.
		_, backupAlt := validHeader(t, readSector(t, path, lastLBA))
		if backupAlt != wantH {
			t.Errorf("backup alternate_lba = %d, want %d", backupAlt, wantH)
		}

		// FIP written: boot code at byte 0, payload at sector 1; LBA 1 no longer
		// a GPT header.
		disk, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(disk[:440], stub[:440]) {
			t.Error("MBR boot code not written from the FIP stub")
		}

		if !bytes.Equal(disk[sectorSize:len(stub)], stub[sectorSize:]) {
			t.Error("FIP payload from sector 1 not written")
		}

		// Protective MBR bytes 440-511 preserved.
		if disk[446+4] != 0xEE || disk[510] != 0x55 || disk[511] != 0xAA {
			t.Error("protective MBR entry/signature not preserved")
		}
	})

	t.Run("idempotent on repeat install", func(t *testing.T) {
		path := imagerDisk(t, goodEntriesLBA)

		if err := writeFIPAndRelocateGPT(path, stub); err != nil {
			t.Fatal(err)
		}

		first, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		// Second run must see LBA 1 is already the FIP, skip relocation, and
		// write nothing.
		if err := writeFIPAndRelocateGPT(path, stub); err != nil {
			t.Fatal(err)
		}

		second, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(first, second) {
			t.Error("second install changed the disk; not idempotent")
		}

		// And the relocated header is still intact and unique.
		if myLBA, _ := validHeader(t, readSector(t, path, wantH)); myLBA != wantH {
			t.Errorf("relocated my_lba after second run = %d, want %d", myLBA, wantH)
		}
	})

	t.Run("no GPT is a no-op (imager image build)", func(t *testing.T) {
		// A zeroed, unpartitioned image (what the imager runs the installer
		// against) must be left untouched - the flash helper finalises it.
		path := filepath.Join(t.TempDir(), "zeroed.img")
		if err := os.WriteFile(path, make([]byte, diskSectors*sectorSize), 0o644); err != nil {
			t.Fatal(err)
		}

		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if err := writeFIPAndRelocateGPT(path, stub); err != nil {
			t.Fatal(err)
		}

		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(before, after) {
			t.Error("writeFIPAndRelocateGPT touched a disk with no GPT")
		}
	})

	t.Run("FIP overlaps relocated header", func(t *testing.T) {
		// A FIP larger than the relocated header's offset must error.
		path := imagerDisk(t, goodEntriesLBA)
		bigStub := bytes.Repeat([]byte{0xCD}, wantH*sectorSize+sectorSize)

		if err := writeFIPAndRelocateGPT(path, bigStub); err == nil {
			t.Error("expected an overlap error, got nil")
		}
	})

	t.Run("missing backup header", func(t *testing.T) {
		path := imagerDisk(t, goodEntriesLBA)

		// Clobber the backup header's signature.
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := f.WriteAt(make([]byte, 8), int64(lastLBA)*sectorSize); err != nil {
			t.Fatal(err)
		}

		_ = f.Close()

		if err := writeFIPAndRelocateGPT(path, stub); err == nil {
			t.Error("expected a missing-backup error, got nil")
		}
	})

	t.Run("FIP image too small", func(t *testing.T) {
		path := imagerDisk(t, goodEntriesLBA)

		if err := writeFIPAndRelocateGPT(path, []byte("short")); err == nil {
			t.Error("expected a too-small error, got nil")
		}
	})
}
