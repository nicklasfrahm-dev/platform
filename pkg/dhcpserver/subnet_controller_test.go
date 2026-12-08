package dhcpserver_test

import (
	"context"
	"sync"
	"testing"
	"time"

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

// fakeServer is a dhcpserver.Server stub that records whether Stop was called
// and counts resyncs on its starter.
type fakeServer struct {
	stopped *bool
	starter *fakeStarter
}

func (s fakeServer) Stop() { *s.stopped = true }

func (s fakeServer) Resync(context.Context, *metalv1alpha1.Subnet) error {
	s.starter.mu.Lock()
	defer s.starter.mu.Unlock()

	s.starter.resyncs++

	return nil
}

// fakeStarter is a dhcpserver.StartFunc that records every call and hands
// back a fakeServer whose stopped flag the test can inspect.
type fakeStarter struct {
	mu         sync.Mutex
	calls      []string
	resyncs    int
	lastServer map[string]*bool
}

func newFakeStarter() *fakeStarter {
	return &fakeStarter{lastServer: map[string]*bool{}}
}

//nolint:ireturn // dhcpserver.StartFunc is defined to return this interface
func (s *fakeStarter) start(subnet *metalv1alpha1.Subnet) (dhcpserver.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := subnet.Namespace + "/" + subnet.Name
	s.calls = append(s.calls, key+"@"+subnet.Spec.Interface)
	stopped := false
	s.lastServer[key] = &stopped

	return fakeServer{stopped: &stopped, starter: s}, nil
}

func (s *fakeStarter) callLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.calls...)
}

func (s *fakeStarter) resyncCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.resyncs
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

func TestSubnetControllerResyncsRunningListener(t *testing.T) {
	t.Parallel()

	subnet := &metalv1alpha1.Subnet{
		Name: testSubnetName, Namespace: testNamespace,
		Spec: metalv1alpha1.SubnetSpec{Interface: testInterfaceA},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(subnet).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{
		Client: k8sClient, Start: starter.start, Namespace: testNamespace, ResyncInterval: time.Minute,
	}
	req := ctrl.Request{Namespace: testNamespace, Name: testSubnetName}

	first, err := reconciler.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("first reconcile: %v", err)
	}

	if starter.resyncCount() != 0 || first.RequeueAfter != time.Minute {
		t.Fatalf("after start: resyncs = %d, requeue = %s; want 0 and 1m", starter.resyncCount(), first.RequeueAfter)
	}

	second, err := reconciler.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("second reconcile: %v", err)
	}

	if got := len(starter.callLog()); got != 1 {
		t.Errorf("starts = %d, want 1 (a resync must not restart the listener)", got)
	}

	if starter.resyncCount() != 1 || second.RequeueAfter != time.Minute {
		t.Errorf("after resync: resyncs = %d, requeue = %s; want 1 and 1m", starter.resyncCount(), second.RequeueAfter)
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

func reconcileSubnet(t *testing.T, reconciler *dhcpserver.SubnetController, name string) {
	t.Helper()

	_, err := reconciler.Reconcile(t.Context(), ctrl.Request{Namespace: testNamespace, Name: name})
	if err != nil {
		t.Fatalf("reconcile %s: %v", name, err)
	}
}

func subnetOn(name string, vlan int32) *metalv1alpha1.Subnet {
	return &metalv1alpha1.Subnet{
		Name: name, Namespace: testNamespace,
		Spec: metalv1alpha1.SubnetSpec{Interface: testInterfaceA, VLAN: vlan},
	}
}

func TestSubnetControllerRefusesDuplicateLink(t *testing.T) {
	t.Parallel()

	owner, duplicate := subnetOn("a", 0), subnetOn("b", 0)
	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(owner, duplicate).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{Client: k8sClient, Start: starter.start, Namespace: testNamespace}

	// Reconcile the duplicate first: being first to reconcile must not win.
	reconcileSubnet(t, reconciler, "b")
	reconcileSubnet(t, reconciler, "a")

	calls := starter.callLog()
	if len(calls) != 1 || calls[0] != testNamespace+"/a@"+testInterfaceA {
		t.Fatalf("starts = %v, want only the owner a", calls)
	}

	err := k8sClient.Delete(t.Context(), owner)
	if err != nil {
		t.Fatalf("delete owner: %v", err)
	}

	reconcileSubnet(t, reconciler, "a")
	reconcileSubnet(t, reconciler, "b")

	if calls := starter.callLog(); len(calls) != 2 || calls[1] != testNamespace+"/b@"+testInterfaceA {
		t.Errorf("starts = %v, want b to take over once a is gone", calls)
	}
}

func TestSubnetControllerServesDifferentVLANsOnOneInterface(t *testing.T) {
	t.Parallel()

	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).
		WithObjects(subnetOn("a", 120), subnetOn("b", 130), subnetOn("c", 0)).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{Client: k8sClient, Start: starter.start, Namespace: testNamespace}

	for _, name := range []string{"a", "b", "c"} {
		reconcileSubnet(t, reconciler, name)
	}

	if calls := starter.callLog(); len(calls) != 3 {
		t.Errorf("starts = %v, want all three: two VLANs and untagged make a trunk", calls)
	}
}

func TestSubnetControllerRestartsOnVLANChange(t *testing.T) {
	t.Parallel()

	subnet := subnetOn("a", 120)
	k8sClient := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(subnet).Build()
	starter := newFakeStarter()
	reconciler := &dhcpserver.SubnetController{Client: k8sClient, Start: starter.start, Namespace: testNamespace}

	reconcileSubnet(t, reconciler, "a")

	subnet.Spec.VLAN = 130

	err := k8sClient.Update(t.Context(), subnet)
	if err != nil {
		t.Fatalf("update subnet: %v", err)
	}

	reconcileSubnet(t, reconciler, "a")

	if calls := starter.callLog(); len(calls) != 2 {
		t.Errorf("starts = %v, want a restart after the VLAN changed", calls)
	}

	if starter.resyncCount() != 0 {
		t.Error("the listener for the old VLAN should have been replaced, not resynced")
	}
}
