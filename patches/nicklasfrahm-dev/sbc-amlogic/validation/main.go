// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"fmt"
	"os"

	"github.com/google/uuid"
)

type partSpec struct {
	name     string
	size     uint64
	typeGUID uuid.UUID
}

var (
	typeESP   = uuid.MustParse("C12A7328-F81F-11D2-BA4B-00A0C93EC93B")
	typeBIOS  = uuid.MustParse("21686148-6449-6E6F-744E-656564454649")
	typeLinux = uuid.MustParse("0FC63DAF-8483-4772-8E79-3D69D8477DE4")
)

// mkdisk builds a 256 MiB normal GPT image like the one `buildImage` produces -
// ESP (gpt1), BIOS (gpt2), BOOT (gpt3), partition entries at LBA 4097 from the
// overlay's partition offset, first partition at 3 MiB - and prints the ESP and
// BOOT partition byte offsets/sizes. boot-chain.sh then runs the real
// flash/single-sd-gpt.sh over it (relocate + FIP) before formatting, so the
// QEMU test exercises the actual flash transform.
func main() {
	// `carrier <img>` builds a u-boot-only microSD carrier: an imager-shaped GPT
	// (entries at LBA 4097, like the proven single-microSD card) with a single
	// empty ESP and no OS. flash/single-sd-gpt.sh then relocates it and writes
	// the FIP, giving u-boot the exact on-card layout it boots from, after which
	// u-boot's distro boot falls through to the USB system disk. Unlike a bare
	// FIP+MBR image, this carries a full GPT - the structure the board boots.
	if len(os.Args) == 3 && os.Args[1] == "carrier" {
		if err := buildCarrier(os.Args[2]); err != nil {
			fail(err)
		}

		return
	}

	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: odroid-c4-validation <disk.img>")
		fmt.Fprintln(os.Stderr, "       odroid-c4-validation carrier <carrier.img>")
		os.Exit(2)
	}

	path := os.Args[1]

	f, err := os.Create(path)
	if err != nil {
		fail(err)
	}

	if err := f.Truncate(256 * 1024 * 1024); err != nil {
		fail(err)
	}

	if err := f.Close(); err != nil {
		fail(err)
	}

	parts, err := imagerTable(path, []partSpec{
		{name: "EFI", size: 32 * 1024 * 1024, typeGUID: typeESP},
		{name: "BIOS", size: 1 * 1024 * 1024, typeGUID: typeBIOS},
		{name: "BOOT", size: 180 * 1024 * 1024, typeGUID: typeLinux},
	})
	if err != nil {
		fail(err)
	}

	esp, boot := parts[0], parts[2]
	fmt.Printf("ESP_OFFSET=%d\n", esp.FirstLBA*sectorSize)
	fmt.Printf("ESP_SIZE=%d\n", (esp.LastLBA-esp.FirstLBA+1)*sectorSize)
	fmt.Printf("BOOT_OFFSET=%d\n", boot.FirstLBA*sectorSize)
	fmt.Printf("BOOT_SIZE=%d\n", (boot.LastLBA-boot.FirstLBA+1)*sectorSize)
}

// carrierSize is the pre-flash carrier image size. The flash helper moves the
// backup GPT to the card's real last LBA, so this only needs to hold the GPT
// structures, the 3 MiB-aligned first partition and a small ESP.
const carrierSize = 64 * 1024 * 1024

// buildCarrier writes a u-boot-only carrier image: an imager-shaped GPT (one
// empty ESP) with a standard primary header at LBA 1, left for
// flash/single-sd-gpt.sh to relocate and overlay the FIP onto, exactly as it
// finalises a real Talos single-microSD image.
func buildCarrier(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}

	if err := f.Truncate(carrierSize); err != nil {
		f.Close() //nolint:errcheck,gosec

		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	_, err = imagerTable(path, []partSpec{
		{name: "EFI", size: 32 * 1024 * 1024, typeGUID: typeESP},
	})

	return err
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
