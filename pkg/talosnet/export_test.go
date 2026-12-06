package talosnet

import "github.com/cosi-project/runtime/pkg/resource"

// DefaultRouteInterfaces exposes defaultRouteInterfaces for testing.
func DefaultRouteInterfaces(items []resource.Resource) map[string]bool {
	return defaultRouteInterfaces(items)
}

// ConfigUnchanged exposes configUnchanged for testing.
func ConfigUnchanged(current, merged []byte) bool {
	return configUnchanged(current, merged)
}
