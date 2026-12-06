// Package leaseprobe implements a controller that periodically probes each
// Lease's IP address and records whether it's still reachable, independent
// of kubedhcp's own DHCP-driven writes to Spec.
package leaseprobe

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
)

// defaultInterval is how often a Lease is re-probed when Controller.Interval
// is left unset.
const defaultInterval = time.Minute

// Prober reports whether host is currently reachable.
type Prober func(ctx context.Context, host string) bool

// Controller reconciles Lease objects by probing their IP on a fixed
// interval and recording the result in Status.LastSeenAt. A lease can be
// unexpired from kubedhcp's point of view while the host behind it is
// powered off or unplugged; that's the gap this closes.
type Controller struct {
	client.Client

	// Probe checks whether an IP address is currently reachable. Defaults
	// to IcmpProbe if nil.
	Probe Prober

	// Interval is how often each Lease is re-probed. Defaults to one minute
	// if zero.
	Interval time.Duration
}

// Reconcile probes a single Lease's IP and updates its status.
func (c *Controller) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var lease metalv1alpha1.Lease

	err := c.Get(ctx, req.NamespacedName, &lease)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}

		return ctrl.Result{}, fmt.Errorf("get lease %s: %w", req.NamespacedName, err)
	}

	probe := c.Probe
	if probe == nil {
		probe = IcmpProbe
	}

	if probe(ctx, lease.Spec.IP) {
		now := metav1.Now()
		lease.Status.LastSeenAt = &now

		err = c.Status().Update(ctx, &lease)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("update lease %s status: %w", req.NamespacedName, err)
		}
	}

	interval := c.Interval
	if interval <= 0 {
		interval = defaultInterval
	}

	return ctrl.Result{RequeueAfter: interval}, nil
}

// SetupWithManager registers the controller with mgr.
func (c *Controller) SetupWithManager(mgr ctrl.Manager) error {
	c.Client = mgr.GetClient()

	err := ctrl.NewControllerManagedBy(mgr).
		For(&metalv1alpha1.Lease{}).
		Complete(c)
	if err != nil {
		return fmt.Errorf("set up lease controller: %w", err)
	}

	return nil
}
