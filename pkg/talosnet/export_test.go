package talosnet

import (
	"net/netip"

	"github.com/cosi-project/runtime/pkg/resource"
)

var ErrDefaultDHCPDropped = errDefaultDHCPDropped

// DefaultRouteInterfaces exposes defaultRouteInterfaces for testing.
func DefaultRouteInterfaces(items []resource.Resource) map[string]bool {
	return defaultRouteInterfaces(items)
}

// DefaultDHCPInterfaces exposes defaultDHCPInterfaces for testing.
func DefaultDHCPInterfaces(items []resource.Resource) []string {
	return defaultDHCPInterfaces(items)
}

// LinkAddressPatch exposes linkAddressPatch for testing.
func LinkAddressPatch(iface string, addr netip.Prefix, keepDHCP []string) (string, error) {
	return linkAddressPatch(iface, addr, keepDHCP)
}

// CheckDefaultRouteLinksKept exposes checkDefaultRouteLinksKept for testing.
func CheckDefaultRouteLinksKept(current, merged []byte, protected map[string]bool) error {
	return checkDefaultRouteLinksKept(current, merged, protected)
}

// ConfigUnchanged exposes configUnchanged for testing.
func ConfigUnchanged(current, merged []byte) bool {
	return configUnchanged(current, merged)
}
