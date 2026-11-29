package leaseprobe

import (
	"context"
	"net"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

// icmpProtocolNumber is the IANA protocol number for ICMP, which
// icmp.ParseMessage needs to tell an echo reply apart from other ICMP types.
const icmpProtocolNumber = 1

// icmpTimeout bounds how long IcmpProbe waits for an echo reply.
const icmpTimeout = 2 * time.Second

// IcmpProbe reports whether host responds to an ICMP echo request.
//
// It listens on an unprivileged "ping socket" (net.ipv4.ping_group_range on
// Linux), so the process needs either CAP_NET_RAW or to fall within that
// sysctl's group range. Grant one of those when deploying kubedhcp, or pass
// a different Prober to Controller.
func IcmpProbe(ctx context.Context, host string) bool {
	if host == "" {
		return false
	}

	dst, err := net.ResolveIPAddr("ip4", host)
	if err != nil {
		return false
	}

	conn, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return false
	}
	defer conn.Close()

	deadline := time.Now().Add(icmpTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return false
	}

	msg := icmp.Message{
		Type: ipv4.ICMPTypeEcho,
		Code: 0,
		Body: &icmp.Echo{
			ID:   1,
			Seq:  1,
			Data: []byte("kubedhcp"),
		},
	}
	wb, err := msg.Marshal(nil)
	if err != nil {
		return false
	}

	if _, err := conn.WriteTo(wb, &net.UDPAddr{IP: dst.IP}); err != nil {
		return false
	}

	rb := make([]byte, 1500)
	n, _, err := conn.ReadFrom(rb)
	if err != nil {
		return false
	}

	reply, err := icmp.ParseMessage(icmpProtocolNumber, rb[:n])
	if err != nil {
		return false
	}

	return reply.Type == ipv4.ICMPTypeEchoReply
}
