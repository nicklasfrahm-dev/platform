// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Command odroid-c4-validation builds a single-microSD-layout disk for the
// QEMU boot-chain test (see boot-chain.sh and README.md) and, via `go test`,
// cross-checks the GPT relocation against the real go-blockdevice Talos uses.
//
// The relocation here mirrors the overlay installer's gpt.go; the point is to
// validate the *approach* against go-blockdevice (whose read/write the overlay
// relies on but doesn't import), separate from the installer's own tests.
package main

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"

	"github.com/siderolabs/go-blockdevice/v2/partitioning/gpt"
	"golang.org/x/sys/unix"
)

const (
	sectorSize = 512
	// relocatedHeaderLBA is where the installer and flash helper put the primary
	// GPT header (just before the entries at LBA 4097).
	relocatedHeaderLBA = 4096
)

// fileDevice implements gpt.Device over a regular file, with no kernel
// partition table (the file isn't a block device).
type fileDevice struct {
	f    *os.File
	size uint64
}

func openDevice(path string) (*fileDevice, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	return &fileDevice{f: f, size: uint64(info.Size())}, nil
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
func (d *fileDevice) KernelPartitionDelete(_ int) error              { return unix.ENXIO }

func (d *fileDevice) Close() error { return d.f.Close() }

func putHeaderCRC(header []byte) {
	size := binary.LittleEndian.Uint32(header[12:])
	binary.LittleEndian.PutUint32(header[16:], 0)
	binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:size]))
}

// relocateAndWriteFIP mirrors the overlay installer: move the primary header at
// LBA 1 to LBA entries_lba-1, repoint the backup's alternate_lba at it, and lay
// a stand-in FIP (recognisable markers) over the MBR boot code and sector 1 on.
func relocateAndWriteFIP(path string) error {
	d, err := openDevice(path)
	if err != nil {
		return err
	}

	defer d.Close() //nolint:errcheck

	primary := make([]byte, sectorSize)
	if _, err := d.f.ReadAt(primary, sectorSize); err != nil {
		return err
	}

	h := binary.LittleEndian.Uint64(primary[72:]) - 1
	lastLBA := int64(d.size)/sectorSize - 1

	relocated := bytes.Clone(primary)
	binary.LittleEndian.PutUint64(relocated[24:], h)
	putHeaderCRC(relocated)

	if _, err := d.f.WriteAt(relocated, int64(h)*sectorSize); err != nil {
		return err
	}

	backup := make([]byte, sectorSize)
	if _, err := d.f.ReadAt(backup, lastLBA*sectorSize); err != nil {
		return err
	}

	binary.LittleEndian.PutUint64(backup[32:], h)
	putHeaderCRC(backup)

	if _, err := d.f.WriteAt(backup, lastLBA*sectorSize); err != nil {
		return err
	}

	// Stand-in FIP: distinctive boot code and a sector-1 marker, so the test can
	// confirm they survive Talos' rewrite byte-for-byte.
	fip := make([]byte, 1200*1024)
	for i := range fip {
		fip[i] = 0xAB
	}

	copy(fip, []byte("UBOOTFIP"))
	copy(fip[sectorSize:], []byte("FIP@SECTOR1"))

	if _, err := d.f.WriteAt(fip[:440], 0); err != nil {
		return err
	}

	if _, err := d.f.WriteAt(fip[sectorSize:], sectorSize); err != nil {
		return err
	}

	return d.f.Sync()
}

// imagerTable writes an imager-shaped GPT (WithSkipLBAs so entries land at LBA
// 4097) with the given partitions and returns the created entries.
func imagerTable(path string, parts []partSpec) ([]gpt.Partition, error) {
	d, err := openDevice(path)
	if err != nil {
		return nil, err
	}

	defer d.Close() //nolint:errcheck

	table, err := gpt.New(d, gpt.WithSkipLBAs(4095))
	if err != nil {
		return nil, err
	}

	created := make([]gpt.Partition, 0, len(parts))

	for _, p := range parts {
		_, entry, err := table.AllocatePartition(p.size, p.name, p.typeGUID)
		if err != nil {
			return nil, err
		}

		created = append(created, entry)
	}

	if err := table.Write(); err != nil {
		return nil, err
	}

	return created, nil
}
