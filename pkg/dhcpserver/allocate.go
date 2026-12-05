package dhcpserver

import (
	"context"
	"errors"
	"fmt"
	"net"

	"sigs.k8s.io/controller-runtime/pkg/client"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
)

// Allocate picks the IP to hand out to mac on subnet: a matching
// Reservation wins, then an existing Lease for mac (so repeated
// DISCOVERs/RENEWs get the same address), and only then the first free
// address in the pool.
func Allocate(
	ctx context.Context, k8sClient client.Client, namespace string, subnet *metalv1alpha1.Subnet, mac net.HardwareAddr,
) (net.IP, error) {
	reservation, err := findReservation(ctx, k8sClient, namespace, mac)
	if err != nil {
		return nil, fmt.Errorf("find reservation: %w", err)
	}

	if reservation != nil {
		reservedIP := net.ParseIP(reservation.Spec.IP)
		if reservedIP == nil {
			return nil, fmt.Errorf("%w: reservation %s has ip %q", errInvalidIP, reservation.Name, reservation.Spec.IP)
		}

		return reservedIP, nil
	}

	leases, err := listLeases(ctx, k8sClient, namespace)
	if err != nil {
		return nil, fmt.Errorf("list leases: %w", err)
	}

	if existing, ok := leaseFor(leases, mac); ok {
		ip := net.ParseIP(existing.Spec.IP)
		if ip != nil {
			return ip, nil
		}
	}

	taken := takenIPs(leases)

	ip, err := firstFreeIP(subnet, taken)
	if err != nil {
		return nil, fmt.Errorf("allocate from pool %s-%s: %w", subnet.Spec.PoolStart, subnet.Spec.PoolEnd, err)
	}

	return ip, nil
}

func findReservation(
	ctx context.Context, k8sClient client.Client, namespace string, mac net.HardwareAddr,
) (*metalv1alpha1.Reservation, error) {
	var list metalv1alpha1.ReservationList

	err := k8sClient.List(ctx, &list, client.InNamespace(namespace))
	if err != nil {
		return nil, fmt.Errorf("list reservations: %w", err)
	}

	for idx := range list.Items {
		reservationMAC, err := net.ParseMAC(list.Items[idx].Spec.MAC)
		if err != nil {
			continue
		}

		if reservationMAC.String() == mac.String() {
			return &list.Items[idx], nil
		}
	}

	return nil, nil //nolint:nilnil // "no reservation for this MAC" is a valid, non-error outcome
}

func listLeases(ctx context.Context, k8sClient client.Client, namespace string) ([]metalv1alpha1.Lease, error) {
	var list metalv1alpha1.LeaseList

	err := k8sClient.List(ctx, &list, client.InNamespace(namespace))
	if err != nil {
		return nil, fmt.Errorf("list leases: %w", err)
	}

	return list.Items, nil
}

func leaseFor(leases []metalv1alpha1.Lease, mac net.HardwareAddr) (metalv1alpha1.Lease, bool) {
	for _, lease := range leases {
		leaseMAC, err := net.ParseMAC(lease.Spec.MAC)
		if err != nil {
			continue
		}

		if leaseMAC.String() == mac.String() {
			return lease, true
		}
	}

	return metalv1alpha1.Lease{}, false
}

func takenIPs(leases []metalv1alpha1.Lease) map[string]bool {
	taken := make(map[string]bool, len(leases))

	for _, lease := range leases {
		taken[lease.Spec.IP] = true
	}

	return taken
}

var (
	errPoolExhausted     = errors.New("pool exhausted")
	errInvalidIP         = errors.New("invalid ip")
	errInvalidPoolBounds = errors.New("invalid pool bounds")
)

// firstFreeIP returns the first address in [PoolStart, PoolEnd] (inclusive)
// that isn't in taken.
func firstFreeIP(subnet *metalv1alpha1.Subnet, taken map[string]bool) (net.IP, error) {
	start := net.ParseIP(subnet.Spec.PoolStart).To4()
	end := net.ParseIP(subnet.Spec.PoolEnd).To4()

	if start == nil || end == nil {
		return nil, fmt.Errorf("%w: %q-%q", errInvalidPoolBounds, subnet.Spec.PoolStart, subnet.Spec.PoolEnd)
	}

	for ip := start; ipLessEqual(ip, end); ip = nextIP(ip) {
		if !taken[ip.String()] {
			return ip, nil
		}
	}

	return nil, errPoolExhausted
}

func ipLessEqual(a, b net.IP) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}

	return true
}

// nextIP returns the IPv4 address numerically following ip. It allocates a
// new slice; it never mutates ip.
func nextIP(ip net.IP) net.IP {
	next := make(net.IP, len(ip))
	copy(next, ip)

	for i := len(next) - 1; i >= 0; i-- {
		next[i]++
		if next[i] != 0 {
			break
		}
	}

	return next
}

// subnetMask returns subnet's network mask, parsed from its CIDR.
func subnetMask(subnet *metalv1alpha1.Subnet) (net.IPMask, error) {
	_, ipNet, err := net.ParseCIDR(subnet.Spec.CIDR)
	if err != nil {
		return nil, fmt.Errorf("parse cidr %q: %w", subnet.Spec.CIDR, err)
	}

	return ipNet.Mask, nil
}
