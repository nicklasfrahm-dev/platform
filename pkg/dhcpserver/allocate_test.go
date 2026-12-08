package dhcpserver_test

import (
	"context"
	"net"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
)

const (
	testNamespace  = "kubedhcp"
	testSubnetName = "vlan0120"
	testPoolStart  = "10.1.20.10"
	testPoolMiddle = "10.1.20.11"
	testPoolEnd    = "10.1.20.12"
)

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()

	scheme := runtime.NewScheme()

	err := metalv1alpha1.AddToScheme(scheme)
	if err != nil {
		t.Fatalf("add scheme: %v", err)
	}

	return scheme
}

func testSubnet() *metalv1alpha1.Subnet {
	return &metalv1alpha1.Subnet{
		ObjectMeta: metav1.ObjectMeta{Name: testSubnetName, Namespace: testNamespace},
		Spec: metalv1alpha1.SubnetSpec{
			CIDR:       "10.1.20.0/24",
			PoolStart:  testPoolStart,
			PoolEnd:    testPoolEnd,
			Router:     "10.1.20.1",
			DNSServers: []string{"1.1.1.1", "1.0.0.1"},
		},
	}
}

func mustMAC(t *testing.T, s string) net.HardwareAddr {
	t.Helper()

	mac, err := net.ParseMAC(s)
	if err != nil {
		t.Fatalf("parse mac %q: %v", s, err)
	}

	return mac
}

func TestAllocateReservationWins(t *testing.T) {
	t.Parallel()

	mac := mustMAC(t, "aa:bb:cc:dd:ee:01")
	reservation := &metalv1alpha1.Reservation{
		ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: testNamespace},
		Spec:       metalv1alpha1.ReservationSpec{MAC: mac.String(), IP: "10.1.20.5", VLAN: testSubnetName},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(reservation).Build()

	got, err := dhcpserver.Allocate(context.Background(), k8sClient, testNamespace, testSubnet(), mac)
	if err != nil {
		t.Fatalf("allocate: %v", err)
	}

	if got.String() != "10.1.20.5" {
		t.Fatalf("got %s, want 10.1.20.5 (the reservation)", got)
	}
}

func TestAllocateReusesExistingLease(t *testing.T) {
	t.Parallel()

	mac := mustMAC(t, "aa:bb:cc:dd:ee:02")
	lease := &metalv1alpha1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "aa-bb-cc-dd-ee-02", Namespace: testNamespace},
		Spec:       metalv1alpha1.LeaseSpec{MAC: mac.String(), IP: testPoolMiddle, VLAN: testSubnetName},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(lease).Build()

	got, err := dhcpserver.Allocate(context.Background(), k8sClient, testNamespace, testSubnet(), mac)
	if err != nil {
		t.Fatalf("allocate: %v", err)
	}

	if got.String() != testPoolMiddle {
		t.Fatalf("got %s, want %s (the existing lease)", got, testPoolMiddle)
	}
}

func TestAllocateSkipsTakenIPs(t *testing.T) {
	t.Parallel()

	taken := &metalv1alpha1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "taken", Namespace: testNamespace},
		Spec:       metalv1alpha1.LeaseSpec{MAC: "aa:bb:cc:dd:ee:03", IP: testPoolStart, VLAN: testSubnetName},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(taken).Build()
	mac := mustMAC(t, "aa:bb:cc:dd:ee:04")

	got, err := dhcpserver.Allocate(context.Background(), k8sClient, testNamespace, testSubnet(), mac)
	if err != nil {
		t.Fatalf("allocate: %v", err)
	}

	if got.String() != testPoolMiddle {
		t.Fatalf("got %s, want %s (.10 is taken)", got, testPoolMiddle)
	}
}

func TestAllocatePoolExhausted(t *testing.T) {
	t.Parallel()

	subnet := testSubnet()
	ips := []string{testPoolStart, testPoolMiddle, testPoolEnd}
	leases := make([]client.Object, 0, len(ips))

	for i, ip := range ips {
		mac := mustMAC(t, "aa:bb:cc:dd:ee:1"+string(rune('0'+i)))
		leases = append(leases, &metalv1alpha1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: "l" + ip, Namespace: testNamespace},
			Spec:       metalv1alpha1.LeaseSpec{MAC: mac.String(), IP: ip, VLAN: testSubnetName},
		})
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(leases...).Build()

	_, err := dhcpserver.Allocate(context.Background(), k8sClient, testNamespace, subnet, mustMAC(t, "aa:bb:cc:dd:ee:ff"))
	if err == nil {
		t.Fatal("expected an error, pool should be exhausted")
	}
}
