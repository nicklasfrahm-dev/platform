package talosnet_test

import (
	"net/netip"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/siderolabs/talos/pkg/machinery/nethelpers"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"

	"github.com/nicklasfrahm-dev/platform/pkg/talosnet"
)

// route builds a RouteStatus the way Talos reports it. An empty destination
// is a default route: Talos encodes those as `dst: ""`, an invalid prefix, not
// as 0.0.0.0/0 (confirmed on cph99).
func route(t *testing.T, outLink string, family nethelpers.Family, destination string) *network.RouteStatus {
	t.Helper()

	var prefix netip.Prefix

	if destination != "" {
		var err error

		prefix, err = netip.ParsePrefix(destination)
		if err != nil {
			t.Fatalf("parse prefix %q: %v", destination, err)
		}
	}

	routeStatus := network.NewRouteStatus(network.NamespaceName, outLink+"/"+destination)
	routeStatus.TypedSpec().OutLinkName = outLink
	routeStatus.TypedSpec().Family = family
	routeStatus.TypedSpec().Destination = prefix
	routeStatus.TypedSpec().Table = nethelpers.TableMain

	return routeStatus
}

func TestDefaultRouteInterfaces(t *testing.T) {
	t.Parallel()

	items := []resource.Resource{
		route(t, "end0", nethelpers.FamilyInet4, ""),
		route(t, "end0", nethelpers.FamilyInet6, ""),
		route(t, "enp1s0u3", nethelpers.FamilyInet4, "10.1.20.0/24"),
		route(t, "wg0", nethelpers.FamilyInet4, "0.0.0.0/0"),
	}

	got := talosnet.DefaultRouteInterfaces(items)

	if !got["end0"] {
		t.Error("expected end0 (Talos-style default routes with an empty destination) to be flagged")
	}

	if !got["wg0"] {
		t.Error("expected wg0 (an explicit 0.0.0.0/0 default route) to be flagged")
	}

	if got["enp1s0u3"] {
		t.Error("enp1s0u3 only carries a non-default route and must not be flagged")
	}

	if len(got) != 2 {
		t.Errorf("DefaultRouteInterfaces() = %v, want exactly 2 entries", got)
	}
}

func TestDefaultRouteInterfacesIgnoresNonRouteStatusResources(t *testing.T) {
	t.Parallel()

	got := talosnet.DefaultRouteInterfaces([]resource.Resource{nil})
	if len(got) != 0 {
		t.Errorf("expected no interfaces from non-RouteStatus input, got %v", got)
	}
}

func TestConfigUnchanged(t *testing.T) {
	t.Parallel()

	const sampleConfig = "a: 1\n"

	tests := []struct {
		name    string
		current string
		merged  string
		want    bool
	}{
		{name: "identical", current: sampleConfig, merged: sampleConfig, want: true},
		{name: "differs", current: sampleConfig, merged: "a: 2\n", want: false},
		{name: "ignores surrounding whitespace", current: sampleConfig, merged: "\n\n" + sampleConfig + "\n", want: true},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := talosnet.ConfigUnchanged([]byte(testCase.current), []byte(testCase.merged))
			if got != testCase.want {
				t.Errorf("ConfigUnchanged(%q, %q) = %v, want %v", testCase.current, testCase.merged, got, testCase.want)
			}
		})
	}
}

func TestDefaultRouteInterfaceV4(t *testing.T) {
	t.Parallel()

	backup := route(t, "wlan0", nethelpers.FamilyInet4, "")
	backup.TypedSpec().Priority = 2048

	// The exact record cph99 reported for zebra's default route.
	primary := route(t, "end0", nethelpers.FamilyInet4, "")
	primary.TypedSpec().Gateway = netip.MustParseAddr("10.0.20.254")
	primary.TypedSpec().Priority = 1024

	otherTable := route(t, "cilium_host", nethelpers.FamilyInet4, "")
	otherTable.TypedSpec().Table = nethelpers.RoutingTable(2004)

	items := []resource.Resource{
		route(t, "eth9", nethelpers.FamilyInet6, ""),
		route(t, "enp1s0u3", nethelpers.FamilyInet4, "10.1.20.0/24"),
		otherTable,
		backup,
		primary,
	}

	got, found := talosnet.DefaultRouteInterfaceV4(items)
	if !found || got != "end0" {
		t.Errorf("DefaultRouteInterfaceV4() = %q, %v; want end0 (lowest-metric IPv4 default in main)", got, found)
	}

	if _, found := talosnet.DefaultRouteInterfaceV4(items[:3]); found {
		t.Error("expected no result without an IPv4 default route in the main table")
	}
}
