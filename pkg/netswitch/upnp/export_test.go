package upnp

import (
	"context"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
)

// Describe exposes describe for testing.
func Describe(ctx context.Context, location string) (*netswitch.Device, error) {
	return describe(ctx, location)
}

// SwitchLocation exposes switchLocation for testing.
func SwitchLocation(packet []byte) string {
	return switchLocation(packet)
}
