// Package dhcpserver is a CoreDHCP plugin that serves DHCPv4 leases from
// the metal.nicklasfrahm.dev CRDs: a Subnet's pool (preferring a matching
// Reservation), recording each grant as a Lease.
package dhcpserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"

	"github.com/coredhcp/coredhcp/handler"
	"github.com/coredhcp/coredhcp/plugins"
	"github.com/insomniacslk/dhcp/dhcpv4"
	"sigs.k8s.io/controller-runtime/pkg/client"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
)

//nolint:gochecknoglobals // package-level logger, same pattern as pkg/leaseprobe and cmd/kubedhcp
var log = slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("component", "plugins/metal")

// Plugin is this plugin's CoreDHCP registration.
//
//nolint:gochecknoglobals // required by CoreDHCP's plugin registry
var Plugin = plugins.Plugin{
	Name:   "metal",
	Setup4: setup4,
}

// kubeClient is set by SetClient before the CoreDHCP server starts.
// CoreDHCP's plugin registry is a global, string-args-driven mechanism with
// no room for dependency injection, so this is the seam cmd/kubedhcp uses to
// hand the plugin a real client.
//
//nolint:gochecknoglobals // see above
var kubeClient client.Client

// SetClient configures the Kubernetes client the plugin uses. Must be
// called before the CoreDHCP server starts.
func SetClient(c client.Client) {
	kubeClient = c
}

// setup4 expects exactly two arguments: the Namespace holding the Subnet
// (and its Reservations/Leases), and that Subnet's Name.
var (
	errMissingArgs  = errors.New("metal: expected exactly two arguments, the namespace and the subnet name")
	errClientNotSet = errors.New("metal: SetClient must be called before the server starts")
)

func setup4(args ...string) (handler.Handler4, error) {
	if len(args) != 2 || args[0] == "" || args[1] == "" {
		return nil, errMissingArgs
	}

	if kubeClient == nil {
		return nil, errClientNotSet
	}

	srv := &server{namespace: args[0], subnetName: args[1]}

	return srv.handle4, nil
}

type server struct {
	namespace  string
	subnetName string
}

func (s *server) handle4(req, resp *dhcpv4.DHCPv4) (*dhcpv4.DHCPv4, bool) {
	switch req.MessageType() {
	case dhcpv4.MessageTypeDiscover, dhcpv4.MessageTypeRequest:
		return s.offerOrAck(req, resp)
	case dhcpv4.MessageTypeRelease:
		s.release(req)

		return nil, true
	case dhcpv4.MessageTypeNone, dhcpv4.MessageTypeOffer, dhcpv4.MessageTypeDecline,
		dhcpv4.MessageTypeAck, dhcpv4.MessageTypeNak, dhcpv4.MessageTypeInform:
		return resp, false
	default:
		return resp, false
	}
}

func (s *server) offerOrAck(req, resp *dhcpv4.DHCPv4) (*dhcpv4.DHCPv4, bool) {
	ctx := context.Background()

	var subnet metalv1alpha1.Subnet

	err := kubeClient.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.subnetName}, &subnet)
	if err != nil {
		log.Error("Get subnet", "namespace", s.namespace, "subnet", s.subnetName, "error", err)

		return nil, true
	}

	allocatedIP, err := Allocate(ctx, kubeClient, s.namespace, &subnet, req.ClientHWAddr)
	if err != nil {
		log.Error("Allocate", "mac", req.ClientHWAddr.String(), "error", err)

		return nil, true
	}

	mask, err := subnetMask(&subnet)
	if err != nil {
		log.Error("Subnet mask", "namespace", s.namespace, "subnet", s.subnetName, "error", err)

		return nil, true
	}

	resp.YourIPAddr = allocatedIP
	resp.UpdateOption(dhcpv4.OptSubnetMask(mask))

	if subnet.Spec.Router != "" {
		if router := net.ParseIP(subnet.Spec.Router); router != nil {
			resp.UpdateOption(dhcpv4.OptRouter(router))
			// The router address is also the one kubedhcp holds on the served
			// interface, so it doubles as option 54, which RFC 2131 requires in
			// OFFER and ACK (NetworkManager rejects leases without it).
			resp.UpdateOption(dhcpv4.OptServerIdentifier(router))
		}
	}

	if dns := parseIPs(subnet.Spec.DNSServers); len(dns) > 0 {
		resp.UpdateOption(dhcpv4.OptDNS(dns...))
	}

	resp.UpdateOption(dhcpv4.OptIPAddressLeaseTime(defaultLeaseDuration))

	err = recordLease(ctx, kubeClient, grant{
		namespace: s.namespace,
		vlan:      s.subnetName,
		mac:       req.ClientHWAddr,
		ip:        allocatedIP,
		hostname:  req.HostName(),
	})
	if err != nil {
		log.Error("Record lease", "mac", req.ClientHWAddr.String(), "error", err)
	}

	return resp, true
}

func (s *server) release(req *dhcpv4.DHCPv4) {
	err := deleteLease(context.Background(), kubeClient, s.namespace, req.ClientHWAddr)
	if err != nil {
		log.Error("Delete lease", "mac", req.ClientHWAddr.String(), "error", err)
	}
}

// parseIPs returns the valid IPv4 addresses in addrs, skipping anything else.
func parseIPs(addrs []string) []net.IP {
	ips := make([]net.IP, 0, len(addrs))

	for _, addr := range addrs {
		if ip := net.ParseIP(addr).To4(); ip != nil {
			ips = append(ips, ip)
		}
	}

	return ips
}
