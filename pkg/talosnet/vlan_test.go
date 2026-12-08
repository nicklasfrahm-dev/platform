package talosnet_test

import (
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"

	"github.com/nicklasfrahm-dev/platform/pkg/talosnet"
)

//nolint:gochecknoglobals // shared, read-only test fixtures
var (
	untagged = talosnet.Link{Parent: subnetLink}
	vlan120  = talosnet.Link{Parent: subnetLink, VLAN: 120}
	vlan130  = talosnet.Link{Parent: subnetLink, VLAN: 130}

	untaggedAddr = netip.MustParsePrefix("10.1.10.1/24")
	vlan120Addr  = netip.MustParsePrefix("10.1.20.1/24")
	vlan130Addr  = netip.MustParsePrefix("10.1.30.1/24")
)

// linkDoc is what a config holds for one link document.
type linkDoc struct {
	found  bool
	up     bool
	addrs  []netip.Prefix
	vlanID uint16
	parent string
}

func findLink(t *testing.T, cfg []byte, kind, name string) linkDoc {
	t.Helper()

	provider, err := configloader.NewFromBytes(cfg)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	for _, doc := range provider.Documents() {
		link, isLink := doc.(config.NetworkCommonLinkConfig)
		if !isLink || doc.Kind() != kind || link.Name() != name {
			continue
		}

		found := linkDoc{found: true, up: link.Up().ValueOr(false)}
		for _, a := range link.Addresses() {
			found.addrs = append(found.addrs, a.Address())
		}

		if vlan, isVLAN := doc.(config.NetworkVLANConfig); isVLAN {
			found.vlanID, found.parent = vlan.VLANID(), vlan.ParentLink()
		}

		return found
	}

	return linkDoc{}
}

func hasDHCP(t *testing.T, cfg []byte, name string) bool {
	t.Helper()

	provider, err := configloader.NewFromBytes(cfg)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	return slices.ContainsFunc(provider.NetworkDHCPConfigs(), func(d config.NetworkDHCPConfig) bool {
		return d.Name() == name
	})
}

// serve applies the patch EnsureLinkAddress would send to cfg, and checks
// that serving the same link again changes nothing.
func serve(t *testing.T, cfg []byte, link talosnet.Link, addr netip.Prefix, keep []string) []byte {
	t.Helper()

	merged := applyServe(t, cfg, link, addr, keep)

	if again := applyServe(t, merged, link, addr, keep); !talosnet.ConfigUnchanged(merged, again) {
		t.Errorf("serving %s twice changed the config, so every resync would re-apply it", link.Name())
	}

	return merged
}

func applyServe(t *testing.T, cfg []byte, link talosnet.Link, addr netip.Prefix, keep []string) []byte {
	t.Helper()

	patch, err := talosnet.ServePatch(cfg, link, addr, keep)
	if err != nil {
		t.Fatalf("ServePatch(%s): %v", link.Name(), err)
	}

	merged, err := talosnet.MergePatch(cfg, patch)
	if err != nil {
		t.Fatalf("MergePatch(%s): %v\n%s", link.Name(), err, patch)
	}

	return merged
}

func unserve(t *testing.T, cfg []byte, link talosnet.Link, addr netip.Prefix) []byte {
	t.Helper()

	patch, err := talosnet.UnservePatch(cfg, link, addr)
	if err != nil {
		t.Fatalf("UnservePatch(%s): %v", link.Name(), err)
	}

	if patch == "" {
		return cfg
	}

	merged, err := talosnet.MergePatch(cfg, patch)
	if err != nil {
		t.Fatalf("MergePatch(%s): %v\n%s", link.Name(), err, patch)
	}

	return merged
}

func TestServeVLAN(t *testing.T) {
	t.Parallel()

	cfg := serve(t, []byte(hostnameOnlyConfig), vlan120, vlan120Addr, []string{managementLink})

	vlan := findLink(t, cfg, "VLANConfig", "enp1s0u3.120")
	if !vlan.found || !vlan.up || vlan.vlanID != 120 || vlan.parent != subnetLink ||
		!slices.Equal(vlan.addrs, []netip.Prefix{vlan120Addr}) {
		t.Errorf("VLANConfig enp1s0u3.120 = %+v, want up, VLAN 120 on %s, carrying %s", vlan, subnetLink, vlan120Addr)
	}

	parent := findLink(t, cfg, "LinkConfig", subnetLink)
	if !parent.found || !parent.up || len(parent.addrs) != 0 {
		t.Errorf("parent LinkConfig = %+v, want up without addresses", parent)
	}

	if !hasDHCP(t, cfg, managementLink) {
		t.Error("the management link lost its DHCPv4Config")
	}
}

// trunk serves VLANs 120 and 130 and the untagged subnet on one interface.
func trunk(t *testing.T) []byte {
	t.Helper()

	cfg := serve(t, []byte(hostnameOnlyConfig), vlan120, vlan120Addr, nil)
	cfg = serve(t, cfg, vlan130, vlan130Addr, nil)

	return serve(t, cfg, untagged, untaggedAddr, nil)
}

func TestTrunk(t *testing.T) {
	t.Parallel()

	cfg := trunk(t)

	for _, want := range []struct {
		link talosnet.Link
		addr netip.Prefix
	}{{vlan120, vlan120Addr}, {vlan130, vlan130Addr}} {
		got := findLink(t, cfg, "VLANConfig", want.link.Name())
		if !got.found || !slices.Equal(got.addrs, []netip.Prefix{want.addr}) {
			t.Errorf("%s = %+v, want it to carry only %s", want.link.Name(), got, want.addr)
		}
	}

	parent := findLink(t, cfg, "LinkConfig", subnetLink)
	if !parent.up || !slices.Equal(parent.addrs, []netip.Prefix{untaggedAddr}) {
		t.Errorf("untagged %s = %+v, want up carrying only %s", subnetLink, parent, untaggedAddr)
	}
}

func TestTrunkRemoval(t *testing.T) {
	t.Parallel()

	cfg := unserve(t, trunk(t), untagged, untaggedAddr)

	parent := findLink(t, cfg, "LinkConfig", subnetLink)
	if !parent.found || !parent.up || len(parent.addrs) != 0 {
		t.Errorf("after removing the untagged subnet, parent = %+v, want still up so its VLANs stay up", parent)
	}

	cfg = unserve(t, cfg, vlan120, vlan120Addr)

	if findLink(t, cfg, "VLANConfig", "enp1s0u3.120").found {
		t.Error("enp1s0u3.120 should be gone")
	}

	if !findLink(t, cfg, "VLANConfig", "enp1s0u3.130").found {
		t.Error("removing VLAN 120 must leave VLAN 130 alone")
	}
}

func TestServeRemovesDHCPClientOnServedLink(t *testing.T) {
	t.Parallel()

	withClient := hostnameOnlyConfig + "---\napiVersion: v1alpha1\nkind: DHCPv4Config\nname: enp1s0u3\n"

	cfg := serve(t, []byte(withClient), untagged, untaggedAddr, nil)
	if hasDHCP(t, cfg, subnetLink) {
		t.Error("the node must not run a DHCP client on a link it serves")
	}
}

func TestKeepDHCP(t *testing.T) {
	t.Parallel()

	defaults := []string{managementLink, subnetLink}
	protected := map[string]bool{managementLink: true}

	tests := []struct {
		name string
		link talosnet.Link
		want []string
	}{
		{name: "untagged link drops its own DHCP", link: untagged, want: []string{managementLink}},
		{name: "VLAN drops its parent's DHCP", link: vlan120, want: []string{managementLink}},
		{
			name: "VLAN on the management link keeps its DHCP",
			link: talosnet.Link{Parent: managementLink, VLAN: 100},
			want: []string{managementLink, subnetLink},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := talosnet.KeepDHCP(defaults, testCase.link, protected)
			if !slices.Equal(got, testCase.want) {
				t.Errorf("KeepDHCP() = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestValidateLink(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		link    talosnet.Link
		wantErr error
	}{
		{name: "untagged", link: untagged},
		{name: "VLAN", link: talosnet.Link{Parent: subnetLink, VLAN: 4094}},
		{name: "VLAN ID too high", link: talosnet.Link{Parent: subnetLink, VLAN: 4095}, wantErr: talosnet.ErrLinkName},
		{name: "empty parent", link: talosnet.Link{VLAN: 10}, wantErr: talosnet.ErrLinkName},
		{name: "parent is already a VLAN", link: talosnet.Link{Parent: "eth0.5", VLAN: 10}, wantErr: talosnet.ErrLinkName},
		{
			name:    "name longer than IFNAMSIZ",
			link:    talosnet.Link{Parent: "enp0s20f0u10", VLAN: 4094},
			wantErr: talosnet.ErrLinkName,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := talosnet.ValidateLink(testCase.link)
			if !errors.Is(err, testCase.wantErr) {
				t.Errorf("ValidateLink(%+v) = %v, want %v", testCase.link, err, testCase.wantErr)
			}
		})
	}
}
