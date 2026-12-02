package leaseprobe_test

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
	"github.com/nicklasfrahm-dev/platform/pkg/leaseprobe"
)

func newFakeClient(t *testing.T, lease *metalv1alpha1.Lease) *fake.ClientBuilder {
	t.Helper()

	scheme := runtime.NewScheme()

	err := metalv1alpha1.AddToScheme(scheme)
	if err != nil {
		t.Fatalf("add scheme: %v", err)
	}

	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(lease).
		WithStatusSubresource(&metalv1alpha1.Lease{})
}

func TestReconcileRecordsLastSeenWhenReachable(t *testing.T) {
	t.Parallel()

	lease := &metalv1alpha1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "lease-1", Namespace: "kubedhcp"},
		Spec:       metalv1alpha1.LeaseSpec{VLAN: "0011", MAC: "aa:bb:cc:dd:ee:ff", IP: "10.0.11.110"},
	}

	reconciler := &leaseprobe.Controller{
		Client: newFakeClient(t, lease).Build(),
		Probe:  func(_ context.Context, _ string) bool { return true },
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: lease.Name, Namespace: lease.Namespace}}

	_, err := reconciler.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	var got metalv1alpha1.Lease

	err = reconciler.Get(context.Background(), req.NamespacedName, &got)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if got.Status.LastSeenAt == nil {
		t.Fatal("expected LastSeenAt to be set, got nil")
	}
}

func TestReconcileLeavesLastSeenUnsetWhenUnreachable(t *testing.T) {
	t.Parallel()

	lease := &metalv1alpha1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "lease-2", Namespace: "kubedhcp"},
		Spec:       metalv1alpha1.LeaseSpec{VLAN: "0011", MAC: "aa:bb:cc:dd:ee:00", IP: "10.0.11.111"},
	}

	reconciler := &leaseprobe.Controller{
		Client: newFakeClient(t, lease).Build(),
		Probe:  func(_ context.Context, _ string) bool { return false },
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: lease.Name, Namespace: lease.Namespace}}

	_, err := reconciler.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	var got metalv1alpha1.Lease

	err = reconciler.Get(context.Background(), req.NamespacedName, &got)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if got.Status.LastSeenAt != nil {
		t.Fatalf("expected LastSeenAt to stay nil, got %v", got.Status.LastSeenAt)
	}
}
