package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"sync"

	"github.com/coredhcp/coredhcp/config"
	coredhcplog "github.com/coredhcp/coredhcp/logger"
	"github.com/coredhcp/coredhcp/plugins"
	"github.com/coredhcp/coredhcp/server"
	"github.com/sirupsen/logrus"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
	"github.com/nicklasfrahm-dev/platform/pkg/talosnet"
)

// dhcpServerPort is the standard DHCPv4 server port.
const dhcpServerPort = 67

//nolint:gochecknoglobals // package-level logger, same pattern as pkg/dhcpserver and pkg/leaseprobe
var log = slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("component", "cmd/kubedhcp")

// registerMetalPlugin registers pkg/dhcpserver's CoreDHCP plugin exactly
// once: CoreDHCP's registry panics on a second registration of the same
// name, which startSubnetServer would otherwise trigger on every Subnet
// change after the first.
//
//nolint:gochecknoglobals // see above
var registerMetalPlugin sync.Once

// runningServer adapts a *server.Servers plus the Talos interface it was
// bound to into dhcpserver.Server: stopping it tears down the listener and
// hands the interface back to Talos's default management.
type runningServer struct {
	coreDHCP *server.Servers
	iface    string
}

func (r runningServer) Stop() {
	r.coreDHCP.Close()

	ctx := context.Background()

	talos, err := talosnet.NewClient(ctx)
	if err != nil {
		log.Error("Dial talos", "interface", r.iface, "error", err)

		return
	}
	defer talos.Close() //nolint:errcheck // best-effort on an already-logged path

	err = talos.RemoveLinkConfig(ctx, r.iface)
	if err != nil {
		log.Error("Remove link config", "interface", r.iface, "error", err)
	}
}

// startSubnetServer ensures subnet's declared interface carries the address
// its clients need a route back from, then runs a CoreDHCP server bound to
// that interface, serving subnet via pkg/dhcpserver's plugin. It implements
// dhcpserver.StartFunc.
//
//nolint:ireturn // dhcpserver.StartFunc is defined to return this interface
func startSubnetServer(subnet *metalv1alpha1.Subnet) (dhcpserver.Server, error) {
	addr, err := linkAddress(subnet)
	if err != nil {
		return nil, fmt.Errorf("compute link address: %w", err)
	}

	ctx := context.Background()

	talos, err := talosnet.NewClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("dial talos: %w", err)
	}
	defer talos.Close() //nolint:errcheck // nothing actionable left to do with a close error here

	err = talos.EnsureLinkAddress(ctx, subnet.Spec.Interface, addr)
	if err != nil {
		return nil, fmt.Errorf("ensure link address: %w", err)
	}

	var regErr error

	registerMetalPlugin.Do(func() {
		// CoreDHCP logs its own startup/plugin-loading diagnostics through a
		// package-level logrus logger we never call directly; this is the
		// only hook available to make that output JSON too, since GetLogger
		// returns a *logrus.Entry sharing one underlying *logrus.Logger.
		coreLogger := coredhcplog.GetLogger("").Logger
		coreLogger.SetFormatter(&logrus.JSONFormatter{})
		coreLogger.AddHook(dhcpComponentHook{})

		regErr = plugins.RegisterPlugin(&dhcpserver.Plugin)
	})

	if regErr != nil {
		return nil, fmt.Errorf("register dhcp plugin: %w", regErr)
	}

	cfg := config.New()
	cfg.Server4 = &config.ServerConfig{
		Addresses: []net.UDPAddr{{IP: net.IPv4zero, Port: dhcpServerPort, Zone: subnet.Spec.Interface}},
		Plugins: []config.PluginConfig{
			{Name: dhcpserver.Plugin.Name, Args: []string{subnet.Namespace, subnet.Name}},
		},
	}

	srv, err := server.Start(cfg)
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}

	return runningServer{coreDHCP: srv, iface: subnet.Spec.Interface}, nil
}

// linkAddress derives the address kubedhcp's host interface should hold
// while serving subnet: its declared router address, at the CIDR's prefix
// length. Without a route to its own pool on that interface, kubedhcp can
// hand out leases but can never reach a client again to re-probe it.
func linkAddress(subnet *metalv1alpha1.Subnet) (netip.Prefix, error) {
	_, cidr, err := net.ParseCIDR(subnet.Spec.CIDR)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("parse cidr %q: %w", subnet.Spec.CIDR, err)
	}

	ones, _ := cidr.Mask.Size()

	router, err := netip.ParseAddr(subnet.Spec.Router)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("parse router %q: %w", subnet.Spec.Router, err)
	}

	return netip.PrefixFrom(router, ones), nil
}
