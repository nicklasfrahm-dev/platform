package leaseprobe

import "net"

// IsEchoReplyFor exposes isEchoReplyFor for testing.
func IsEchoReplyFor(from net.Addr, packet []byte, dst net.IP, token []byte) bool {
	return isEchoReplyFor(from, packet, dst, token)
}
