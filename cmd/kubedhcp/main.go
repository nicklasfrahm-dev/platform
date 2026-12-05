// Package main is the entry point for kubedhcp, a controller-runtime
// manager that runs the lease-probing controller and, when --dhcp-interface
// is set, a CoreDHCP server bound to that interface.
package main

import (
	"flag"
	"os"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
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
	dhcpInterface string
	dhcpNamespace string
	dhcpSubnet    string
}

func parseFlags() flags {
	var opts flags

	flag.StringVar(&opts.metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&opts.probeAddr, "health-probe-bind-address", ":8081",
		"The address the health probe endpoint binds to.")
	flag.BoolVar(&opts.leaderElect, "leader-elect", false, "Enable leader election for the controller manager.")
	flag.DurationVar(&opts.probeInterval, "probe-interval", time.Minute, "How often each Lease's IP is re-probed.")
	flag.StringVar(&opts.dhcpInterface, "dhcp-interface", "",
		"Network interface to serve DHCP on (e.g. eth1). Leave unset to run only the lease prober.")
	flag.StringVar(&opts.dhcpNamespace, "dhcp-namespace", "kubedhcp",
		"Namespace holding the Subnet, Reservation, and Lease CRs.")
	flag.StringVar(&opts.dhcpSubnet, "dhcp-subnet", "",
		"Name of the Subnet CR to serve. Required if --dhcp-interface is set.")

	zapOptions := ctrlzap.Options{Development: true}
	zapOptions.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(ctrlzap.New(ctrlzap.UseFlagOptions(&zapOptions)))

	return opts
}

// addDHCPServer wires up the CoreDHCP server as a manager.Runnable when
// opts.dhcpInterface is set; this flag is the deploy-time safety gate for
// going live on a given interface, not a code change.
func addDHCPServer(mgr ctrl.Manager, opts flags, setupLog logr.Logger) {
	if opts.dhcpInterface == "" {
		setupLog.Info("dhcp server disabled (no --dhcp-interface); running the lease prober only")

		return
	}

	if opts.dhcpSubnet == "" {
		setupLog.Error(nil, "--dhcp-subnet is required when --dhcp-interface is set")
		os.Exit(1)
	}

	dhcpserver.SetClient(mgr.GetClient())

	runnable := &dhcpRunnable{
		interfaceName: opts.dhcpInterface, namespace: opts.dhcpNamespace, subnetName: opts.dhcpSubnet,
	}

	err := mgr.Add(runnable)
	if err != nil {
		setupLog.Error(err, "unable to add dhcp server", "interface", opts.dhcpInterface)
		os.Exit(1)
	}

	setupLog.Info("dhcp server enabled",
		"interface", opts.dhcpInterface, "namespace", opts.dhcpNamespace, "subnet", opts.dhcpSubnet)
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
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	leaseController := &leaseprobe.Controller{Interval: opts.probeInterval}

	err = leaseController.SetupWithManager(mgr)
	if err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Lease")
		os.Exit(1)
	}

	addDHCPServer(mgr, opts, setupLog)

	err = mgr.AddHealthzCheck("healthz", healthz.Ping)
	if err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}

	err = mgr.AddReadyzCheck("readyz", healthz.Ping)
	if err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")

	err = mgr.Start(ctrl.SetupSignalHandler())
	if err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
