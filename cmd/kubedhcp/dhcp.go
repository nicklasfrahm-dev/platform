package main

import (
	"fmt"
	"net"
	"sync"

	"github.com/coredhcp/coredhcp/config"
	coredhcplog "github.com/coredhcp/coredhcp/logger"
	"github.com/coredhcp/coredhcp/plugins"
	"github.com/coredhcp/coredhcp/server"
	"github.com/sirupsen/logrus"

	"github.com/nicklasfrahm-dev/platform/pkg/dhcpserver"
)

// dhcpServerPort is the standard DHCPv4 server port.
const dhcpServerPort = 67

// registerMetalPlugin registers pkg/dhcpserver's CoreDHCP plugin exactly
// once: CoreDHCP's registry panics on a second registration of the same
// name, which startSubnetServer would otherwise trigger on every Subnet
// change after the first.
//
//nolint:gochecknoglobals // see above
var registerMetalPlugin sync.Once

// runningServer adapts *server.Servers to dhcpserver.Server.
type runningServer struct {
	*server.Servers
}

func (r runningServer) Stop() { r.Close() }

// startSubnetServer runs a CoreDHCP server bound to interfaceName, serving
// subnetName from namespace via pkg/dhcpserver's plugin. It implements
// dhcpserver.StartFunc.
//
//nolint:ireturn // dhcpserver.StartFunc is defined to return this interface
func startSubnetServer(namespace, subnetName, interfaceName string) (dhcpserver.Server, error) {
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
		Addresses: []net.UDPAddr{{IP: net.IPv4zero, Port: dhcpServerPort, Zone: interfaceName}},
		Plugins: []config.PluginConfig{
			{Name: dhcpserver.Plugin.Name, Args: []string{namespace, subnetName}},
		},
	}

	srv, err := server.Start(cfg)
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}

	return runningServer{srv}, nil
}
