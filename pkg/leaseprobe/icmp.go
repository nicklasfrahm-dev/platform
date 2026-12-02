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

// icmpReadBufferSize is large enough for any ICMP echo reply this probe
// could receive.
const icmpReadBufferSize = 1500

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

	defer func() { _ = conn.Close() }()

	err = conn.SetDeadline(echoDeadline(ctx))
	if err != nil {
		return false
	}

	if !sendEchoRequest(conn, dst) {
		return false
	}

	return awaitEchoReply(conn)
}

// echoDeadline is the earlier of icmpTimeout from now and ctx's own
// deadline, if it has one.
func echoDeadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(icmpTimeout)

	ctxDeadline, ok := ctx.Deadline()
	if ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	return deadline
}

// sendEchoRequest marshals and sends a single ICMP echo request to dst.
func sendEchoRequest(conn *icmp.PacketConn, dst *net.IPAddr) bool {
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

	_, err = conn.WriteTo(wb, &net.UDPAddr{IP: dst.IP})

	return err == nil
}

// awaitEchoReply reads one packet from conn and reports whether it is an
// ICMP echo reply.
func awaitEchoReply(conn *icmp.PacketConn) bool {
	readBuf := make([]byte, icmpReadBufferSize)

	n, _, err := conn.ReadFrom(readBuf)
	if err != nil {
		return false
	}

	reply, err := icmp.ParseMessage(icmpProtocolNumber, readBuf[:n])
	if err != nil {
		return false
	}

	return reply.Type == ipv4.ICMPTypeEchoReply
}
