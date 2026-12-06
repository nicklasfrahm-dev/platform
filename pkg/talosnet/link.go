package talosnet

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/cosi-project/runtime/pkg/resource"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	talosconfig "github.com/siderolabs/talos/pkg/machinery/resources/config"
)

// errUnexpectedResourceType is returned when the config namespace's active
// machine config resource isn't the type the machinery package defines.
var errUnexpectedResourceType = errors.New("unexpected resource type for machine config")

// EnsureLinkAddress brings iface up carrying exactly addr, applied
// immediately through the Talos API. LinkConfig documents merge by name, so
// calling this repeatedly for the same interface converges on one document
// rather than accumulating duplicates -- safe to call on every reconcile.
func (c *Client) EnsureLinkAddress(ctx context.Context, iface string, addr netip.Prefix) error {
	return c.applyPatch(ctx, fmt.Sprintf(linkAddressPatch, iface, addr))
}

// RemoveLinkConfig deletes the LinkConfig document for iface, if any,
// returning it to Talos's default (DHCP) management. Not an error if no
// such document exists.
func (c *Client) RemoveLinkConfig(ctx context.Context, iface string) error {
	return c.applyPatch(ctx, fmt.Sprintf(linkDeletePatch, iface))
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

	_, err = c.talos.ApplyConfiguration(ctx, &machineapi.ApplyConfigurationRequest{
		Data: mergedBytes,
		Mode: machineapi.ApplyConfigurationRequest_AUTO,
	})
	if err != nil {
		return fmt.Errorf("apply configuration: %w", err)
	}

	return nil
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
