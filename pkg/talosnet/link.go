package talosnet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/cosi-project/runtime/pkg/resource"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/nethelpers"
	talosconfig "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
)

var (
	// errUnexpectedResourceType is returned when the config namespace's
	// active machine config resource isn't the type the machinery package
	// defines.
	errUnexpectedResourceType = errors.New("unexpected resource type for machine config")

	// errManagementInterface is returned when a caller names the interface
	// currently carrying the node's default route -- almost always its
	// WAN/management link, and the one the Talos API call itself depends on.
	errManagementInterface = errors.New("refusing to reconfigure the interface carrying the node's default route")

	// errDefaultDHCPDropped is returned when a patch would switch off Talos's
	// default DHCP while a default-route interface relies on it. Talos stops
	// all default DHCP as soon as the config holds any link or DHCP document,
	// so a patch that never mentions the management link can still strip its
	// address; this is what took zebra off the network during development.
	errDefaultDHCPDropped = errors.New("refusing a patch that ends default DHCP on the default-route interface")

	// errNoDefaultRoute is returned when the node has no IPv4 default route
	// to masquerade out of.
	errNoDefaultRoute = errors.New("node has no IPv4 default route")
)

// defaultRouteInterfaces returns the links currently carrying a default
// route, read fresh from the node rather than from a hardcoded name.
func (c *Client) defaultRouteInterfaces(ctx context.Context) (map[string]bool, error) {
	list, err := c.talos.State().List(ctx, resource.NewMetadata(
		network.NamespaceName, network.RouteStatusType, "", resource.VersionUndefined,
	))
	if err != nil {
		return nil, fmt.Errorf("list routes: %w", err)
	}

	return defaultRouteInterfaces(list.Items), nil
}

// DefaultRouteInterface returns the interface carrying the node's IPv4
// default route.
func (c *Client) DefaultRouteInterface(ctx context.Context) (string, error) {
	list, err := c.talos.State().List(ctx, resource.NewMetadata(
		network.NamespaceName, network.RouteStatusType, "", resource.VersionUndefined,
	))
	if err != nil {
		return "", fmt.Errorf("list routes: %w", err)
	}

	iface, ok := defaultRouteInterfaceV4(list.Items)
	if !ok {
		return "", errNoDefaultRoute
	}

	return iface, nil
}

// defaultRouteInterfaceV4 picks the link of the IPv4 default route with the
// lowest metric, breaking ties by name so the choice is stable.
func defaultRouteInterfaceV4(items []resource.Resource) (string, bool) {
	var (
		best     string
		bestPrio uint32
		found    bool
	)

	for _, item := range items {
		route, ok := item.(*network.RouteStatus)
		if !ok {
			continue
		}

		spec := route.TypedSpec()
		if !isMainIPv4Default(spec) {
			continue
		}

		if !found || spec.Priority < bestPrio || (spec.Priority == bestPrio && spec.OutLinkName < best) {
			best, bestPrio, found = spec.OutLinkName, spec.Priority, true
		}
	}

	return best, found
}

// defaultRouteInterfaces returns the set of link names carrying a default
// route (IPv4 and/or IPv6).
func defaultRouteInterfaces(items []resource.Resource) map[string]bool {
	ifaces := make(map[string]bool)

	for _, item := range items {
		route, ok := item.(*network.RouteStatus)
		if !ok {
			continue
		}

		spec := route.TypedSpec()
		if spec.OutLinkName != "" && isDefaultRoute(spec.Destination) {
			ifaces[spec.OutLinkName] = true
		}
	}

	return ifaces
}

// isMainIPv4Default reports whether spec is an IPv4 default route in the main
// table; other tables hold policy routes, e.g. Cilium's.
func isMainIPv4Default(spec *network.RouteStatusSpec) bool {
	return spec.OutLinkName != "" && spec.Family == nethelpers.FamilyInet4 &&
		spec.Table == nethelpers.TableMain && isDefaultRoute(spec.Destination)
}

// isDefaultRoute reports whether dst is a default route's destination. Talos
// reports default routes with an empty destination (`dst: ""`, an invalid
// prefix) rather than 0.0.0.0/0; both are accepted.
func isDefaultRoute(dst netip.Prefix) bool {
	return !dst.IsValid() || dst.Bits() == 0
}

// defaultDHCPInterfaces returns the links Talos currently runs DHCPv4 on
// only because of its defaults, not because the machine config asks for it.
func (c *Client) defaultDHCPInterfaces(ctx context.Context) ([]string, error) {
	list, err := c.talos.State().List(ctx, resource.NewMetadata(
		network.NamespaceName, network.OperatorSpecType, "", resource.VersionUndefined,
	))
	if err != nil {
		return nil, fmt.Errorf("list network operators: %w", err)
	}

	return defaultDHCPInterfaces(list.Items), nil
}

// defaultDHCPInterfaces returns, sorted, the link names of DHCPv4 operators
// that come from Talos's default config layer.
func defaultDHCPInterfaces(items []resource.Resource) []string {
	var ifaces []string

	for _, item := range items {
		operator, ok := item.(*network.OperatorSpec)
		if !ok {
			continue
		}

		spec := operator.TypedSpec()
		if spec.Operator == network.OperatorDHCP4 && spec.ConfigLayer == network.ConfigDefault && spec.LinkName != "" {
			ifaces = append(ifaces, spec.LinkName)
		}
	}

	slices.Sort(ifaces)

	return slices.Compact(ifaces)
}

// applyPatch merges patchYAML into current, the node's machine config, and
// sends the result, the same way `talosctl patch mc` does: merge client-side,
// send the full result (the ApplyConfiguration RPC does not merge
// server-side). protected holds the default-route links that must not lose
// their addressing.
func (c *Client) applyPatch(ctx context.Context, current []byte, patchYAML string, protected map[string]bool) error {
	mergedBytes, err := mergePatch(current, patchYAML)
	if err != nil {
		return err
	}

	if configUnchanged(current, mergedBytes) {
		return nil
	}

	err = checkDefaultRouteLinksKept(current, mergedBytes, protected)
	if err != nil {
		return err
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

// mergePatch applies a strategic merge patch to a machine config.
func mergePatch(current []byte, patchYAML string) ([]byte, error) {
	patch, err := configpatcher.LoadPatch([]byte(patchYAML))
	if err != nil {
		return nil, fmt.Errorf("load patch: %w", err)
	}

	merged, err := configpatcher.Apply(configpatcher.WithBytes(current), []configpatcher.Patch{patch})
	if err != nil {
		return nil, fmt.Errorf("apply patch: %w", err)
	}

	mergedBytes, err := merged.Bytes()
	if err != nil {
		return nil, fmt.Errorf("render merged config: %w", err)
	}

	return mergedBytes, nil
}

// configUnchanged reports whether applying a patch would leave the machine
// config byte-for-byte as it already is. Skipping the ApplyConfiguration call
// then matters because callers reconcile periodically, unlike talosctl's
// one-off `patch mc`, which sends the RPC unconditionally.
func configUnchanged(current, merged []byte) bool {
	return bytes.Equal(bytes.TrimSpace(current), bytes.TrimSpace(merged))
}

// checkDefaultRouteLinksKept refuses a merged config that would switch off
// Talos's default DHCP while a protected link has no explicit addressing of
// its own (a DHCP document, or a link document with addresses).
func checkDefaultRouteLinksKept(current, merged []byte, protected map[string]bool) error {
	before, err := configloader.NewFromBytes(current)
	if err != nil {
		return fmt.Errorf("parse current config: %w", err)
	}

	after, err := configloader.NewFromBytes(merged)
	if err != nil {
		return fmt.Errorf("parse merged config: %w", err)
	}

	if !before.RunDefaultDHCPOperators() || after.RunDefaultDHCPOperators() {
		return nil
	}

	explicit := make(map[string]bool)

	for _, dhcp := range after.NetworkDHCPConfigs() {
		explicit[dhcp.Name()] = true
	}

	for _, link := range after.NetworkCommonLinkConfigs() {
		if len(link.Addresses()) > 0 {
			explicit[link.Name()] = true
		}
	}

	for iface := range protected {
		if !explicit[iface] {
			return fmt.Errorf("%w: %s", errDefaultDHCPDropped, iface)
		}
	}

	return nil
}

// currentConfig reads the node's active machine config as bytes, the same
// representation configpatcher.WithBytes expects.
func (c *Client) currentConfig(ctx context.Context) ([]byte, error) {
	res, err := c.talos.State().Get(ctx, resource.NewMetadata(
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
