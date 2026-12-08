package talosnet_test

import (
	"net/netip"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"

	"github.com/nicklasfrahm-dev/platform/pkg/talosnet"
)

func route(t *testing.T, resourceID, outLink, destination string) *network.RouteStatus {
	t.Helper()

	prefix, err := netip.ParsePrefix(destination)
	if err != nil {
		t.Fatalf("parse prefix %q: %v", destination, err)
	}

	routeStatus := network.NewRouteStatus(network.NamespaceName, resourceID)
	routeStatus.TypedSpec().OutLinkName = outLink
	routeStatus.TypedSpec().Destination = prefix

	return routeStatus
}

func TestDefaultRouteInterfaces(t *testing.T) {
	t.Parallel()

	items := []resource.Resource{
		route(t, "v4-default", "end0", "0.0.0.0/0"),
		route(t, "v6-default", "end0", "::/0"),
		route(t, "v4-subnet", "enp1s0u3", "10.1.20.0/24"),
		route(t, "v4-other-default", "enp1s0u3-vip", "0.0.0.0/0"),
	}

	got := talosnet.DefaultRouteInterfaces(items)

	if !got["end0"] {
		t.Error("expected end0 (carries both default routes) to be flagged")
	}

	if !got["enp1s0u3-vip"] {
		t.Error("expected enp1s0u3-vip (carries a default route) to be flagged")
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

	backup := route(t, "v4-backup", "wlan0", "0.0.0.0/0")
	backup.TypedSpec().Priority = 2048

	primary := route(t, "v4-primary", "end0", "0.0.0.0/0")
	primary.TypedSpec().Priority = 1024

	items := []resource.Resource{
		route(t, "v6-default", "eth9", "::/0"),
		route(t, "v4-subnet", "enp1s0u3", "10.1.20.0/24"),
		backup,
		primary,
	}

	got, ok := talosnet.DefaultRouteInterfaceV4(items)
	if !ok || got != "end0" {
		t.Errorf("DefaultRouteInterfaceV4() = %q, %v; want end0 (lowest-metric IPv4 default)", got, ok)
	}

	if _, ok := talosnet.DefaultRouteInterfaceV4(items[:2]); ok {
		t.Error("expected no result without an IPv4 default route")
	}
}
