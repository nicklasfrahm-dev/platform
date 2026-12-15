// Package netswitch discovers and configures Netgear switches. Its
// subpackages implement the protocols the switches speak as drivers: nsdp
// reads and writes their configuration, while upnp only discovers the
// switches whose firmware dropped NSDP.
package netswitch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
)

var (
	// ErrNoDevicesFound is returned if no driver found any devices.
	ErrNoDevicesFound = errors.New("no devices found")
	// ErrInterfaceDown is returned if the network interface is not up.
	ErrInterfaceDown = errors.New("interface is down")
	// ErrNoIPv4Address is returned if the network interface has no IPv4
	// address, which the protocols need to reach the switches.
	ErrNoIPv4Address = errors.New("interface has no IPv4 address")
)

// Device is a switch as seen by a driver.
type Device struct {
	// Driver is the name of the driver that found the device.
	Driver   string
	Name     string
	Model    string
	MAC      net.HardwareAddr
	IP       net.IP
	DHCP     *bool // nil if the driver can not tell whether DHCP is enabled.
	Firmware string
}

// Driver discovers devices through a protocol.
type Driver interface {
	// Name returns the short name of the driver, such as "nsdp".
	Name() string
	// Scan returns the devices that respond on the network interface.
	Scan(ctx context.Context, ifaceName string) ([]Device, error)
}

// Scan runs the drivers in order and merges their results by MAC address,
// sorted by IP address. If several drivers find the same device, the
// earlier driver wins.
func Scan(ctx context.Context, ifaceName string, drivers ...Driver) ([]Device, error) {
	devices := make([]Device, 0)
	seen := make(map[string]bool)

	for _, driver := range drivers {
		found, err := driver.Scan(ctx, ifaceName)
		if err != nil {
			return nil, fmt.Errorf("scan with %s: %w", driver.Name(), err)
		}

		for _, device := range found {
			if seen[device.MAC.String()] {
				continue
			}

			seen[device.MAC.String()] = true

			device.Driver = driver.Name()
			devices = append(devices, device)
		}
	}

	if len(devices) == 0 {
		return nil, ErrNoDevicesFound
	}

	sort.Slice(devices, func(i, j int) bool {
		return bytes.Compare(devices[i].IP.To16(), devices[j].IP.To16()) < 0
	})

	return devices, nil
}

// ReadError returns the error of a failed read of responses from a connection
// whose read deadline is set once the context is done: nil if the context
// reached its deadline, which ends the responses, or the error of the context
// or the read otherwise.
func ReadError(ctx context.Context, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("receive responses: %w", ctx.Err())
	default:
		return fmt.Errorf("receive responses: %w", err)
	}
}

// Interface returns the network interface with the name if it is up.
func Interface(name string) (*net.Interface, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, fmt.Errorf("find interface %q: %w", name, err)
	}

	if iface.Flags&net.FlagUp == 0 {
		return nil, fmt.Errorf("%w: %s", ErrInterfaceDown, name)
	}

	return iface, nil
}

// InterfaceIPv4 returns the first IPv4 address of the network interface.
func InterfaceIPv4(iface *net.Interface) (net.IP, error) {
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, fmt.Errorf("list addresses of interface %q: %w", iface.Name, err)
	}

	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if ok && ipNet.IP.To4() != nil {
			return ipNet.IP.To4(), nil
		}
	}

	return nil, fmt.Errorf("%w: %s", ErrNoIPv4Address, iface.Name)
}
