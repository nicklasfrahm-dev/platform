package dhcpserver

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
)

// defaultLeaseDuration is handed out when a Subnet doesn't say otherwise.
// kubedhcp doesn't expose a per-subnet override yet; every lease currently
// gets this one duration.
const defaultLeaseDuration = time.Hour

// grant describes a lease to record: who it's for, what it grants, and
// which Subnet it belongs to.
type grant struct {
	namespace string
	vlan      string
	mac       net.HardwareAddr
	ip        net.IP
	hostname  string
}

// recordLease creates or refreshes the Lease for g.mac/g.ip, named after
// the MAC so repeated calls for the same client converge on one object.
func recordLease(ctx context.Context, k8sClient client.Client, want grant) error {
	var lease metalv1alpha1.Lease

	key := client.ObjectKey{Namespace: want.namespace, Name: leaseName(want.mac)}

	err := k8sClient.Get(ctx, key, &lease)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("get lease %s: %w", key, err)
		}

		lease = metalv1alpha1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
		}
		lease.Spec = leaseSpec(want)

		err = k8sClient.Create(ctx, &lease)
		if err != nil {
			return fmt.Errorf("create lease %s: %w", key, err)
		}

		return nil
	}

	lease.Spec = leaseSpec(want)

	err = k8sClient.Update(ctx, &lease)
	if err != nil {
		return fmt.Errorf("update lease %s: %w", key, err)
	}

	return nil
}

func leaseSpec(want grant) metalv1alpha1.LeaseSpec {
	return metalv1alpha1.LeaseSpec{
		VLAN:      want.vlan,
		MAC:       want.mac.String(),
		IP:        want.ip.String(),
		Hostname:  want.hostname,
		ExpiresAt: metav1.NewTime(time.Now().Add(defaultLeaseDuration)),
	}
}

// deleteLease removes the Lease for mac, if any. A missing Lease is not an
// error: the client may RELEASE a lease kubedhcp never recorded (e.g. after
// a server restart that lost nothing, since Leases are the durable copy).
func deleteLease(ctx context.Context, k8sClient client.Client, namespace string, mac net.HardwareAddr) error {
	lease := metalv1alpha1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: leaseName(mac), Namespace: namespace},
	}

	err := k8sClient.Delete(ctx, &lease)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete lease %s: %w", lease.Name, err)
	}

	return nil
}

// leaseName derives a valid Kubernetes object name from a MAC address, e.g.
// "aa:bb:cc:dd:ee:ff" becomes "aa-bb-cc-dd-ee-ff".
func leaseName(mac net.HardwareAddr) string {
	return strings.ReplaceAll(mac.String(), ":", "-")
}
