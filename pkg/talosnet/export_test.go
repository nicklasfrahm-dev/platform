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

// DefaultRouteInterfaceV4 exposes defaultRouteInterfaceV4 for testing.
func DefaultRouteInterfaceV4(items []resource.Resource) (string, bool) {
	return defaultRouteInterfaceV4(items)
}

// DefaultDHCPInterfaces exposes defaultDHCPInterfaces for testing.
func DefaultDHCPInterfaces(items []resource.Resource) []string {
	return defaultDHCPInterfaces(items)
}

// LinkAddressPatch exposes linkAddressPatch for testing.
func LinkAddressPatch(iface string, addr netip.Prefix, existing []netip.Prefix, keepDHCP []string) (string, error) {
	return linkAddressPatch(iface, addr, existing, keepDHCP)
}

// LinkAddresses exposes linkAddresses for testing.
func LinkAddresses(cfg []byte, iface string) ([]netip.Prefix, bool, error) {
	return linkAddresses(cfg, iface)
}

// MergePatch exposes mergePatch for testing.
func MergePatch(current []byte, patchYAML string) ([]byte, error) {
	return mergePatch(current, patchYAML)
}

// CheckDefaultRouteLinksKept exposes checkDefaultRouteLinksKept for testing.
func CheckDefaultRouteLinksKept(current, merged []byte, protected map[string]bool) error {
	return checkDefaultRouteLinksKept(current, merged, protected)
}

// ConfigUnchanged exposes configUnchanged for testing.
func ConfigUnchanged(current, merged []byte) bool {
	return configUnchanged(current, merged)
}
