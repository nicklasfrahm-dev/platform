package dhcpserver_test

import (
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
)

const (
	testInterfaceA = "enp1s0u3"
	testInterfaceB = "end0"
)

// fakeServer is a dhcpserver.Server stub that records whether Stop was called.
type fakeServer struct {
	stopped *bool
}

func (s fakeServer) Stop() { *s.stopped = true }

// fakeStarter is a dhcpserver.StartFunc that records every call and hands
// back a fakeServer whose stopped flag the test can inspect.
type fakeStarter struct {
	mu         sync.Mutex
	calls      []string
	lastServer map[string]*bool
}

func newFakeStarter() *fakeStarter {
	return &fakeStarter{lastServer: map[string]*bool{}}
}

//nolint:ireturn // dhcpserver.StartFunc is defined to return this interface
func (s *fakeStarter) start(namespace, subnetName, interfaceName string) (dhcpserver.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls = append(s.calls, namespace+"/"+subnetName+"@"+interfaceName)
	stopped := false
	s.lastServer[namespace+"/"+subnetName] = &stopped

	return fakeServer{stopped: &stopped}, nil
}

func (s *fakeStarter) callLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.calls...)
}

// isLastStopped reports whether the most recently started server for
// namespace/subnetName has had Stop called on it.
func (s *fakeStarter) isLastStopped(namespace, subnetName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	stopped := s.lastServer[namespace+"/"+subnetName]
	if stopped == nil {
		return true
	}

	return *stopped
}

func reconcileTestSubnet(t *testing.T, reconciler *dhcpserver.SubnetController) {
	t.Helper()

	_, err := reconciler.Reconcile(t.Context(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: testNamespace, Name: testSubnetName},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestSubnetControllerStartsListenerWhenInterfaceDeclared(t *testing.T) {
	t.Parallel()

	subnet := &metalv1alpha1.Subnet{
		ObjectMeta: metav1.ObjectMeta{Name: testSubnetName, Namespace: testNamespace},
		Spec:       metalv1alpha1.SubnetSpec{Interface: testInterfaceA},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(subnet).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{Client: k8sClient, Start: starter.start, Namespace: testNamespace}

	reconcileTestSubnet(t, reconciler)

	if got := len(starter.callLog()); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}

	// Reconciling again with no change must not restart the listener.
	reconcileTestSubnet(t, reconciler)

	if got := len(starter.callLog()); got != 1 {
		t.Fatalf("calls after no-op reconcile = %d, want 1 (still)", got)
	}
}

func TestSubnetControllerRestartsOnInterfaceChange(t *testing.T) {
	t.Parallel()

	subnet := &metalv1alpha1.Subnet{
		ObjectMeta: metav1.ObjectMeta{Name: testSubnetName, Namespace: testNamespace},
		Spec:       metalv1alpha1.SubnetSpec{Interface: testInterfaceA},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(subnet).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{Client: k8sClient, Start: starter.start, Namespace: testNamespace}

	reconcileTestSubnet(t, reconciler)

	subnet.Spec.Interface = testInterfaceB

	err := k8sClient.Update(t.Context(), subnet)
	if err != nil {
		t.Fatalf("update subnet: %v", err)
	}

	reconcileTestSubnet(t, reconciler)

	calls := starter.callLog()
	if len(calls) != 2 {
		t.Fatalf("calls = %v, want 2 entries", calls)
	}

	if calls[0] != testNamespace+"/"+testSubnetName+"@"+testInterfaceA {
		t.Fatalf("calls[0] = %q, want .../enp1s0u3", calls[0])
	}

	if calls[1] != testNamespace+"/"+testSubnetName+"@"+testInterfaceB {
		t.Fatalf("calls[1] = %q, want .../end0", calls[1])
	}
}

func TestSubnetControllerStopsWhenInterfaceCleared(t *testing.T) {
	t.Parallel()

	subnet := &metalv1alpha1.Subnet{
		ObjectMeta: metav1.ObjectMeta{Name: testSubnetName, Namespace: testNamespace},
		Spec:       metalv1alpha1.SubnetSpec{Interface: testInterfaceA},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(subnet).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{Client: k8sClient, Start: starter.start, Namespace: testNamespace}

	reconcileTestSubnet(t, reconciler)

	subnet.Spec.Interface = ""

	err := k8sClient.Update(t.Context(), subnet)
	if err != nil {
		t.Fatalf("update subnet: %v", err)
	}

	reconcileTestSubnet(t, reconciler)

	if !starter.isLastStopped(testNamespace, testSubnetName) {
		t.Fatal("expected the listener to be stopped once the interface was cleared")
	}
}

func TestSubnetControllerStopsOnDelete(t *testing.T) {
	t.Parallel()

	subnet := &metalv1alpha1.Subnet{
		ObjectMeta: metav1.ObjectMeta{Name: testSubnetName, Namespace: testNamespace},
		Spec:       metalv1alpha1.SubnetSpec{Interface: testInterfaceA},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(subnet).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{Client: k8sClient, Start: starter.start, Namespace: testNamespace}

	reconcileTestSubnet(t, reconciler)

	err := k8sClient.Delete(t.Context(), subnet)
	if err != nil {
		t.Fatalf("delete subnet: %v", err)
	}

	reconcileTestSubnet(t, reconciler)

	if !starter.isLastStopped(testNamespace, testSubnetName) {
		t.Fatal("expected the listener to be stopped once the subnet was deleted")
	}
}
