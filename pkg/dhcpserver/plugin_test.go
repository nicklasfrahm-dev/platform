package dhcpserver_test

import (
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/insomniacslk/dhcp/dhcpv4"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
)

func TestPluginDiscoverRequestRelease(t *testing.T) {
	t.Parallel()

	subnet := testSubnet()
	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(subnet).Build()

	dhcpserver.SetClient(k8sClient)

	handle, err := dhcpserver.Plugin.Setup4(testNamespace, subnet.Name)
	if err != nil {
		t.Fatalf("setup4: %v", err)
	}

	mac := mustMAC(t, "aa:bb:cc:dd:ee:20")

	offer := discoverAndCheckOffer(t, handle, mac)
	ack := requestAndCheckLease(t, handle, k8sClient, offer, mac)
	releaseAndCheckLeaseGone(t, handle, k8sClient, ack, mac)
}

func discoverAndCheckOffer(t *testing.T, handle dhcpv4HandlerFunc, mac net.HardwareAddr) *dhcpv4.DHCPv4 {
	t.Helper()

	discover, err := dhcpv4.NewDiscovery(mac)
	if err != nil {
		t.Fatalf("new discovery: %v", err)
	}

	base, err := dhcpv4.NewReplyFromRequest(discover, dhcpv4.WithMessageType(dhcpv4.MessageTypeOffer))
	if err != nil {
		t.Fatalf("new reply: %v", err)
	}

	offer, stop := handle(discover, base)
	if !stop {
		t.Fatal("expected the metal plugin to stop the chain on DISCOVER")
	}

	if offer == nil || offer.YourIPAddr.String() != testPoolStart {
		t.Fatalf("offer = %+v, want YourIPAddr %s", offer, testPoolStart)
	}

	checkServerIdentifier(t, "offer", offer)

	return offer
}

// checkServerIdentifier asserts option 54, which RFC 2131 requires in every
// OFFER and ACK; NetworkManager rejects leases without it.
func checkServerIdentifier(t *testing.T, kind string, reply *dhcpv4.DHCPv4) {
	t.Helper()

	want := testSubnet().Spec.Router
	if got := reply.ServerIdentifier(); got == nil || got.String() != want {
		t.Errorf("%s server identifier = %v, want %s", kind, got, want)
	}

	wantDNS := testSubnet().Spec.DNSServers
	gotDNS := make([]string, 0, len(reply.DNS()))

	for _, ip := range reply.DNS() {
		gotDNS = append(gotDNS, ip.String())
	}

	if !slices.Equal(gotDNS, wantDNS) {
		t.Errorf("%s DNS servers = %v, want %v", kind, gotDNS, wantDNS)
	}
}

func requestAndCheckLease(
	t *testing.T, handle dhcpv4HandlerFunc, k8sClient client.Client, offer *dhcpv4.DHCPv4, mac net.HardwareAddr,
) *dhcpv4.DHCPv4 {
	t.Helper()

	request, err := dhcpv4.NewRequestFromOffer(offer)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	base, err := dhcpv4.NewReplyFromRequest(request, dhcpv4.WithMessageType(dhcpv4.MessageTypeAck))
	if err != nil {
		t.Fatalf("new reply: %v", err)
	}

	ack, stop := handle(request, base)
	if !stop || ack == nil || ack.YourIPAddr.String() != testPoolStart {
		t.Fatalf("ack = %+v, stop = %v, want YourIPAddr %s", ack, stop, testPoolStart)
	}

	checkServerIdentifier(t, "ack", ack)

	var lease metalv1alpha1.Lease

	err = k8sClient.Get(t.Context(), leaseKey(testNamespace, mac), &lease)
	if err != nil {
		t.Fatalf("get lease: %v", err)
	}

	if lease.Spec.IP != testPoolStart {
		t.Fatalf("lease.Spec.IP = %q, want %s", lease.Spec.IP, testPoolStart)
	}

	return ack
}

func releaseAndCheckLeaseGone(
	t *testing.T, handle dhcpv4HandlerFunc, k8sClient client.Client, ack *dhcpv4.DHCPv4, mac net.HardwareAddr,
) {
	t.Helper()

	release, err := dhcpv4.NewRequestFromOffer(ack, dhcpv4.WithMessageType(dhcpv4.MessageTypeRelease))
	if err != nil {
		t.Fatalf("new release: %v", err)
	}

	resp, stop := handle(release, nil)
	if resp != nil || !stop {
		t.Fatalf("release reply = %+v, stop = %v, want nil, true", resp, stop)
	}

	var lease metalv1alpha1.Lease

	err = k8sClient.Get(t.Context(), leaseKey(testNamespace, mac), &lease)
	if err == nil {
		t.Fatal("expected the lease to be deleted after RELEASE")
	}
}

type dhcpv4HandlerFunc = func(req, resp *dhcpv4.DHCPv4) (*dhcpv4.DHCPv4, bool)

func leaseKey(namespace string, mac net.HardwareAddr) client.ObjectKey {
	return client.ObjectKey{Namespace: namespace, Name: strings.ReplaceAll(mac.String(), ":", "-")}
}
