// Package main is the entry point for kubedhcp, a controller-runtime
// manager that currently runs the lease-probing controller. The DHCP packet
// loop itself (CoreDHCP) is not wired in yet.
package main

import (
	"flag"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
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

func main() {
	var metricsAddr string

	var probeAddr string

	var leaderElect bool

	var probeInterval time.Duration

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the health probe endpoint binds to.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election for the controller manager.")
	flag.DurationVar(&probeInterval, "probe-interval", time.Minute, "How often each Lease's IP is re-probed.")

	zapOptions := ctrlzap.Options{Development: true}
	zapOptions.BindFlags(flag.CommandLine)
	flag.Parse()

	logger := ctrlzap.New(ctrlzap.UseFlagOptions(&zapOptions))
	ctrl.SetLogger(logger)
	setupLog := logger.WithName("setup")

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "kubedhcp.metal.nicklasfrahm.dev",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	leaseController := &leaseprobe.Controller{Interval: probeInterval}

	err = leaseController.SetupWithManager(mgr)
	if err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Lease")
		os.Exit(1)
	}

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
