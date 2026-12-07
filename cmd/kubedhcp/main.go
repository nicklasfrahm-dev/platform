// Package main is the entry point for kubedhcp, a controller-runtime
// manager that runs the lease-probing controller and a CoreDHCP server for
// every Subnet CR that declares an interface to serve.
package main

import (
	"context"
	"flag"
	"os"
	"time"

	"log/slog"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
	"github.com/nicklasfrahm-dev/platform/pkg/leaseprobe"
)

//nolint:gochecknoglobals // idiomatic controller-runtime manager scheme
var scheme = runtime.NewScheme()

//nolint:gochecknoinits // idiomatic controller-runtime scheme registration
func init() {
	// Registered even though nothing here uses core types directly yet:
	// enabling --leader-elect creates a coordination.k8s.io Lease object
	// (unrelated to our own metal.nicklasfrahm.dev Lease kind, despite the
	// name), which needs this scheme to work.
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(metalv1alpha1.AddToScheme(scheme))
}

// flags holds every command-line flag kubedhcp accepts.
type flags struct {
	metricsAddr   string
	probeAddr     string
	leaderElect   bool
	probeInterval time.Duration
	dhcpNamespace string
	linkResync    time.Duration
}

func parseFlags() flags {
	var opts flags

	flag.StringVar(&opts.metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&opts.probeAddr, "health-probe-bind-address", ":8081",
		"The address the health probe endpoint binds to.")
	flag.BoolVar(&opts.leaderElect, "leader-elect", false, "Enable leader election for the controller manager.")
	flag.DurationVar(&opts.probeInterval, "probe-interval", time.Minute, "How often each Lease's IP is re-probed.")
	flag.StringVar(&opts.dhcpNamespace, "dhcp-namespace", "kubedhcp",
		"Namespace holding the Subnet, Reservation, and Lease CRs.")
	flag.DurationVar(&opts.linkResync, "link-resync-interval", time.Minute,
		"How often a served interface's address is re-asserted on the node; 0 disables.")

	flag.Parse()

	ctrl.SetLogger(logr.FromSlogHandler(capitalizingHandler{next: slog.NewJSONHandler(os.Stdout, nil)}))

	return opts
}

// addDHCPServer wires up a controller that watches every Subnet in
// opts.dhcpNamespace and starts, restarts, or stops a DHCP listener to
// match each one's spec.interface, continuously -- not just at startup.
// Which interfaces actually go live is decided by those Subnets, not by a
// flag here: a namespace with no such Subnet yet runs the lease prober
// only.
func addDHCPServer(mgr ctrl.Manager, opts flags, setupLog logr.Logger) {
	dhcpserver.SetClient(mgr.GetClient())

	subnetController := &dhcpserver.SubnetController{
		Start:          startSubnetServer,
		Namespace:      opts.dhcpNamespace,
		ResyncInterval: opts.linkResync,
	}

	err := subnetController.SetupWithManager(mgr)
	if err != nil {
		setupLog.Error(err, "Unable to create controller", "controller", "Subnet")
		os.Exit(1)
	}

	err = mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		<-ctx.Done()
		subnetController.StopAll()

		return nil
	}))
	if err != nil {
		setupLog.Error(err, "Unable to add dhcp server shutdown hook")
		os.Exit(1)
	}

	setupLog.Info("DHCP server watching for subnets with an interface declared", "namespace", opts.dhcpNamespace)
}

func main() {
	opts := parseFlags()
	setupLog := ctrl.Log.WithName("setup")

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: opts.metricsAddr},
		HealthProbeBindAddress: opts.probeAddr,
		LeaderElection:         opts.leaderElect,
		LeaderElectionID:       "kubedhcp.metal.nicklasfrahm.dev",
	})
	if err != nil {
		setupLog.Error(err, "Unable to start manager")
		os.Exit(1)
	}

	leaseController := &leaseprobe.Controller{Interval: opts.probeInterval}

	err = leaseController.SetupWithManager(mgr)
	if err != nil {
		setupLog.Error(err, "Unable to create controller", "controller", "Lease")
		os.Exit(1)
	}

	addDHCPServer(mgr, opts, setupLog)

	err = mgr.AddHealthzCheck("healthz", healthz.Ping)
	if err != nil {
		setupLog.Error(err, "Unable to set up health check")
		os.Exit(1)
	}

	err = mgr.AddReadyzCheck("readyz", healthz.Ping)
	if err != nil {
		setupLog.Error(err, "Unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager")

	err = mgr.Start(ctrl.SetupSignalHandler())
	if err != nil {
		setupLog.Error(err, "Problem running manager")
		os.Exit(1)
	}
}
