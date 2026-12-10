package dhcpserver

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
)

// Server is a running per-subnet DHCP listener.
type Server interface {
	// Stop shuts the listener down. It does not block until fully stopped.
	Stop()

	// Resync re-asserts whatever host state the listener depends on, such as
	// its interface address, which something outside kraut may have
	// reverted since Start (e.g. a full machine config re-apply).
	Resync(ctx context.Context, subnet *metalv1alpha1.Subnet) error
}

// StartFunc starts serving subnet on its declared interface.
type StartFunc func(subnet *metalv1alpha1.Subnet) (Server, error)

// errLinkTaken is logged when a Subnet asks for an interface and VLAN that an
// older Subnet already serves.
var errLinkTaken = errors.New("interface and VLAN are already served by another subnet")

// servedLink is the interface and VLAN (0 for untagged) a Subnet is served
// on; at most one Subnet may serve each.
type servedLink struct {
	iface string
	vlan  int32
}

func linkOf(subnet *metalv1alpha1.Subnet) servedLink {
	return servedLink{iface: subnet.Spec.Interface, vlan: subnet.Spec.VLAN}
}

// running is what SubnetController remembers about one Subnet's listener,
// so it can tell "already correct" from "link changed" from "new".
type running struct {
	link   servedLink
	server Server
}

// SubnetController reconciles Subnet objects by starting, restarting, or
// stopping a DHCP listener to match each Subnet's spec.interface. Which
// interfaces actually go live is therefore decided entirely by the Subnet
// objects themselves, watched continuously, not by a one-shot read at
// startup.
type SubnetController struct {
	client.Client

	// Start starts a DHCP listener. Required.
	Start StartFunc

	// Namespace restricts which Subnets this controller watches.
	Namespace string

	// ResyncInterval is how often a running listener's host state is
	// re-asserted. Zero disables periodic resyncs.
	ResyncInterval time.Duration

	mu      sync.Mutex
	servers map[types.NamespacedName]running
}

// Reconcile implements reconcile.Reconciler.
func (c *SubnetController) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var subnet metalv1alpha1.Subnet

	err := c.Get(ctx, req.NamespacedName, &subnet)
	if err != nil {
		if apierrors.IsNotFound(err) {
			c.stop(req.NamespacedName)

			return ctrl.Result{}, nil
		}

		return ctrl.Result{}, fmt.Errorf("get subnet %s: %w", req.NamespacedName, err)
	}

	if subnet.Spec.Interface == "" {
		c.stop(req.NamespacedName)

		return ctrl.Result{}, nil
	}

	owner, err := c.linkOwner(ctx, &subnet)
	if err != nil {
		return ctrl.Result{}, err
	}

	if owner != subnet.Name {
		c.stop(req.NamespacedName)
		ctrl.LoggerFrom(ctx).Error(errLinkTaken, "Refusing to serve subnet",
			"interface", subnet.Spec.Interface, "vlan", subnet.Spec.VLAN, "servedBy", owner)

		return ctrl.Result{}, nil
	}

	return c.serve(ctx, req.NamespacedName, &subnet)
}

// StopAll stops every listener this controller has started. Call it on
// manager shutdown.
func (c *SubnetController) StopAll() {
	c.mu.Lock()
	servers := c.serverMap()
	c.servers = map[types.NamespacedName]running{}
	c.mu.Unlock()

	for _, s := range servers {
		s.server.Stop()
	}
}

// SetupWithManager registers the controller with mgr.
func (c *SubnetController) SetupWithManager(mgr ctrl.Manager) error {
	c.Client = mgr.GetClient()

	inNamespace := predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj.GetNamespace() == c.Namespace
	})

	// Every Subnet event also wakes the Subnets sharing its interface, so a
	// Subnet refused for a taken link starts as soon as the owner leaves.
	err := ctrl.NewControllerManagedBy(mgr).
		Named("subnet").
		Watches(&metalv1alpha1.Subnet{},
			handler.EnqueueRequestsFromMapFunc(c.sharingInterface),
			builder.WithPredicates(inNamespace)).
		Complete(c)
	if err != nil {
		return fmt.Errorf("set up subnet controller: %w", err)
	}

	return nil
}

// serve resyncs name's listener if it already serves subnet's link, or
// (re)starts it otherwise.
func (c *SubnetController) serve(
	ctx context.Context, name types.NamespacedName, subnet *metalv1alpha1.Subnet,
) (ctrl.Result, error) {
	c.mu.Lock()
	current, found := c.serverMap()[name]
	c.mu.Unlock()

	if found && current.link == linkOf(subnet) {
		err := current.server.Resync(ctx, subnet)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("resync %s on %s: %w", name, subnet.Spec.Interface, err)
		}

		return ctrl.Result{RequeueAfter: c.ResyncInterval}, nil
	}

	if found {
		c.stop(name)
	}

	srv, err := c.Start(subnet)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("start dhcp server for %s on %s: %w", name, subnet.Spec.Interface, err)
	}

	c.mu.Lock()
	c.serverMap()[name] = running{link: linkOf(subnet), server: srv}
	c.mu.Unlock()

	return ctrl.Result{RequeueAfter: c.ResyncInterval}, nil
}

// linkOwner returns the name of the Subnet entitled to subnet's interface and
// VLAN: the oldest one asking for it, by creation time and then name.
func (c *SubnetController) linkOwner(ctx context.Context, subnet *metalv1alpha1.Subnet) (string, error) {
	var list metalv1alpha1.SubnetList

	err := c.List(ctx, &list, client.InNamespace(subnet.Namespace))
	if err != nil {
		return "", fmt.Errorf("list subnets: %w", err)
	}

	owner := subnet

	for i := range list.Items {
		other := &list.Items[i]
		if linkOf(other) != linkOf(subnet) || !other.DeletionTimestamp.IsZero() {
			continue
		}

		if olderThan(other, owner) {
			owner = other
		}
	}

	return owner.Name, nil
}

func olderThan(a, b *metalv1alpha1.Subnet) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}

	return a.Name < b.Name
}

// sharingInterface maps a Subnet event to every Subnet on the same interface,
// itself included.
func (c *SubnetController) sharingInterface(ctx context.Context, obj client.Object) []reconcile.Request {
	subnet, ok := obj.(*metalv1alpha1.Subnet)
	if !ok {
		return nil
	}

	requests := []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(subnet)}}

	if subnet.Spec.Interface == "" {
		return requests
	}

	var list metalv1alpha1.SubnetList

	err := c.List(ctx, &list, client.InNamespace(subnet.Namespace))
	if err != nil {
		return requests
	}

	for i := range list.Items {
		other := &list.Items[i]
		if other.Name != subnet.Name && other.Spec.Interface == subnet.Spec.Interface {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(other)})
		}
	}

	return requests
}

// serverMap lazily initializes and returns c.servers, so a SubnetController
// built as a struct literal (as tests do, skipping SetupWithManager) still
// works.
func (c *SubnetController) serverMap() map[types.NamespacedName]running {
	if c.servers == nil {
		c.servers = map[types.NamespacedName]running{}
	}

	return c.servers
}

// stop stops and forgets the listener for name, if one is running.
func (c *SubnetController) stop(name types.NamespacedName) {
	c.mu.Lock()
	current, found := c.serverMap()[name]

	if found {
		delete(c.serverMap(), name)
	}

	c.mu.Unlock()

	if found {
		current.server.Stop()
	}
}
