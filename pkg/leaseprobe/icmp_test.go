package leaseprobe_test

import (
	"net"
	"testing"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"

	"github.com/nicklasfrahm-dev/platform/pkg/leaseprobe"
)

func echoPacket(t *testing.T, kind ipv4.ICMPType, payload []byte) []byte {
	t.Helper()

	msg := icmp.Message{Type: kind, Body: &icmp.Echo{ID: 7, Seq: 1, Data: payload}}

	packet, err := msg.Marshal(nil)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	return packet
}

func TestIsEchoReplyFor(t *testing.T) {
	t.Parallel()

	target := net.ParseIP("10.1.20.10")
	token := []byte("0123456789abcdef")

	tests := []struct {
		name   string
		from   net.Addr
		packet []byte
		want   bool
	}{
		{
			name:   "reply from the target on a raw socket",
			from:   &net.IPAddr{IP: target},
			packet: echoPacket(t, ipv4.ICMPTypeEchoReply, token),
			want:   true,
		},
		{
			name:   "reply from the target on a ping socket",
			from:   &net.UDPAddr{IP: target},
			packet: echoPacket(t, ipv4.ICMPTypeEchoReply, token),
			want:   true,
		},
		{
			name:   "reply from another host",
			from:   &net.IPAddr{IP: net.ParseIP("10.1.20.11")},
			packet: echoPacket(t, ipv4.ICMPTypeEchoReply, token),
		},
		{
			name:   "reply to someone else's request",
			from:   &net.IPAddr{IP: target},
			packet: echoPacket(t, ipv4.ICMPTypeEchoReply, []byte("not-our-token...")),
		},
		{
			name:   "echo request rather than reply",
			from:   &net.IPAddr{IP: target},
			packet: echoPacket(t, ipv4.ICMPTypeEcho, token),
		},
		{
			name:   "garbage",
			from:   &net.IPAddr{IP: target},
			packet: []byte{0xff},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := leaseprobe.IsEchoReplyFor(testCase.from, testCase.packet, target, token)
			if got != testCase.want {
				t.Errorf("IsEchoReplyFor() = %v, want %v", got, testCase.want)
			}
		})
	}
}
