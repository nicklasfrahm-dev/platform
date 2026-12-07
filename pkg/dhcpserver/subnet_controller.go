package dhcpserver

import (
	"context"
	"fmt"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
)

// Server is a running per-subnet DHCP listener.
type Server interface {
	// Stop shuts the listener down. It does not block until fully stopped.
	Stop()

	// Resync re-asserts whatever host state the listener depends on, such as
	// its interface address, which something outside kubedhcp may have
	// reverted since Start (e.g. a full machine config re-apply).
	Resync(ctx context.Context, subnet *metalv1alpha1.Subnet) error
}

// StartFunc starts serving subnet on its declared interface.
type StartFunc func(subnet *metalv1alpha1.Subnet) (Server, error)

// running is what SubnetController remembers about one Subnet's listener,
// so it can tell "already correct" from "interface changed" from "new".
type running struct {
	interfaceName string
	server        Server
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

	c.mu.Lock()
	servers := c.serverMap()
	current, found := servers[req.NamespacedName]
	c.mu.Unlock()

	if found && current.interfaceName == subnet.Spec.Interface {
		err = current.server.Resync(ctx, &subnet)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("resync %s on %s: %w", req.NamespacedName, subnet.Spec.Interface, err)
		}

		return ctrl.Result{RequeueAfter: c.ResyncInterval}, nil
	}

	if found {
		c.stop(req.NamespacedName)
	}

	srv, err := c.Start(&subnet)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("start dhcp server for %s on %s: %w", req.NamespacedName, subnet.Spec.Interface, err)
	}

	c.mu.Lock()
	c.serverMap()[req.NamespacedName] = running{interfaceName: subnet.Spec.Interface, server: srv}
	c.mu.Unlock()

	return ctrl.Result{RequeueAfter: c.ResyncInterval}, nil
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

	err := ctrl.NewControllerManagedBy(mgr).
		For(&metalv1alpha1.Subnet{}, builder.WithPredicates(inNamespace)).
		Complete(c)
	if err != nil {
		return fmt.Errorf("set up subnet controller: %w", err)
	}

	return nil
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
