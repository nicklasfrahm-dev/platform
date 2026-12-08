package hostnat_test

import (
	"bytes"
	"errors"
	"net/netip"
	"testing"

	"github.com/google/nftables/expr"

	"github.com/nicklasfrahm-dev/platform/pkg/hostnat"
)

const (
	testKey    = "kubedhcp/vlan0120"
	testCIDR   = "10.1.20.0/24"
	testUplink = "end0"
)

func paddedName(name string) []byte {
	return append([]byte(name), make([]byte, 16-len(name))...)
}

// checkMatch asserts a rule's leading match: interface key and name, then the
// masked network at offset.
func checkMatch(t *testing.T, rule hostnat.Rule, ifKey expr.MetaKey, offset uint32) {
	t.Helper()

	meta, isMeta := rule.Exprs[0].(*expr.Meta)
	if !isMeta || meta.Key != ifKey {
		t.Errorf("%s: interface key = %+v, want %v", rule.Comment, rule.Exprs[0], ifKey)
	}

	name, isCmp := rule.Exprs[1].(*expr.Cmp)
	if !isCmp || !bytes.Equal(name.Data, paddedName(testUplink)) {
		t.Errorf("%s: interface match = %+v, want %s zero-padded to 16 bytes", rule.Comment, rule.Exprs[1], testUplink)
	}

	payload, isPayload := rule.Exprs[2].(*expr.Payload)
	if !isPayload || payload.Offset != offset {
		t.Errorf("%s: address offset = %+v, want %d", rule.Comment, rule.Exprs[2], offset)
	}

	network, isCmp := rule.Exprs[4].(*expr.Cmp)
	if !isCmp || !bytes.Equal(network.Data, []byte{10, 1, 20, 0}) {
		t.Errorf("%s: network match = %+v, want the masked network 10.1.20.0", rule.Comment, rule.Exprs[4])
	}
}

func TestDesiredRulesMasquerade(t *testing.T) {
	t.Parallel()

	rules, err := hostnat.DesiredRules(testKey, netip.MustParsePrefix("10.1.20.77/24"), testUplink, hostnat.ModeMasquerade)
	if err != nil || len(rules) != 1 {
		t.Fatalf("DesiredRules() = %d rules, %v; want 1 rule", len(rules), err)
	}

	rule := rules[0]
	want := "kubedhcp subnet=kubedhcp/vlan0120 role=masquerade cidr=10.1.20.0/24 uplink=end0"

	if rule.Chain != "postrouting" || rule.Comment != want {
		t.Errorf("rule = %s %q, want postrouting %q", rule.Chain, rule.Comment, want)
	}

	checkMatch(t, rule, expr.MetaKeyOIFNAME, 12)

	if _, isMasq := rule.Exprs[len(rule.Exprs)-1].(*expr.Masq); !isMasq {
		t.Errorf("verdict = %T, want *expr.Masq", rule.Exprs[len(rule.Exprs)-1])
	}
}

func TestDesiredRulesIsolated(t *testing.T) {
	t.Parallel()

	rules, err := hostnat.DesiredRules(testKey, netip.MustParsePrefix(testCIDR), testUplink, hostnat.ModeIsolated)
	if err != nil || len(rules) != 2 {
		t.Fatalf("DesiredRules() = %d rules, %v; want 2 rules", len(rules), err)
	}

	checkMatch(t, rules[0], expr.MetaKeyOIFNAME, 12)
	checkMatch(t, rules[1], expr.MetaKeyIIFNAME, 16)

	for _, rule := range rules {
		verdict, isVerdict := rule.Exprs[len(rule.Exprs)-1].(*expr.Verdict)
		if rule.Chain != "forward" || !isVerdict || verdict.Kind != expr.VerdictDrop {
			t.Errorf("%s: chain %s, verdict %+v; want a drop in forward",
				rule.Comment, rule.Chain, rule.Exprs[len(rule.Exprs)-1])
		}
	}

	if rules[0].Comment == rules[1].Comment {
		t.Error("the two isolation rules must have distinct comments, or a resync would delete one of them")
	}
}

func TestDesiredRulesRouted(t *testing.T) {
	t.Parallel()

	rules, err := hostnat.DesiredRules(testKey, netip.MustParsePrefix(testCIDR), "", hostnat.ModeRouted)
	if err != nil || len(rules) != 0 {
		t.Errorf("DesiredRules() = %d rules, %v; want none (Routed needs no uplink)", len(rules), err)
	}
}

func TestDesiredRulesRejectsBadInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cidr    string
		uplink  string
		mode    hostnat.Mode
		wantErr error
	}{
		{name: "unknown mode", cidr: testCIDR, uplink: testUplink, mode: "Bridged", wantErr: hostnat.ErrUnknownMode},
		{
			name: "IPv6 subnet", cidr: "fd00::/64", uplink: testUplink,
			mode: hostnat.ModeMasquerade, wantErr: hostnat.ErrNotIPv4,
		},
		{name: "empty uplink", cidr: testCIDR, uplink: "", mode: hostnat.ModeIsolated, wantErr: hostnat.ErrInterfaceName},
		{
			name: "uplink too long", cidr: testCIDR, uplink: "abcdefghijklmnop",
			mode: hostnat.ModeMasquerade, wantErr: hostnat.ErrInterfaceName,
		},
		{
			name: "uplink with a space", cidr: testCIDR, uplink: "end0 x",
			mode: hostnat.ModeMasquerade, wantErr: hostnat.ErrInterfaceName,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := hostnat.DesiredRules(testKey, netip.MustParsePrefix(testCase.cidr), testCase.uplink, testCase.mode)
			if !errors.Is(err, testCase.wantErr) {
				t.Errorf("error = %v, want %v", err, testCase.wantErr)
			}
		})
	}
}

func TestOwnedBy(t *testing.T) {
	t.Parallel()

	ruleComment := "kubedhcp subnet=kubedhcp/vlan0120 role=masquerade cidr=10.1.20.0/24 uplink=end0"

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
