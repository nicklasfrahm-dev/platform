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
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: odroid-c4-validation <disk.img>")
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

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
