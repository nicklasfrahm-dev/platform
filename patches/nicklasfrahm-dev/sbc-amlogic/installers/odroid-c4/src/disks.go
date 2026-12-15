// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// The board's devicetree compatible string. Disks other than the install disk
// are only touched when running on the board itself, never on the machine
// running imager.
const compatible = "hardkernel,odroid-c4"

// Where the devicetree shows up; a variable so tests can point it elsewhere.
var compatiblePath = "/sys/firmware/devicetree/base/compatible"

// The user area of an MMC device, not one of its partitions.
var mmcDisk = regexp.MustCompile(`^mmcblk[0-9]+$`)

// isBoard reports whether the installer runs on an ODROID-C4, going by the
// devicetree. Anywhere without one (imager on an x86-64 host) it is false.
func isBoard() (bool, error) {
	data, err := os.ReadFile(compatiblePath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	return slices.Contains(strings.Split(string(data), "\x00"), compatible), nil
}

// isMMC reports whether disk (a device path) is an SD card or eMMC, the only
// disks the BootROM can load u-boot from.
func isMMC(disk string) bool {
	return mmcDisk.MatchString(filepath.Base(disk))
}

// findSD returns the block device name of the microSD card (the MMC device
// without boot0 hardware partitions, which an eMMC has), or "" if there is
// none.
func findSD() (string, error) {
	entries, err := os.ReadDir(sysBlockPath)
	if err != nil {
		return "", err
	}

	var found []string

	for _, entry := range entries {
		name := entry.Name()
		if !mmcDisk.MatchString(name) {
			continue
		}

		if _, err := os.Stat(filepath.Join(sysBlockPath, name+"boot0")); errors.Is(err, fs.ErrNotExist) {
			found = append(found, name)
		} else if err != nil {
			return "", err
		}
	}

	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("found more than one microSD card: %v", found)
	}
}

// ensureNotInUse fails if disk or any of its partitions is mounted or
// otherwise claimed: the kernel refuses an exclusive open of a whole disk
// while one of its partitions is held. Keeps the installer from rewriting a
// disk the running system still uses.
func ensureNotInUse(disk string) error {
	fd, err := unix.Open(disk, unix.O_RDONLY|unix.O_EXCL|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.EBUSY) {
		return fmt.Errorf("%s is in use; unmount it or remove it and install again", disk)
	} else if err != nil {
		return fmt.Errorf("failed to open %s: %w", disk, err)
	}

	return unix.Close(fd)
}
