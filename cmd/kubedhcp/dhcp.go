package main

import (
	"context"
	"fmt"
	"net"
	"sync"

	"github.com/coredhcp/coredhcp/config"
	"github.com/coredhcp/coredhcp/plugins"
	"github.com/coredhcp/coredhcp/server"
	"sigs.k8s.io/controller-runtime/pkg/client"

	metalv1alpha1 "github.com/nicklasfrahm-dev/platform/api/metal/v1alpha1"
	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
)

// dhcpServerPort is the standard DHCPv4 server port.
const dhcpServerPort = 67

// registerMetalPlugin registers pkg/dhcpserver's CoreDHCP plugin exactly
// once: CoreDHCP's registry panics on a second registration of the same
// name, which startSubnetServer would otherwise trigger once per Subnet.
//
//nolint:gochecknoglobals // see above
var registerMetalPlugin sync.Once

// dhcpRunnable is a controller-runtime manager.Runnable that discovers
// every Subnet in namespace and runs one CoreDHCP server per Subnet that
// declares an Interface, bound to that interface.
//
// Which interfaces get a live DHCP listener is therefore decided entirely
// by what's written into a Subnet's spec.interface, not by a flag on this
// binary: nothing goes live on a given interface until some Subnet names
// it.
type dhcpRunnable struct {
	namespace string
	client    client.Client
}

// Start implements manager.Runnable.
func (r *dhcpRunnable) Start(ctx context.Context) error {
	var subnets metalv1alpha1.SubnetList

	err := r.client.List(ctx, &subnets, client.InNamespace(r.namespace))
	if err != nil {
		return fmt.Errorf("list subnets in %s: %w", r.namespace, err)
	}

	servers, err := startServers(r.namespace, subnets.Items)
	if err != nil {
		return err
	}

	if len(servers) == 0 {
		return nil
	}

	go func() {
		<-ctx.Done()

		for _, srv := range servers {
			srv.Close()
		}
	}()

	return waitAll(servers)
}

// startServers starts one CoreDHCP server per subnet that declares an
// Interface, stopping everything already started if any one fails.
func startServers(namespace string, subnets []metalv1alpha1.Subnet) ([]*server.Servers, error) {
	servers := make([]*server.Servers, 0, len(subnets))

	for _, subnet := range subnets {
		if subnet.Spec.Interface == "" {
			continue
		}

		srv, err := startSubnetServer(namespace, subnet.Name, subnet.Spec.Interface)
		if err != nil {
			for _, started := range servers {
				started.Close()
			}

			return nil, fmt.Errorf("start dhcp server for subnet %s on %s: %w", subnet.Name, subnet.Spec.Interface, err)
		}

		servers = append(servers, srv)
	}

	return servers, nil
}

// startSubnetServer runs a CoreDHCP server bound to interfaceName, serving
// subnetName from namespace via pkg/dhcpserver's plugin.
func startSubnetServer(namespace, subnetName, interfaceName string) (*server.Servers, error) {
	var regErr error

	registerMetalPlugin.Do(func() {
		regErr = plugins.RegisterPlugin(&dhcpserver.Plugin)
	})

	if regErr != nil {
		return nil, fmt.Errorf("register dhcp plugin: %w", regErr)
	}

	cfg := config.New()
	cfg.Server4 = &config.ServerConfig{
		Addresses: []net.UDPAddr{{IP: net.IPv4zero, Port: dhcpServerPort, Zone: interfaceName}},
		Plugins: []config.PluginConfig{
			{Name: dhcpserver.Plugin.Name, Args: []string{namespace, subnetName}},
		},
	}

	srv, err := server.Start(cfg)
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}

	return srv, nil
}

// waitAll blocks until every server has stopped, returning the first error
// any of them reports.
func waitAll(servers []*server.Servers) error {
	errs := make(chan error, len(servers))

	for _, srv := range servers {
		go func() { errs <- srv.Wait() }()
	}

	var firstErr error

	for range servers {
		err := <-errs
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("dhcp server: %w", err)
		}
	}

	return firstErr
}
