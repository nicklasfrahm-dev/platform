// Package talosnet lets kubedhcp manage the network configuration of the
// Talos node it runs on -- link addresses today, bridges later -- through
// Talos's own API, so an interface a Subnet starts serving gets a usable
// local address immediately, without a pre-provisioned static patch or a
// kubedhcp restart.
package talosnet

import (
	"context"
	"fmt"

	talosclient "github.com/siderolabs/talos/pkg/machinery/client"
)

// Client applies machine config changes to the Talos node this process runs
// on, via the local apid reachable through the ServiceAccount credentials
// `talosctl inject serviceaccount` provides.
type Client struct {
	talos *talosclient.Client
}

// NewClient dials the local Talos node.
func NewClient(ctx context.Context) (*Client, error) {
	c, err := talosclient.New(ctx, talosclient.WithDefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("dial talos: %w", err)
	}

	return &Client{talos: c}, nil
}

// Close releases the underlying connection.
func (c *Client) Close() error {
	err := c.talos.Close()
	if err != nil {
		return fmt.Errorf("close talos client: %w", err)
	}

	return nil
}
