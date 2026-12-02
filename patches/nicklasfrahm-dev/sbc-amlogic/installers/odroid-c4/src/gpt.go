// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"

	"golang.org/x/sys/unix"
)

// Single-microSD layout. The Amlogic BootROM loads the signed FIP from sector 1
// of the SD card, which is where a GPT primary header and its entries normally
// live. Rather than keep u-boot on a disk of its own, this relocates the GPT out
// of the BootROM's way and leaves the FIP at sector 1, relying on the backup-GPT
// fallback that GRUB (once patched), u-boot, blkid, Linux (`gpt` kernel arg) and
// go-blockdevice all have.
//
// See README.md ("Single microSD card") and the design note for the full
// argument; the load-bearing facts, all verified against the pinned versions:
//
//   - The overlay's PartitionOptions.Offset becomes gpt.WithSkipLBAs(Offset), so
//     Talos' imager places the partition entries at LBA 1+1+Offset and the first
//     partition 1 MiB-aligned after them.
//   - go-blockdevice's runtime Read (no options) falls back to the backup header
//     when LBA 1 isn't "EFI PART", takes the primary header LBA from the backup's
//     alternate_lba, and on Write never touches sector 1 or the FIP region
//     (writePMBR only rewrites MBR bytes 446-461 and 510-511).
//
// So Install copies the imager's primary header to LBA H = entries_lba - 1 (just
// before the untouched entries) and points the backup header's alternate_lba at
// H. Talos' first-boot STATE/EPHEMERAL rewrite then keeps writing the primary to
// H, clear of the FIP.
const (
	sectorSize = 512

	// GPT header field offsets (UEFI 2.x, within the 512-byte header sector).
	gptSignatureOff    = 0  // "EFI PART", 8 bytes
	gptHeaderSizeOff   = 12 // uint32
	gptHeaderCRCOff    = 16 // uint32
	gptMyLBAOff        = 24 // uint64
	gptAlternateLBAOff = 32 // uint64
	gptEntriesLBAOff   = 72 // uint64

	gptMinHeaderSize = 92
)

var gptSignature = []byte("EFI PART")

// relocatedHeaderLBA is where the primary GPT header is relocated to:
// partitionOffset's entries land at LBA 4097, so the header goes just before
// them at 4096. It's a constant so an upgrade can recognise an already-relocated
// disk when LBA 1 is the FIP.
const relocatedHeaderLBA = 4096

// writeFIPAndRelocateGPT lays out the single-microSD boot image on an install
// disk: it relocates the GPT primary header clear of the FIP and writes the FIP
// at sector 1. It handles the two on-device cases and is a no-op otherwise:
//
//   - fresh partitioned disk (live install): LBA 1 holds the just-written
//     primary header, so relocate it and write the FIP;
//   - already relocated (upgrade): LBA 1 is the FIP and the header is at
//     relocatedHeaderLBA, so just re-assert the FIP (idempotent);
//   - no GPT yet (imager image build, which runs this before partitioning):
//     nothing to do - the image is finalised by the flash helper instead.
func writeFIPAndRelocateGPT(disk string, stub []byte) error {
	if len(stub) < sectorSize {
		return fmt.Errorf("FIP image is only %d bytes", len(stub))
	}

	f, err := os.OpenFile(disk, os.O_RDWR|unix.O_CLOEXEC, 0o666)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", disk, err)
	}

	defer f.Close() //nolint:errcheck

	size, err := deviceSize(f)
	if err != nil {
		return fmt.Errorf("failed to size %s: %w", disk, err)
	}

	primary := make([]byte, sectorSize)
	if _, err := f.ReadAt(primary, sectorSize); err != nil {
		return fmt.Errorf("failed to read LBA 1: %w", err)
	}

	switch {
	case isGPTHeader(primary, 1):
		// Fresh partitioned disk: relocate the primary header, then write the FIP.
		if err := relocateGPTHeader(f, primary, size, len(stub)); err != nil {
			return err
		}
	case relocatedHeaderPresent(f):
		// Already relocated (upgrade): fall through to the idempotent FIP write.
	default:
		// No GPT to transform (imager image build): leave it to the flash helper.
		return nil
	}

	if err := writeFIP(f, stub); err != nil {
		return err
	}

	return f.Sync()
}

// isGPTHeader reports whether sector is a GPT header whose my_lba is myLBA.
func isGPTHeader(sector []byte, myLBA uint64) bool {
	return bytes.Equal(sector[gptSignatureOff:gptSignatureOff+8], gptSignature) &&
		binary.LittleEndian.Uint64(sector[gptMyLBAOff:]) == myLBA
}

// relocatedHeaderPresent reports whether a relocated primary header is already
// at relocatedHeaderLBA.
func relocatedHeaderPresent(f *os.File) bool {
	sector := make([]byte, sectorSize)
	if _, err := f.ReadAt(sector, relocatedHeaderLBA*sectorSize); err != nil {
		return false
	}

	return isGPTHeader(sector, relocatedHeaderLBA)
}

// relocateGPTHeader copies the fresh primary header (at LBA 1) to LBA
// relocatedHeaderLBA (just before the entries at LBA 4097) and repoints the
// backup header's alternate_lba at it, recomputing both CRCs.
func relocateGPTHeader(f *os.File, primary []byte, size int64, stubLen int) error {
	entriesLBA := binary.LittleEndian.Uint64(primary[gptEntriesLBAOff:])
	if entriesLBA != relocatedHeaderLBA+1 {
		return fmt.Errorf("primary GPT entries at LBA %d, expected %d", entriesLBA, relocatedHeaderLBA+1)
	}

	if relocatedHeaderLBA*sectorSize < int64(stubLen) {
		return fmt.Errorf("FIP (%d bytes) would overlap the relocated GPT header at LBA %d", stubLen, relocatedHeaderLBA)
	}

	lastLBA := size/sectorSize - 1

	relocated := bytes.Clone(primary)
	binary.LittleEndian.PutUint64(relocated[gptMyLBAOff:], relocatedHeaderLBA)

	if err := putHeaderCRC(relocated); err != nil {
		return err
	}

	if _, err := f.WriteAt(relocated, relocatedHeaderLBA*sectorSize); err != nil {
		return fmt.Errorf("failed to write relocated GPT header: %w", err)
	}

	backup := make([]byte, sectorSize)
	if _, err := f.ReadAt(backup, lastLBA*sectorSize); err != nil {
		return fmt.Errorf("failed to read backup GPT header: %w", err)
	}

	if !bytes.Equal(backup[gptSignatureOff:gptSignatureOff+8], gptSignature) {
		return fmt.Errorf("no backup GPT header at LBA %d", lastLBA)
	}

	binary.LittleEndian.PutUint64(backup[gptAlternateLBAOff:], relocatedHeaderLBA)

	if err := putHeaderCRC(backup); err != nil {
		return err
	}

	if _, err := f.WriteAt(backup, lastLBA*sectorSize); err != nil {
		return fmt.Errorf("failed to write backup GPT header: %w", err)
	}

	return nil
}

// writeFIP writes the signed FIP so the BootROM finds it: the MBR boot-code area
// (bytes 0-439) and everything from sector 1 on. Bytes 440-511 - the protective
// MBR's partition entry and signature - are left as the imager wrote them. Each
// region is compared first, so repeat installs of an unchanged FIP write nothing.
func writeFIP(f *os.File, stub []byte) error {
	for _, r := range []struct {
		off  int64
		data []byte
	}{
		{off: 0, data: stub[:440]},
		{off: sectorSize, data: stub[sectorSize:]},
	} {
		current := make([]byte, len(r.data))
		if _, err := f.ReadAt(current, r.off); err != nil {
			return fmt.Errorf("failed to read disk at %d: %w", r.off, err)
		}

		if bytes.Equal(current, r.data) {
			continue
		}

		if _, err := f.WriteAt(r.data, r.off); err != nil {
			return fmt.Errorf("failed to write FIP at %d: %w", r.off, err)
		}
	}

	return nil
}

// putHeaderCRC recomputes a GPT header's CRC32 in place: zero the field, checksum
// the first header_size bytes, store it.
func putHeaderCRC(header []byte) error {
	headerSize := binary.LittleEndian.Uint32(header[gptHeaderSizeOff:])
	if headerSize < gptMinHeaderSize || int(headerSize) > len(header) {
		return fmt.Errorf("GPT header size %d out of range", headerSize)
	}

	binary.LittleEndian.PutUint32(header[gptHeaderCRCOff:], 0)
	crc := crc32.ChecksumIEEE(header[:headerSize])
	binary.LittleEndian.PutUint32(header[gptHeaderCRCOff:], crc)

	return nil
}

// deviceSize returns the size in bytes of a block device or regular file.
func deviceSize(f *os.File) (int64, error) {
	if size, err := unix.IoctlGetInt(int(f.Fd()), unix.BLKGETSIZE64); err == nil && size > 0 {
		return int64(size), nil
	}

	info, err := f.Stat()
	if err != nil {
		return 0, err
	}

	return info.Size(), nil
}
