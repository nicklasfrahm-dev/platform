// Package hostnat keeps kubedhcp's uplink rules for each subnet in an
// nftables table it owns on the node: a masquerade rule, isolation drops, or
// nothing at all, depending on the subnet's uplink mode.
package hostnat

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
)

// Mode is how a subnet's traffic crosses the node's uplink.
type Mode string

const (
	// ModeMasquerade source-NATs the subnet behind the node's address.
	ModeMasquerade Mode = "Masquerade"
	// ModeRouted forwards the subnet unchanged; kubedhcp installs no rules.
	ModeRouted Mode = "Routed"
	// ModeIsolated drops traffic between the subnet and the uplink.
	ModeIsolated Mode = "Isolated"
)

const (
	tableName   = "kubedhcp"
	natChain    = "postrouting"
	filterChain = "forward"

	// ifNameSize is IFNAMSIZ: nftables compares interface names as
	// zero-padded buffers of this length.
	ifNameSize = 16

	ipv4SourceOffset = 12
	ipv4DestOffset   = 16
	ipv4AddrLen      = 4
	ipv4Bits         = 32
)

var (
	errNotIPv4       = errors.New("uplink rules support IPv4 subnets only")
	errInterfaceName = errors.New("invalid interface name")
	errUnknownMode   = errors.New("unknown uplink mode")
)

// desiredRule is one rule kubedhcp wants for a subnet, and the chain it
// belongs in. Its comment records everything that defines it, so an
// existing rule with the same comment is already correct.
type desiredRule struct {
	chain   string
	comment string
	exprs   []expr.Any
}

// Sync makes the node's rules for the subnet identified by key match mode,
// with uplink as the node's default-route interface. Rules that already
// match are left untouched, so calling this on every resync costs nothing.
func Sync(key string, cidr netip.Prefix, uplink string, mode Mode) error {
	want, err := desiredRules(key, cidr, uplink, mode)
	if err != nil {
		return err
	}

	if len(want) == 0 {
		return Remove(key)
	}

	conn, err := nftables.New()
	if err != nil {
		return fmt.Errorf("open nftables: %w", err)
	}

	table, chains := declare(conn)

	err = conn.Flush()
	if err != nil {
		return fmt.Errorf("create table %s: %w", tableName, err)
	}

	for name, chain := range chains {
		err = syncChain(conn, table, chain, key, rulesFor(want, name))
		if err != nil {
			return err
		}
	}

	err = conn.Flush()
	if err != nil {
		return fmt.Errorf("apply uplink rules: %w", err)
	}

	return nil
}

// Remove deletes every rule kubedhcp owns for key. It never creates the
// table, so nodes that never needed rules are left without one.
func Remove(key string) error {
	conn, err := nftables.New()
	if err != nil {
		return fmt.Errorf("open nftables: %w", err)
	}

	tables, err := conn.ListTablesOfFamily(nftables.TableFamilyIPv4)
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}

	if !slices.ContainsFunc(tables, func(t *nftables.Table) bool { return t.Name == tableName }) {
		return nil
	}

	table, chains := declare(conn)

	for _, chain := range chains {
		err = syncChain(conn, table, chain, key, nil)
		if err != nil {
			return err
		}
	}

	err = conn.Flush()
	if err != nil {
		return fmt.Errorf("remove uplink rules: %w", err)
	}

	return nil
}

// syncChain queues changes making key's rules in chain exactly want.
func syncChain(
	conn *nftables.Conn, table *nftables.Table, chain *nftables.Chain, key string, want []desiredRule,
) error {
	existing, err := conn.GetRules(table, chain)
	if err != nil {
		return fmt.Errorf("list %s rules: %w", chain.Name, err)
	}

	missing := make(map[string]desiredRule, len(want))
	for _, rule := range want {
		missing[rule.comment] = rule
	}

	for _, rule := range existing {
		got, hasComment := userdata.GetString(rule.UserData, userdata.TypeComment)
		if !hasComment || !ownedBy(got, key) {
			continue
		}

		if _, wanted := missing[got]; wanted {
			delete(missing, got)

			continue
		}

		err = conn.DelRule(rule)
		if err != nil {
			return fmt.Errorf("delete stale %s rule: %w", chain.Name, err)
		}
	}

	for _, rule := range want {
		if _, stillMissing := missing[rule.comment]; !stillMissing {
			continue
		}

		conn.AddRule(&nftables.Rule{
			Table:    table,
			Chain:    chain,
			Exprs:    rule.exprs,
			UserData: userdata.AppendString(nil, userdata.TypeComment, rule.comment),
		})
	}

	return nil
}

// declare queues creation of kubedhcp's table with its NAT and filter
// chains; the calls are no-ops when they already exist.
func declare(conn *nftables.Conn) (*nftables.Table, map[string]*nftables.Chain) {
	table := conn.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: tableName})
	accept := nftables.ChainPolicyAccept

	return table, map[string]*nftables.Chain{
		natChain: conn.AddChain(&nftables.Chain{
			Name:     natChain,
			Table:    table,
			Type:     nftables.ChainTypeNAT,
			Hooknum:  nftables.ChainHookPostrouting,
			Priority: nftables.ChainPriorityNATSource,
			Policy:   &accept,
		}),
		filterChain: conn.AddChain(&nftables.Chain{
			Name:     filterChain,
			Table:    table,
			Type:     nftables.ChainTypeFilter,
			Hooknum:  nftables.ChainHookForward,
			Priority: nftables.ChainPriorityFilter,
			Policy:   &accept,
		}),
	}
}

// desiredRules returns the rules mode calls for:
//   - Masquerade: `ip saddr <cidr> oifname <uplink> counter masquerade`
//   - Isolated: `ip saddr <cidr> oifname <uplink> counter drop` and
//     `ip daddr <cidr> iifname <uplink> counter drop`
//   - Routed: none.
func desiredRules(key string, cidr netip.Prefix, uplink string, mode Mode) ([]desiredRule, error) {
	if mode == ModeRouted {
		return nil, nil
	}

	if mode != ModeMasquerade && mode != ModeIsolated {
		return nil, fmt.Errorf("%w: %q", errUnknownMode, mode)
	}

	if !cidr.Addr().Is4() {
		return nil, fmt.Errorf("%w: %s", errNotIPv4, cidr)
	}

	if uplink == "" || len(uplink) >= ifNameSize || strings.ContainsAny(uplink, " /\x00") {
		return nil, fmt.Errorf("%w: %q", errInterfaceName, uplink)
	}

	cidr = cidr.Masked()
	outbound := matchSubnet(cidr, ipv4SourceOffset, expr.MetaKeyOIFNAME, uplink)

	if mode == ModeMasquerade {
		return []desiredRule{{
			chain:   natChain,
			comment: comment(key, "masquerade", cidr, uplink),
			exprs:   append(outbound, &expr.Counter{}, &expr.Masq{}),
		}}, nil
	}

	inbound := matchSubnet(cidr, ipv4DestOffset, expr.MetaKeyIIFNAME, uplink)
	drop := &expr.Verdict{Kind: expr.VerdictDrop}

	return []desiredRule{
		{
			chain:   filterChain,
			comment: comment(key, "isolate-out", cidr, uplink),
			exprs:   append(outbound, &expr.Counter{}, drop),
		},
		{
			chain:   filterChain,
			comment: comment(key, "isolate-in", cidr, uplink),
			exprs:   append(inbound, &expr.Counter{}, drop),
		},
	}, nil
}

// matchSubnet matches packets whose IPv4 address at offset (source or
// destination) lies in cidr and whose interface (by ifKey, in or out) is
// iface.
func matchSubnet(cidr netip.Prefix, offset uint32, ifKey expr.MetaKey, iface string) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: ifKey, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifName(iface)},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: offset, Len: ipv4AddrLen},
		&expr.Bitwise{
			SourceRegister: 1,
			DestRegister:   1,
			Len:            ipv4AddrLen,
			Mask:           net.CIDRMask(cidr.Bits(), ipv4Bits),
			Xor:            make([]byte, ipv4AddrLen),
		},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: cidr.Addr().AsSlice()},
	}
}

func rulesFor(rules []desiredRule, chain string) []desiredRule {
	var out []desiredRule

	for _, rule := range rules {
		if rule.chain == chain {
			out = append(out, rule)
		}
	}

	return out
}

func comment(key, role string, cidr netip.Prefix, uplink string) string {
	return fmt.Sprintf("kubedhcp subnet=%s role=%s cidr=%s uplink=%s", key, role, cidr.Masked(), uplink)
}

func ownedBy(ruleComment, key string) bool {
	return strings.HasPrefix(ruleComment, "kubedhcp subnet="+key+" ")
}

func ifName(name string) []byte {
	buf := make([]byte, ifNameSize)
	copy(buf, name)

	return buf
}
