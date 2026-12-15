package netswitch_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
)

// errScan is the error of a fake driver on an interface that fails.
var errScan = errors.New("scan failed")

// fakeDriver finds devices by the network interface, and fails on failOn.
// Interfaces of the tests.
const (
	eth0 = "eth0"
	eth1 = "eth1"
)

type fakeDriver struct {
	name    string
	devices map[string][]netswitch.Device
	failOn  string
}

func (f *fakeDriver) Name() string {
	return f.name
}

func (f *fakeDriver) Scan(_ context.Context, ifaceName string) ([]netswitch.Device, error) {
	if ifaceName == f.failOn {
		return nil, errScan
	}

	return f.devices[ifaceName], nil
}

func device(t *testing.T, mac, addr string) netswitch.Device {
	t.Helper()

	hw, err := net.ParseMAC(mac)
	if err != nil {
		t.Fatal(err)
	}

	return netswitch.Device{MAC: hw, IP: net.ParseIP(addr)}
}

func TestScanMergesByMAC(t *testing.T) {
	t.Parallel()

	first := &fakeDriver{name: "first", devices: map[string][]netswitch.Device{eth0: {
		device(t, "00:00:00:00:00:02", "10.0.0.2"),
	}}}
	second := &fakeDriver{name: "second", devices: map[string][]netswitch.Device{eth0: {
		device(t, "00:00:00:00:00:02", "10.0.0.2"),
		device(t, "00:00:00:00:00:01", "10.0.0.1"),
	}}}

	devices, err := netswitch.Scan(t.Context(), []string{eth0}, first, second)
	if err != nil {
		t.Fatal(err)
	}

	if len(devices) != 2 {
		t.Fatalf("got %d devices, want 2", len(devices))
	}

	if devices[0].IP.String() != "10.0.0.1" || devices[0].Driver != "second" {
		t.Errorf("got %s from %s, want 10.0.0.1 from second", devices[0].IP, devices[0].Driver)
	}

	if devices[1].IP.String() != "10.0.0.2" || devices[1].Driver != "first" {
		t.Errorf("got %s from %s, want 10.0.0.2 from first", devices[1].IP, devices[1].Driver)
	}
}

func TestScanNoDevices(t *testing.T) {
	t.Parallel()

	_, err := netswitch.Scan(t.Context(), []string{eth0}, &fakeDriver{name: "empty"})
	if !errors.Is(err, netswitch.ErrNoDevicesFound) {
		t.Fatalf("got %v, want %v", err, netswitch.ErrNoDevicesFound)
	}

	_, err = netswitch.Scan(t.Context(), []string{eth0}, &fakeDriver{name: "failing", failOn: eth0})
	if !errors.Is(err, errScan) {
		t.Fatalf("got %v, want %v", err, errScan)
	}
}

func TestScanInterfaces(t *testing.T) {
	t.Parallel()

	driver := &fakeDriver{name: "fake", failOn: eth0, devices: map[string][]netswitch.Device{eth1: {
		device(t, "00:00:00:00:00:01", "10.0.1.1"),
	}}}

	devices, err := netswitch.Scan(t.Context(), []string{eth0, eth1}, driver)
	if !errors.Is(err, errScan) {
		t.Fatalf("got %v, want the failure of %s", err, eth0)
	}

	if len(devices) != 1 || devices[0].Interface != eth1 || devices[0].Driver != "fake" {
		t.Fatalf("got %+v, want the device found on %s", devices, eth1)
	}
}
