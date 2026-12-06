package talosnet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/cosi-project/runtime/pkg/resource"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	talosconfig "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
)

// errUnexpectedResourceType is returned when the config namespace's active
// machine config resource isn't the type the machinery package defines.
var errUnexpectedResourceType = errors.New("unexpected resource type for machine config")

// errManagementInterface is returned when a caller asks to reconfigure the
// interface currently carrying the node's default route -- almost always
// its WAN/management link, and the one the Talos API call itself depends
// on. There is no legitimate reason for a Subnet to declare that interface;
// a Subnet CR with a wrong or stale spec.interface is the realistic way
// this gets hit, and applying it would have cut off the node (confirmed:
// this is exactly what took zebra off the network during development).
var errManagementInterface = errors.New("refusing to reconfigure the interface carrying the node's default route")

// EnsureLinkAddress brings iface up carrying exactly addr, applied
// immediately through the Talos API. LinkConfig documents merge by name, so
// calling this repeatedly for the same interface converges on one document
// rather than accumulating duplicates -- safe to call on every reconcile.
func (c *Client) EnsureLinkAddress(ctx context.Context, iface string, addr netip.Prefix) error {
	err := c.guardManagementInterface(ctx, iface)
	if err != nil {
		return err
	}

	return c.applyPatch(ctx, fmt.Sprintf(linkAddressPatch, iface, addr))
}

// RemoveLinkConfig deletes the LinkConfig document for iface, if any,
// returning it to Talos's default (DHCP) management. Not an error if no
// such document exists.
func (c *Client) RemoveLinkConfig(ctx context.Context, iface string) error {
	err := c.guardManagementInterface(ctx, iface)
	if err != nil {
		return err
	}

	return c.applyPatch(ctx, fmt.Sprintf(linkDeletePatch, iface))
}

// guardManagementInterface refuses to let iface be reconfigured if it is
// currently carrying a default route, determined fresh from the node's live
// routing table rather than a hardcoded name -- interface names on this
// hardware have already proven unstable across reboots in this project, so
// a name-based denylist would be both brittle and easy to bypass by
// accident.
func (c *Client) guardManagementInterface(ctx context.Context, iface string) error {
	list, err := c.talos.COSI.List(ctx, resource.NewMetadata(
		network.NamespaceName, network.RouteStatusType, "", resource.VersionUndefined,
	))
	if err != nil {
		return fmt.Errorf("list routes: %w", err)
	}

	if defaultRouteInterfaces(list.Items)[iface] {
		return fmt.Errorf("%w: %s", errManagementInterface, iface)
	}

	return nil
}

// defaultRouteInterfaces returns the set of link names currently carrying a
// default route (IPv4 and/or IPv6).
func defaultRouteInterfaces(items []resource.Resource) map[string]bool {
	ifaces := make(map[string]bool)

	for _, item := range items {
		route, ok := item.(*network.RouteStatus)
		if !ok {
			continue
		}

		spec := route.TypedSpec()
		if spec.OutLinkName != "" && spec.Destination.Bits() == 0 {
			ifaces[spec.OutLinkName] = true
		}
	}

	return ifaces
}

const (
	linkAddressPatch = `apiVersion: v1alpha1
kind: LinkConfig
name: %s
up: true
addresses:
    - address: %s
`

	linkDeletePatch = `apiVersion: v1alpha1
kind: LinkConfig
name: %s
$patch: delete
`
)

// applyPatch merges patchYAML into the node's current machine config and
// sends the result, the same way `talosctl apply-config --config-patch`
// does: read the live config, merge client-side, send the full result (the
// ApplyConfiguration RPC does not merge server-side).
func (c *Client) applyPatch(ctx context.Context, patchYAML string) error {
	patch, err := configpatcher.LoadPatch([]byte(patchYAML))
	if err != nil {
		return fmt.Errorf("load patch: %w", err)
	}

	current, err := c.currentConfig(ctx)
	if err != nil {
		return err
	}

	merged, err := configpatcher.Apply(configpatcher.WithBytes(current), []configpatcher.Patch{patch})
	if err != nil {
		return fmt.Errorf("apply patch: %w", err)
	}

	mergedBytes, err := merged.Bytes()
	if err != nil {
		return fmt.Errorf("render merged config: %w", err)
	}

	if configUnchanged(current, mergedBytes) {
		return nil
	}

	_, err = c.talos.ApplyConfiguration(ctx, &machineapi.ApplyConfigurationRequest{
		Data: mergedBytes,
		Mode: machineapi.ApplyConfigurationRequest_AUTO,
	})
	if err != nil {
		return fmt.Errorf("apply configuration: %w", err)
	}

	return nil
}

// configUnchanged reports whether applying a patch would leave the machine
// config byte-for-byte as it already is. Skipping the ApplyConfiguration
// call in that case matters here specifically: unlike talosctl's one-off
// `patch mc` (which sends the RPC unconditionally), EnsureLinkAddress and
// RemoveLinkConfig are called from a reconciler whose in-memory "already
// applied" tracking resets on every kubedhcp restart, which would otherwise
// resend the full config on every restart even when nothing changed.
func configUnchanged(current, merged []byte) bool {
	return bytes.Equal(bytes.TrimSpace(current), bytes.TrimSpace(merged))
}

// currentConfig reads the node's active machine config as bytes, the same
// representation configpatcher.WithBytes expects.
func (c *Client) currentConfig(ctx context.Context) ([]byte, error) {
	res, err := c.talos.COSI.Get(ctx, resource.NewMetadata(
		talosconfig.NamespaceName, talosconfig.MachineConfigType, talosconfig.ActiveID, resource.VersionUndefined,
	))
	if err != nil {
		return nil, fmt.Errorf("get machine config: %w", err)
	}

	mc, ok := res.(*talosconfig.MachineConfig)
	if !ok {
		return nil, fmt.Errorf("%w: %T", errUnexpectedResourceType, res)
	}

	b, err := mc.Provider().Bytes()
	if err != nil {
		return nil, fmt.Errorf("render current config: %w", err)
	}

	return b, nil
}
