// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"slices"

	"github.com/google/uuid"
	"github.com/siderolabs/go-blockdevice/v2/partitioning/gpt"
	"golang.org/x/sys/unix"
)

// The u-boot carrier: a microSD card that only boots u-boot, for when Talos is
// installed on a disk the BootROM can't load u-boot from (USB). It has the
// single-microSD GPT geometry (entries at LBA 4097, relocated header, FIP at
// sector 1) with a single unformatted ESP and no OS, so u-boot finds nothing to
// boot on it and moves on to the USB disk. It's the same layout as the
// validation tool's `carrier` image, which boots on hardware.
const (
	carrierESPSize = 32 * 1024 * 1024

	// Zeroed at the start of the carrier's ESP, so a filesystem a previous
	// install left there (a single-microSD card's ESP starts at the same 3 MiB)
	// isn't found by u-boot.
	carrierESPWipeSize = 1024 * 1024

	gptEntryCountOff = 80 // uint32
	gptEntrySizeOff  = 84 // uint32
)

var (
	typeESP = uuid.MustParse("C12A7328-F81F-11D2-BA4B-00A0C93EC93B")
	// typeESP as a GPT entry stores it: the first three fields little-endian.
	espTypeOnDisk = []byte{
		0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11,
		0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b,
	}
)

// convertToCarrier makes the microSD card at disk a u-boot carrier: unless it
// already is one, it writes a fresh carrier GPT over whatever the card holds
// (typically a Talos install it booted from), then writes the FIP and relocates
// the GPT clear of it. On a card that already is a carrier only the FIP is
// re-asserted, so upgrades that don't change u-boot write nothing.
func convertToCarrier(disk string, stub []byte) error {
	f, err := os.OpenFile(disk, os.O_RDWR|unix.O_CLOEXEC, 0o666)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", disk, err)
	}

	carrier, err := isCarrier(f)
	if err != nil {
		f.Close() //nolint:errcheck,gosec

		return err
	}

	if !carrier {
		err = writeCarrierGPT(disk, f)
	}

	if closeErr := f.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return err
	}

	return writeFIPAndRelocateGPT(disk, stub)
}

// isCarrier reports whether f already holds a carrier GPT: a relocated header
// whose table has exactly one partition, an ESP.
func isCarrier(f *os.File) (bool, error) {
	header := make([]byte, sectorSize)
	if _, err := f.ReadAt(header, relocatedHeaderLBA*sectorSize); err != nil {
		return false, fmt.Errorf("failed to read LBA %d: %w", relocatedHeaderLBA, err)
	}

	if !isGPTHeader(header, relocatedHeaderLBA) {
		return false, nil
	}

	count := binary.LittleEndian.Uint32(header[gptEntryCountOff:])
	size := binary.LittleEndian.Uint32(header[gptEntrySizeOff:])

	if count == 0 || count > 1024 || size < 128 || size > 4096 {
		return false, nil
	}

	entries := make([]byte, int(count)*int(size))
	if _, err := f.ReadAt(entries, int64(binary.LittleEndian.Uint64(header[gptEntriesLBAOff:]))*sectorSize); err != nil {
		return false, fmt.Errorf("failed to read GPT entries: %w", err)
	}

	var used [][]byte

	for entry := range slices.Chunk(entries, int(size)) {
		if !bytes.Equal(entry[:16], make([]byte, 16)) {
			used = append(used, entry[:16])
		}
	}

	return len(used) == 1 && bytes.Equal(used[0], espTypeOnDisk), nil
}

// writeCarrierGPT replaces the partition table on f with the carrier's, the
// way Talos' imager lays out a single-microSD card (gpt.WithSkipLBAs), and
// zeroes the start of the new ESP. The primary header lands at LBA 1, ready
// for writeFIPAndRelocateGPT to relocate.
func writeCarrierGPT(disk string, f *os.File) error {
	if err := ensureNotInUse(disk); err != nil {
		return err
	}

	size, err := deviceSize(f)
	if err != nil {
		return fmt.Errorf("failed to size %s: %w", disk, err)
	}

	table, err := gpt.New(&fileDevice{f: f, size: uint64(size)}, gpt.WithSkipLBAs(partitionOffset))
	if err != nil {
		return fmt.Errorf("failed to create a GPT on %s: %w", disk, err)
	}

	_, esp, err := table.AllocatePartition(carrierESPSize, "EFI", typeESP)
	if err != nil {
		return fmt.Errorf("failed to allocate the carrier ESP on %s: %w", disk, err)
	}

	if err := table.Write(); err != nil {
		return fmt.Errorf("failed to write the carrier GPT to %s: %w", disk, err)
	}

	if _, err := f.WriteAt(make([]byte, carrierESPWipeSize), int64(esp.FirstLBA)*sectorSize); err != nil {
		return fmt.Errorf("failed to wipe the carrier ESP on %s: %w", disk, err)
	}

	return f.Sync()
}

// fileDevice adapts a disk opened as a file to go-blockdevice's gpt.Device.
// The kernel's view of the partitions isn't updated: the carrier is only read
// again by u-boot, after the reboot that follows an install.
type fileDevice struct {
	f    *os.File
	size uint64
}

func (d *fileDevice) ReadAt(p []byte, off int64) (int, error)        { return d.f.ReadAt(p, off) }
func (d *fileDevice) WriteAt(p []byte, off int64) (int, error)       { return d.f.WriteAt(p, off) }
func (d *fileDevice) GetSectorSize() uint                            { return sectorSize }
func (d *fileDevice) GetSize() uint64                                { return d.size }
func (d *fileDevice) GetIOSize() (uint, error)                       { return sectorSize, nil }
func (d *fileDevice) Sync() error                                    { return d.f.Sync() }
func (d *fileDevice) GetKernelLastPartitionNum() (int, error)        { return 0, nil }
func (d *fileDevice) KernelPartitionAdd(_ int, _, _ uint64) error    { return nil }
func (d *fileDevice) KernelPartitionResize(_ int, _, _ uint64) error { return nil }
func (d *fileDevice) KernelPartitionDelete(_ int) error              { return nil }
