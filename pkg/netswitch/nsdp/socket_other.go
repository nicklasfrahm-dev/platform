//go:build !linux

package nsdp

import "net"

// pinsInterface reports whether sockets send on the network interface of the
// client. Elsewhere than on Linux, broadcasts leave through the interface of
// the default route.
const pinsInterface = false

// listenConfig returns the configuration of the sockets of the interface.
func listenConfig(string) net.ListenConfig {
	return net.ListenConfig{}
}
