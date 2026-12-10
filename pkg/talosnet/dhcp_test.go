package talosnet_test

import (
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"

	"github.com/nicklasfrahm-dev/platform/pkg/talosnet"
)

const (
	hostnameOnlyConfig = "apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: zebra\n"
	managementLink     = "end0"
	subnetLink         = "enp1s0u3"
)

//nolint:gochecknoglobals // shared, read-only test fixture
var subnetAddress = netip.MustParsePrefix("10.1.20.1/24")

func operatorSpec(resourceID, link string, kind network.Operator, layer network.ConfigLayer) *network.OperatorSpec {
	spec := network.NewOperatorSpec(network.NamespaceName, resourceID)
	spec.TypedSpec().Operator = kind
	spec.TypedSpec().LinkName = link
	spec.TypedSpec().ConfigLayer = layer

	return spec
}

func TestDefaultDHCPInterfaces(t *testing.T) {
	t.Parallel()

	items := []resource.Resource{
		operatorSpec("dhcp4/enp1s0u3", subnetLink, network.OperatorDHCP4, network.ConfigDefault),
		operatorSpec("dhcp4/end0", managementLink, network.OperatorDHCP4, network.ConfigDefault),
		operatorSpec("dhcp4/eth9", "eth9", network.OperatorDHCP4, network.ConfigMachineConfiguration),
		operatorSpec("dhcp6/end0", managementLink, network.OperatorDHCP6, network.ConfigDefault),
		nil,
	}

	got := talosnet.DefaultDHCPInterfaces(items)
	want := []string{managementLink, subnetLink}

	if !slices.Equal(got, want) {
		t.Errorf("DefaultDHCPInterfaces() = %v, want %v", got, want)
	}
}

func TestServePatch(t *testing.T) {
	t.Parallel()

	patch, err := talosnet.ServePatch(
		[]byte(hostnameOnlyConfig), talosnet.Link{Parent: subnetLink}, subnetAddress, []string{managementLink},
	)
	if err != nil {
		t.Fatalf("ServePatch: %v", err)
	}

	cfg, err := configloader.NewFromBytes([]byte(patch))
	if err != nil {
		t.Fatalf("load rendered patch: %v\n%s", err, patch)
	}

	links := cfg.NetworkCommonLinkConfigs()
	if len(links) != 1 || links[0].Name() != subnetLink {
		t.Fatalf("link documents = %v, want exactly one named %s", links, subnetLink)
	}

	addrs := links[0].Addresses()
	if len(addrs) != 1 || addrs[0].Address() != subnetAddress {
		t.Errorf("link addresses = %v, want [%s]", addrs, subnetAddress)
	}

	dhcp := cfg.NetworkDHCPConfigs()
	if len(dhcp) != 1 || dhcp[0].Name() != managementLink {
		t.Errorf("DHCP documents = %v, want exactly one named %s", dhcp, managementLink)
	}
}

func TestServePatchQuotesInterfaceNames(t *testing.T) {
	t.Parallel()

	hostile := "eth0\n---\napiVersion: v1alpha1\nkind: DHCPv4Config\nname: injected"

	patch, err := talosnet.ServePatch([]byte(hostnameOnlyConfig), talosnet.Link{Parent: hostile}, subnetAddress, nil)
	if err != nil {
		t.Fatalf("ServePatch: %v", err)
	}

	cfg, err := configloader.NewFromBytes([]byte(patch))
	if err != nil {
		t.Fatalf("load rendered patch: %v\n%s", err, patch)
	}

	if dhcp := cfg.NetworkDHCPConfigs(); len(dhcp) != 0 {
		t.Errorf("a crafted interface name injected %d DHCP documents", len(dhcp))
	}

	links := cfg.NetworkCommonLinkConfigs()
	if len(links) != 1 || links[0].Name() != hostile {
		t.Errorf("link documents = %v, want exactly one carrying the literal name", links)
	}
}

func mergedWithLink(t *testing.T, current string, keepDHCP []string) []byte {
	t.Helper()

	patchYAML, err := talosnet.ServePatch([]byte(current), talosnet.Link{Parent: subnetLink}, subnetAddress, keepDHCP)
	if err != nil {
		t.Fatalf("ServePatch: %v", err)
	}

	patch, err := configpatcher.LoadPatch([]byte(patchYAML))
	if err != nil {
		t.Fatalf("load patch: %v", err)
	}

	merged, err := configpatcher.Apply(configpatcher.WithBytes([]byte(current)), []configpatcher.Patch{patch})
	if err != nil {
		t.Fatalf("apply patch: %v", err)
	}

	out, err := merged.Bytes()
	if err != nil {
		t.Fatalf("render merged config: %v", err)
	}

	return out
}

func TestCheckDefaultRouteLinksKept(t *testing.T) {
	t.Parallel()

	explicitManagement := hostnameOnlyConfig + "---\napiVersion: v1alpha1\nkind: DHCPv4Config\nname: end0\n"

	tests := []struct {
		name      string
		current   string
		keepDHCP  []string
		protected map[string]bool
		wantErr   error
	}{
		{
			name:      "link alone would end default DHCP on the management link",
			current:   hostnameOnlyConfig,
			protected: map[string]bool{managementLink: true},
			wantErr:   talosnet.ErrDefaultDHCPDropped,
		},
		{
			name:      "management link kept with an explicit DHCPv4Config",
			current:   hostnameOnlyConfig,
			keepDHCP:  []string{managementLink},
			protected: map[string]bool{managementLink: true},
		},
		{
			name:      "default DHCP was already off before the patch",
			current:   explicitManagement,
			protected: map[string]bool{managementLink: true},
		},
		{
			name:      "no default route to protect",
			current:   hostnameOnlyConfig,
			protected: map[string]bool{},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			merged := mergedWithLink(t, testCase.current, testCase.keepDHCP)

			err := talosnet.CheckDefaultRouteLinksKept([]byte(testCase.current), merged, testCase.protected)
			if !errors.Is(err, testCase.wantErr) {
				t.Errorf("CheckDefaultRouteLinksKept() error = %v, want %v", err, testCase.wantErr)
			}
		})
	}
}
