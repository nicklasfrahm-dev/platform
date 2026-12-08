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

// ServePatch mirrors EnsureLinkAddress against a local config: it inspects
// cfg for link and renders the patch EnsureLinkAddress would apply.
func ServePatch(cfg []byte, link Link, addr netip.Prefix, keep []string) (string, error) {
	state, err := inspectLink(cfg, link)
	if err != nil {
		return "", err
	}

	return servePatch(link, addr, state, keep)
}

// UnservePatch mirrors RemoveLinkAddress against a local config.
func UnservePatch(cfg []byte, link Link, addr netip.Prefix) (string, error) {
	state, err := inspectLink(cfg, link)
	if err != nil {
		return "", err
	}

	return unservePatch(link, addr, state)
}

// LinkAddresses returns the addresses of link's document in cfg and whether
// it exists.
func LinkAddresses(cfg []byte, link Link) ([]netip.Prefix, bool, error) {
	state, err := inspectLink(cfg, link)

	return state.addrs, state.found, err
}

// KeepDHCP exposes keepDHCP for testing.
func KeepDHCP(defaults []string, link Link, protected map[string]bool) []string {
	return keepDHCP(defaults, link, protected)
}

// ValidateLink exposes Link.validate for testing.
func ValidateLink(link Link) error {
	return link.validate()
}

var ErrLinkName = errLinkName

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
