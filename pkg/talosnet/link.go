package talosnet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/nethelpers"
	talosconfig "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
	"gopkg.in/yaml.v3"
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

// EnsureLinkAddress brings iface up carrying exactly addr, applied
// immediately through the Talos API. Interfaces that Talos currently runs
// default DHCP on, other than iface, get an explicit DHCPv4Config in the same
// patch: the LinkConfig alone would otherwise end their DHCP. Calling it again
// with the same arguments leaves the config byte-for-byte unchanged.
func (c *Client) EnsureLinkAddress(ctx context.Context, iface string, addr netip.Prefix) error {
	protected, err := c.defaultRouteInterfaces(ctx)
	if err != nil {
		return err
	}

	if protected[iface] {
		return fmt.Errorf("%w: %s", errManagementInterface, iface)
	}

	defaults, err := c.defaultDHCPInterfaces(ctx)
	if err != nil {
		return err
	}

	keep := slices.DeleteFunc(defaults, func(name string) bool { return name == iface })

	current, err := c.currentConfig(ctx)
	if err != nil {
		return err
	}

	existing, _, err := linkAddresses(current, iface)
	if err != nil {
		return err
	}

	patch, err := linkAddressPatch(iface, addr, existing, keep)
	if err != nil {
		return err
	}

	return c.applyPatch(ctx, current, patch, protected)
}

// RemoveLinkConfig deletes the LinkConfig document for iface, if any. Any
// DHCPv4Config documents EnsureLinkAddress added stay in place: they only make
// explicit what Talos did by default, and removing them would flip that
// default again.
func (c *Client) RemoveLinkConfig(ctx context.Context, iface string) error {
	protected, err := c.defaultRouteInterfaces(ctx)
	if err != nil {
		return err
	}

	if protected[iface] {
		return fmt.Errorf("%w: %s", errManagementInterface, iface)
	}

	current, err := c.currentConfig(ctx)
	if err != nil {
		return err
	}

	_, found, err := linkAddresses(current, iface)
	if err != nil || !found {
		return err
	}

	patch, err := linkDeletePatch(iface)
	if err != nil {
		return err
	}

	return c.applyPatch(ctx, current, patch, protected)
}

// linkAddresses returns the addresses of the LinkConfig document named iface
// in cfg, and whether such a document exists.
func linkAddresses(cfg []byte, iface string) ([]netip.Prefix, bool, error) {
	provider, err := configloader.NewFromBytes(cfg)
	if err != nil {
		return nil, false, fmt.Errorf("parse current config: %w", err)
	}

	for _, doc := range provider.Documents() {
		link, ok := doc.(config.NetworkCommonLinkConfig)
		if !ok || doc.Kind() != linkConfigKind || link.Name() != iface {
			continue
		}

		addrs := make([]netip.Prefix, 0, len(link.Addresses()))
		for _, a := range link.Addresses() {
			addrs = append(addrs, a.Address())
		}

		return addrs, true, nil
	}

	return nil, false, nil
}

// defaultRouteInterfaces returns the links currently carrying a default
// route, read fresh from the node rather than from a hardcoded name.
func (c *Client) defaultRouteInterfaces(ctx context.Context) (map[string]bool, error) {
	list, err := c.talos.COSI.List(ctx, resource.NewMetadata(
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
	list, err := c.talos.COSI.List(ctx, resource.NewMetadata(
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
	list, err := c.talos.COSI.List(ctx, resource.NewMetadata(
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

const (
	// configAPIVersion is the apiVersion of the named Talos config documents.
	configAPIVersion = "v1alpha1"

	linkConfigKind  = "LinkConfig"
	dhcpv4Kind      = "DHCPv4Config"
	deleteDirective = "delete"
)

// patchDocument is one named Talos config document in a strategic merge patch.
type patchDocument struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Name       string         `yaml:"name"`
	Up         bool           `yaml:"up,omitempty"`
	Addresses  []patchAddress `yaml:"addresses,omitempty"`
	Patch      string         `yaml:"$patch,omitempty"`
}

type patchAddress struct {
	Address string `yaml:"address"`
	Patch   string `yaml:"$patch,omitempty"`
}

// linkAddressPatch renders the LinkConfig for iface plus a DHCPv4Config for
// each link in keepDHCP. Talos's strategic merge appends to address lists, so
// the patch only adds addr when existing lacks it, and deletes every other
// existing address by key. Documents are marshaled rather than formatted so a
// name from a Subnet CR can never inject extra YAML.
func linkAddressPatch(iface string, addr netip.Prefix, existing []netip.Prefix, keepDHCP []string) (string, error) {
	var addresses []patchAddress

	if !slices.Contains(existing, addr) {
		addresses = append(addresses, patchAddress{Address: addr.String()})
	}

	stale := slices.DeleteFunc(slices.Clone(existing), func(p netip.Prefix) bool { return p == addr })
	slices.SortFunc(stale, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })

	for _, old := range slices.Compact(stale) {
		addresses = append(addresses, patchAddress{Address: old.String(), Patch: deleteDirective})
	}

	docs := make([]patchDocument, 0, 1+len(keepDHCP))
	docs = append(docs, patchDocument{
		APIVersion: configAPIVersion,
		Kind:       linkConfigKind,
		Name:       iface,
		Up:         true,
		Addresses:  addresses,
	})

	for _, name := range keepDHCP {
		docs = append(docs, patchDocument{APIVersion: configAPIVersion, Kind: dhcpv4Kind, Name: name})
	}

	return renderDocuments(docs)
}

// linkDeletePatch renders a patch that removes iface's LinkConfig document.
func linkDeletePatch(iface string) (string, error) {
	return renderDocuments([]patchDocument{
		{APIVersion: configAPIVersion, Kind: linkConfigKind, Name: iface, Patch: deleteDirective},
	})
}

func renderDocuments(docs []patchDocument) (string, error) {
	rendered := make([]string, 0, len(docs))

	for _, doc := range docs {
		out, err := yaml.Marshal(doc)
		if err != nil {
			return "", fmt.Errorf("render patch document: %w", err)
		}

		rendered = append(rendered, string(out))
	}

	return strings.Join(rendered, "---\n"), nil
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
