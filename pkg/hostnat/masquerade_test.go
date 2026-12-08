package hostnat_test

import (
	"bytes"
	"errors"
	"net/netip"
	"testing"

	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"

	"github.com/nicklasfrahm-dev/platform/pkg/hostnat"
)

const (
	testKey  = "kubedhcp/vlan0120"
	testCIDR = "10.1.20.0/24"
)

func TestMasqueradeRule(t *testing.T) {
	t.Parallel()

	rule, err := hostnat.MasqueradeRule(testKey, netip.MustParsePrefix("10.1.20.77/24"), "end0")
	if err != nil {
		t.Fatalf("MasqueradeRule: %v", err)
	}

	got, hasComment := userdata.GetString(rule.UserData, userdata.TypeComment)
	want := "kubedhcp subnet=kubedhcp/vlan0120 cidr=10.1.20.0/24 oif=end0"

	if !hasComment || got != want {
		t.Errorf("comment = %q, want %q", got, want)
	}

	oif, isCmp := rule.Exprs[1].(*expr.Cmp)
	if !isCmp || !bytes.Equal(oif.Data, append([]byte("end0"), make([]byte, 12)...)) {
		t.Errorf("oifname match = %+v, want end0 zero-padded to 16 bytes", rule.Exprs[1])
	}

	saddr, isCmp := rule.Exprs[4].(*expr.Cmp)
	if !isCmp || !bytes.Equal(saddr.Data, []byte{10, 1, 20, 0}) {
		t.Errorf("saddr match = %+v, want the masked network 10.1.20.0", rule.Exprs[4])
	}

	if _, ok := rule.Exprs[len(rule.Exprs)-1].(*expr.Masq); !ok {
		t.Errorf("last expression = %T, want *expr.Masq", rule.Exprs[len(rule.Exprs)-1])
	}
}

func TestMasqueradeRuleRejectsBadInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cidr    string
		iface   string
		wantErr error
	}{
		{name: "IPv6 subnet", cidr: "fd00::/64", iface: "end0", wantErr: hostnat.ErrNotIPv4},
		{name: "empty interface", cidr: testCIDR, iface: "", wantErr: hostnat.ErrInterfaceName},
		{name: "interface name too long", cidr: testCIDR, iface: "abcdefghijklmnop", wantErr: hostnat.ErrInterfaceName},
		{name: "interface name with a space", cidr: testCIDR, iface: "end0 x", wantErr: hostnat.ErrInterfaceName},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := hostnat.MasqueradeRule(testKey, netip.MustParsePrefix(testCase.cidr), testCase.iface)
			if !errors.Is(err, testCase.wantErr) {
				t.Errorf("error = %v, want %v", err, testCase.wantErr)
			}
		})
	}
}

func TestOwnedBy(t *testing.T) {
	t.Parallel()

	ruleComment := "kubedhcp subnet=kubedhcp/vlan0120 cidr=10.1.20.0/24 oif=end0"

	if !hostnat.OwnedBy(ruleComment, testKey) {
		t.Error("rule should belong to its own subnet")
	}

	if hostnat.OwnedBy(ruleComment, "kubedhcp/vlan012") {
		t.Error("a key that is only a prefix of another subnet's must not claim its rule")
	}

	if hostnat.OwnedBy("some other comment", testKey) {
		t.Error("rules without kubedhcp's comment must never be claimed")
	}
}
