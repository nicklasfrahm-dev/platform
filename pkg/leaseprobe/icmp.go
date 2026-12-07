package leaseprobe

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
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

// icmpTokenSize is the length of the random payload that ties a reply to the
// request this probe sent.
const icmpTokenSize = 16

//nolint:gochecknoglobals // package-level logger, same pattern as pkg/dhcpserver
var log = slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("component", "leaseprobe")

// socketErrorOnce keeps a missing ICMP socket from being logged on every
// probe of every lease.
//
//nolint:gochecknoglobals // see above
var socketErrorOnce sync.Once

// IcmpProbe reports whether host responds to an ICMP echo request.
//
// It first tries an unprivileged "ping socket", which Linux only allows for
// groups within net.ipv4.ping_group_range, and falls back to a raw ICMP
// socket, which needs CAP_NET_RAW. Talos ships ping_group_range as "1 0"
// (disabled), so on Talos the raw socket is what works.
func IcmpProbe(ctx context.Context, host string) bool {
	if host == "" {
		return false
	}

	dst, err := net.ResolveIPAddr("ip4", host)
	if err != nil {
		return false
	}

	conn, peer, err := listenICMP(dst)
	if err != nil {
		socketErrorOnce.Do(func() {
			log.Error("Open ICMP socket; leases will never be marked as seen", "error", err)
		})

		return false
	}

	defer func() { _ = conn.Close() }()

	err = conn.SetDeadline(echoDeadline(ctx))
	if err != nil {
		return false
	}

	token := make([]byte, icmpTokenSize)
	_, _ = rand.Read(token)

	if !sendEchoRequest(conn, peer, token) {
		return false
	}

	return awaitEchoReply(conn, dst.IP, token)
}

// listenICMP opens an ICMP socket, preferring the unprivileged kind, and
// returns the destination address in the form that socket expects.
func listenICMP(dst *net.IPAddr) (*icmp.PacketConn, net.Addr, error) {
	conn, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err == nil {
		return conn, &net.UDPAddr{IP: dst.IP}, nil
	}

	conn, rawErr := icmp.ListenPacket("ip4:icmp", "0.0.0.0")
	if rawErr != nil {
		return nil, nil, fmt.Errorf("ping socket: %w; raw socket: %w", err, rawErr)
	}

	return conn, dst, nil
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

// sendEchoRequest marshals and sends a single ICMP echo request carrying
// token to peer.
func sendEchoRequest(conn *icmp.PacketConn, peer net.Addr, token []byte) bool {
	msg := icmp.Message{
		Type: ipv4.ICMPTypeEcho,
		Code: 0,
		Body: &icmp.Echo{
			ID:   1,
			Seq:  1,
			Data: token,
		},
	}

	wb, err := msg.Marshal(nil)
	if err != nil {
		return false
	}

	_, err = conn.WriteTo(wb, peer)

	return err == nil
}

// awaitEchoReply reads until conn's deadline and reports whether an echo
// reply to this probe arrived. A raw socket sees every ICMP packet the host
// receives, so anything not from dst or not echoing token is skipped.
func awaitEchoReply(conn *icmp.PacketConn, dst net.IP, token []byte) bool {
	readBuf := make([]byte, icmpReadBufferSize)

	for {
		n, from, err := conn.ReadFrom(readBuf)
		if err != nil {
			return false
		}

		if isEchoReplyFor(from, readBuf[:n], dst, token) {
			return true
		}
	}
}

// isEchoReplyFor reports whether packet, received from from, is an ICMP echo
// reply from dst carrying token. The ID is not compared: on ping sockets the
// kernel rewrites it, and the random token already identifies the request.
func isEchoReplyFor(from net.Addr, packet []byte, dst net.IP, token []byte) bool {
	if !addrIP(from).Equal(dst) {
		return false
	}

	msg, err := icmp.ParseMessage(icmpProtocolNumber, packet)
	if err != nil || msg.Type != ipv4.ICMPTypeEchoReply {
		return false
	}

	echo, ok := msg.Body.(*icmp.Echo)

	return ok && bytes.Equal(echo.Data, token)
}

func addrIP(addr net.Addr) net.IP {
	switch a := addr.(type) {
	case *net.IPAddr:
		return a.IP
	case *net.UDPAddr:
		return a.IP
	default:
		return nil
	}
}
