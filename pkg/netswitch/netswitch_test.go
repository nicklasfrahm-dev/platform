package netswitch_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
)

type fakeDriver struct {
	name    string
	devices []netswitch.Device
}

func (f *fakeDriver) Name() string {
	return f.name
}

func (f *fakeDriver) Scan(context.Context, string) ([]netswitch.Device, error) {
	return f.devices, nil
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

	first := &fakeDriver{name: "first", devices: []netswitch.Device{
		device(t, "00:00:00:00:00:02", "10.0.0.2"),
	}}
	second := &fakeDriver{name: "second", devices: []netswitch.Device{
		device(t, "00:00:00:00:00:02", "10.0.0.2"),
		device(t, "00:00:00:00:00:01", "10.0.0.1"),
	}}

	devices, err := netswitch.Scan(t.Context(), "eth0", first, second)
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

	_, err := netswitch.Scan(t.Context(), "eth0", &fakeDriver{name: "empty"})
	if !errors.Is(err, netswitch.ErrNoDevicesFound) {
		t.Fatalf("got %v, want %v", err, netswitch.ErrNoDevicesFound)
	}
}
