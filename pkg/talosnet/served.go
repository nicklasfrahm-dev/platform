package talosnet

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"gopkg.in/yaml.v3"
)

const (
	// configAPIVersion is the apiVersion of the named Talos config documents.
	configAPIVersion = "v1alpha1"

	linkConfigKind  = "LinkConfig"
	vlanConfigKind  = "VLANConfig"
	dhcpv4Kind      = "DHCPv4Config"
	deleteDirective = "delete"

	// maxLinkName is IFNAMSIZ minus the terminating NUL.
	maxLinkName = 15
	maxVLANID   = 4094
)

var errLinkName = errors.New("invalid link")

// Link is the interface a subnet is served on: untagged on a physical link,
// or tagged on a VLAN interface on top of it.
type Link struct {
	// Parent is the physical interface.
	Parent string
	// VLAN is the 802.1Q VLAN ID, or 0 for untagged.
	VLAN uint16
}

// Name is the interface's name on the node: the parent itself, or
// <parent>.<vlan> for a VLAN.
func (l Link) Name() string {
	if l.VLAN == 0 {
		return l.Parent
	}

	return l.Parent + "." + strconv.Itoa(int(l.VLAN))
}

func (l Link) validate() error {
	if l.Parent == "" || strings.ContainsAny(l.Parent, " ./\x00") {
		return fmt.Errorf("%w: interface %q", errLinkName, l.Parent)
	}

	if l.VLAN > maxVLANID {
		return fmt.Errorf("%w: VLAN %d is outside 1-%d", errLinkName, l.VLAN, maxVLANID)
	}

	if len(l.Name()) > maxLinkName {
		return fmt.Errorf("%w: %q is longer than %d characters", errLinkName, l.Name(), maxLinkName)
	}

	return nil
}

// EnsureLinkAddress brings link up carrying exactly addr, applied immediately
// through the Talos API. A VLAN link also gets its parent brought up.
// Interfaces Talos currently runs default DHCP on keep it through an explicit
// DHCPv4Config in the same patch, since the link document alone would end it;
// the served interface, and a VLAN's parent unless it carries the default
// route, are left without. Calling it again with the same arguments leaves
// the config byte-for-byte unchanged.
func (c *Client) EnsureLinkAddress(ctx context.Context, link Link, addr netip.Prefix) error {
	err := link.validate()
	if err != nil {
		return err
	}

	protected, err := c.defaultRouteInterfaces(ctx)
	if err != nil {
		return err
	}

	if protected[link.Name()] {
		return fmt.Errorf("%w: %s", errManagementInterface, link.Name())
	}

	defaults, err := c.defaultDHCPInterfaces(ctx)
	if err != nil {
		return err
	}

	current, err := c.currentConfig(ctx)
	if err != nil {
		return err
	}

	state, err := inspectLink(current, link)
	if err != nil {
		return err
	}

	patch, err := servePatch(link, addr, state, keepDHCP(defaults, link, protected))
	if err != nil {
		return err
	}

	return c.applyPatch(ctx, current, patch, protected)
}

// RemoveLinkAddress undoes EnsureLinkAddress: a VLAN interface is deleted,
// while an untagged interface only loses addr, so VLANs on the same parent
// keep it up. DHCPv4Config documents EnsureLinkAddress added stay in place:
// they only make explicit what Talos did by default, and removing them would
// flip that default again.
func (c *Client) RemoveLinkAddress(ctx context.Context, link Link, addr netip.Prefix) error {
	err := link.validate()
	if err != nil {
		return err
	}

	protected, err := c.defaultRouteInterfaces(ctx)
	if err != nil {
		return err
	}

	if protected[link.Name()] {
		return fmt.Errorf("%w: %s", errManagementInterface, link.Name())
	}

	current, err := c.currentConfig(ctx)
	if err != nil {
		return err
	}

	state, err := inspectLink(current, link)
	if err != nil {
		return err
	}

	patch, err := unservePatch(link, addr, state)
	if err != nil || patch == "" {
		return err
	}

	return c.applyPatch(ctx, current, patch, protected)
}

// keepDHCP picks the default-DHCP interfaces that must stay on DHCP: all but
// the served interface, and but a VLAN's parent unless it carries the
// default route (the node must never run a DHCP client on a link it serves).
func keepDHCP(defaults []string, link Link, protected map[string]bool) []string {
	return slices.DeleteFunc(slices.Clone(defaults), func(name string) bool {
		return name == link.Name() || (link.VLAN != 0 && name == link.Parent && !protected[name])
	})
}

// linkState is what the current config already holds for a served link.
type linkState struct {
	found bool
	addrs []netip.Prefix
	dhcp  bool
}

// inspectLink reads the link document for link (LinkConfig, or VLANConfig
// for a VLAN) from cfg, and whether a DHCPv4Config targets the same name.
func inspectLink(cfg []byte, link Link) (linkState, error) {
	provider, err := configloader.NewFromBytes(cfg)
	if err != nil {
		return linkState{}, fmt.Errorf("parse current config: %w", err)
	}

	var state linkState

	for _, doc := range provider.Documents() {
		named, ok := doc.(config.NamedDocument)
		if !ok || named.Name() != link.Name() {
			continue
		}

		if doc.Kind() == dhcpv4Kind {
			state.dhcp = true

			continue
		}

		common, isLink := doc.(config.NetworkCommonLinkConfig)
		if !isLink || doc.Kind() != linkKind(link) {
			continue
		}

		state.found = true
		for _, a := range common.Addresses() {
			state.addrs = append(state.addrs, a.Address())
		}
	}

	return state, nil
}

func linkKind(link Link) string {
	if link.VLAN == 0 {
		return linkConfigKind
	}

	return vlanConfigKind
}

// patchDocument is one named Talos config document in a strategic merge patch.
type patchDocument struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Name       string         `yaml:"name"`
	VLANID     uint16         `yaml:"vlanID,omitempty"` //nolint:tagliatelle // Talos's own key for VLANConfig
	Parent     string         `yaml:"parent,omitempty"`
	Up         bool           `yaml:"up,omitempty"`
	Addresses  []patchAddress `yaml:"addresses,omitempty"`
	Patch      string         `yaml:"$patch,omitempty"`
}

type patchAddress struct {
	Address string `yaml:"address"`
	Patch   string `yaml:"$patch,omitempty"`
}

// servePatch renders the link document for link carrying addr, the parent's
// LinkConfig for a VLAN, a delete for any DHCP client on the served
// interface, and a DHCPv4Config per name in keep. Documents are marshaled
// rather than formatted so a name from a Subnet CR can never inject YAML.
func servePatch(link Link, addr netip.Prefix, state linkState, keep []string) (string, error) {
	served := patchDocument{
		APIVersion: configAPIVersion,
		Kind:       linkKind(link),
		Name:       link.Name(),
		Up:         true,
		Addresses:  addressDiff(addr, state.addrs),
	}

	if link.VLAN != 0 {
		served.VLANID, served.Parent = link.VLAN, link.Parent
	}

	docs := []patchDocument{served}

	if link.VLAN != 0 {
		docs = append(docs, patchDocument{APIVersion: configAPIVersion, Kind: linkConfigKind, Name: link.Parent, Up: true})
	}

	if state.dhcp {
		docs = append(docs, patchDocument{
			APIVersion: configAPIVersion, Kind: dhcpv4Kind, Name: link.Name(), Patch: deleteDirective,
		})
	}

	for _, name := range keep {
		docs = append(docs, patchDocument{APIVersion: configAPIVersion, Kind: dhcpv4Kind, Name: name})
	}

	return renderDocuments(docs)
}

// unservePatch renders the removal of addr from link, or "" when there is
// nothing to remove.
func unservePatch(link Link, addr netip.Prefix, state linkState) (string, error) {
	if !state.found {
		return "", nil
	}

	if link.VLAN != 0 {
		return renderDocuments([]patchDocument{{
			APIVersion: configAPIVersion, Kind: vlanConfigKind, Name: link.Name(), Patch: deleteDirective,
		}})
	}

	if !slices.Contains(state.addrs, addr) {
		return "", nil
	}

	return renderDocuments([]patchDocument{{
		APIVersion: configAPIVersion,
		Kind:       linkConfigKind,
		Name:       link.Name(),
		Addresses:  []patchAddress{{Address: addr.String(), Patch: deleteDirective}},
	}})
}

// addressDiff turns existing into exactly addr. Talos's strategic merge
// appends to address lists, so addr is only added when missing, and every
// other address is deleted by key.
func addressDiff(addr netip.Prefix, existing []netip.Prefix) []patchAddress {
	var addresses []patchAddress

	if !slices.Contains(existing, addr) {
		addresses = append(addresses, patchAddress{Address: addr.String()})
	}

	stale := slices.DeleteFunc(slices.Clone(existing), func(p netip.Prefix) bool { return p == addr })
	slices.SortFunc(stale, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })

	for _, old := range slices.Compact(stale) {
		addresses = append(addresses, patchAddress{Address: old.String(), Patch: deleteDirective})
	}

	return addresses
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
