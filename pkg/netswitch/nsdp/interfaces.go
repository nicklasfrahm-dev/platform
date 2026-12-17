package nsdp

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
)

// Locate returns the first of the network interfaces through which the target
// switch responds to a read of its MAC address. The reads are sent through
// every interface in parallel where sockets are bound to their interface.
func Locate(ctx context.Context, ifaceNames []string, target Target, options ...Option) (string, error) {
	results, errs := getEach(ctx, ifaceNames, target, []string{keyMAC}, options)

	for index, devices := range results {
		if len(devices) > 0 {
			return ifaceNames[index], nil
		}
	}

	return "", noDevices(errs)
}

// GetAll reads the keys of the target switches through every network
// interface, like Get, and merges the devices by MAC address, sorted by IP
// address. The reads are not authenticated, even with a password.
func GetAll(ctx context.Context, ifaceNames []string, target Target, keys []string, options ...Option) (
	[]Device, error,
) {
	results, errs := getEach(ctx, ifaceNames, target, keys, options)

	byMAC := make(map[string]Device)

	for _, devices := range results {
		for _, device := range devices {
			if _, ok := byMAC[device.MAC.String()]; !ok {
				byMAC[device.MAC.String()] = device
			}
		}
	}

	if len(byMAC) == 0 {
		return nil, noDevices(errs)
	}

	return sortedDevices(byMAC), nil
}

// getEach reads the keys of the target switches through each network
// interface, in parallel if sockets are bound to their interface, and returns
// the devices and the error of each interface. The reads are never
// authenticated, as parallel reads would replace each other's nonce and count
// towards the lockout of the switch.
func getEach(ctx context.Context, ifaceNames []string, target Target, keys []string, options []Option) (
	[][]Device, []error,
) {
	options = append(append([]Option{}, options...), WithPassword(""))
	results := make([][]Device, len(ifaceNames))
	errs := make([]error, len(ifaceNames))

	read := func(index int) {
		devices, err := NewClient(ifaceNames[index], options...).Get(ctx, target, keys)
		if err != nil && !errors.Is(err, netswitch.ErrNoDevicesFound) {
			errs[index] = fmt.Errorf("read through %s: %w", ifaceNames[index], err)
		}

		results[index] = devices
	}

	if !pinsInterface {
		for index := range ifaceNames {
			read(index)
		}

		return results, errs
	}

	var group sync.WaitGroup

	for index := range ifaceNames {
		group.Go(func() { read(index) })
	}

	group.Wait()

	return results, errs
}

// noDevices returns the error of reads that found no devices: the errors of
// the interfaces, or ErrNoDevicesFound if there were none.
func noDevices(errs []error) error {
	err := errors.Join(errs...)
	if err == nil {
		return netswitch.ErrNoDevicesFound
	}

	return fmt.Errorf("%w: %w", netswitch.ErrNoDevicesFound, err)
}
