package main

import (
	"context"
	"fmt"
	"net"

	"github.com/coredhcp/coredhcp/config"
	"github.com/coredhcp/coredhcp/plugins"
	"github.com/coredhcp/coredhcp/server"

	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
)

// dhcpServerPort is the standard DHCPv4 server port.
const dhcpServerPort = 67

// dhcpRunnable runs a CoreDHCP server bound to one network interface, as a
// controller-runtime manager.Runnable. It serves leases from the
// metal.nicklasfrahm.dev Subnet named subnetName, in namespace.
type dhcpRunnable struct {
	interfaceName string
	namespace     string
	subnetName    string
}

// Start implements manager.Runnable. It registers the metal plugin, binds
// to r.interfaceName, and blocks until ctx is cancelled or the server
// fails.
func (r *dhcpRunnable) Start(ctx context.Context) error {
	err := plugins.RegisterPlugin(&dhcpserver.Plugin)
	if err != nil {
		return fmt.Errorf("register dhcp plugin: %w", err)
	}

	cfg := config.New()
	cfg.Server4 = &config.ServerConfig{
		Addresses: []net.UDPAddr{{IP: net.IPv4zero, Port: dhcpServerPort, Zone: r.interfaceName}},
		Plugins: []config.PluginConfig{
			{Name: dhcpserver.Plugin.Name, Args: []string{r.namespace, r.subnetName}},
		},
	}

	srv, err := server.Start(cfg)
	if err != nil {
		return fmt.Errorf("start dhcp server on %s: %w", r.interfaceName, err)
	}

	go func() {
		<-ctx.Done()
		srv.Close()
	}()

	err = srv.Wait()
	if err != nil {
		return fmt.Errorf("dhcp server on %s: %w", r.interfaceName, err)
	}

	return nil
}
