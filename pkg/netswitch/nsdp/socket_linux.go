package nsdp

import (
	"fmt"
	"net"
	"syscall"
)

// pinsInterface reports whether sockets send on the network interface of the
// client, which also lets the clients of several interfaces share the client
// port.
const pinsInterface = true

// listenConfig returns the configuration of the sockets of the interface,
// which binds them to it, so that broadcasts leave through it instead of the
// interface of the default route.
func listenConfig(ifaceName string) net.ListenConfig {
	return net.ListenConfig{Control: func(_, _ string, conn syscall.RawConn) error {
		var sockErr error

		err := conn.Control(func(fd uintptr) {
			sockErr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, ifaceName)
		})
		if err != nil {
			return fmt.Errorf("control socket: %w", err)
		}

		if sockErr != nil {
			return fmt.Errorf("bind socket to interface %s: %w", ifaceName, sockErr)
		}

		return nil
	}}
}
