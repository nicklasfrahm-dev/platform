package talosnet_test

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/talosnet"
)

// ensure mirrors EnsureLinkAddress's config handling against a local config
// instead of a node: read the link's addresses, build the patch, merge it.
func ensure(t *testing.T, current []byte, addr netip.Prefix, keepDHCP []string) []byte {
	t.Helper()

	existing, _, err := talosnet.LinkAddresses(current, subnetLink)
	if err != nil {
		t.Fatalf("LinkAddresses: %v", err)
	}

	patch, err := talosnet.LinkAddressPatch(subnetLink, addr, existing, keepDHCP)
	if err != nil {
		t.Fatalf("LinkAddressPatch: %v", err)
	}

	merged, err := talosnet.MergePatch(current, patch)
	if err != nil {
		t.Fatalf("MergePatch: %v\n%s", err, patch)
	}

	return merged
}

func addressesOf(t *testing.T, cfg []byte) []netip.Prefix {
	t.Helper()

	addrs, found, err := talosnet.LinkAddresses(cfg, subnetLink)
	if err != nil || !found {
		t.Fatalf("LinkAddresses: found = %v, err = %v", found, err)
	}

	return addrs
}

func TestEnsureIsIdempotent(t *testing.T) {
	t.Parallel()

	first := ensure(t, []byte(hostnameOnlyConfig), subnetAddress, []string{managementLink})
	second := ensure(t, first, subnetAddress, nil)

	if !talosnet.ConfigUnchanged(first, second) {
		t.Errorf("a second ensure changed the config, so every resync would re-apply it:\n%s", second)
	}

	if got := addressesOf(t, second); !slices.Equal(got, []netip.Prefix{subnetAddress}) {
		t.Errorf("addresses = %v, want exactly [%s]", got, subnetAddress)
	}
}

func TestEnsureReplacesChangedAddress(t *testing.T) {
	t.Parallel()

	first := ensure(t, []byte(hostnameOnlyConfig), subnetAddress, nil)
	moved := netip.MustParsePrefix("10.1.30.1/24")
	second := ensure(t, first, moved, nil)

	if got := addressesOf(t, second); !slices.Equal(got, []netip.Prefix{moved}) {
		t.Errorf("addresses = %v, want exactly [%s]", got, moved)
	}
}

func TestEnsureCollapsesDuplicateAddresses(t *testing.T) {
	t.Parallel()

	duplicated := hostnameOnlyConfig + "---\napiVersion: v1alpha1\nkind: LinkConfig\nname: enp1s0u3\nup: true\n" +
		"addresses:\n    - address: 10.1.20.1/24\n    - address: 10.1.20.1/24\n    - address: 10.9.9.1/24\n"

	got := addressesOf(t, ensure(t, []byte(duplicated), subnetAddress, nil))
	if slices.Contains(got, netip.MustParsePrefix("10.9.9.1/24")) {
		t.Errorf("stale address survived: %v", got)
	}
}

func TestLinkAddressesNotFound(t *testing.T) {
	t.Parallel()

	addrs, found, err := talosnet.LinkAddresses([]byte(hostnameOnlyConfig), subnetLink)
	if err != nil || found || len(addrs) != 0 {
		t.Errorf("LinkAddresses() = %v, %v, %v; want nil, false, nil", addrs, found, err)
	}
}
