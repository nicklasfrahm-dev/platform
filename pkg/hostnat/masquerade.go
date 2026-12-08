// Package hostnat keeps kubedhcp's source-NAT rules in an nftables table it
// owns on the node, one rule per subnet, so served subnets can reach the
// outside world through the node's default-route interface.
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

const (
	tableName = "kubedhcp"
	chainName = "postrouting"

	// ifNameSize is IFNAMSIZ: nftables compares interface names as
	// zero-padded buffers of this length.
	ifNameSize = 16

	ipv4SourceOffset = 12
	ipv4AddrLen      = 4
	ipv4Bits         = 32
)

var (
	errNotIPv4       = errors.New("masquerade supports IPv4 subnets only")
	errInterfaceName = errors.New("invalid interface name")
)

// Ensure makes the subnet identified by key masquerade out of outIface,
// replacing any older rule for key. A rule that already matches is left
// untouched, so calling this on every resync costs nothing.
func Ensure(key string, cidr netip.Prefix, outIface string) error {
	rule, err := masqueradeRule(key, cidr, outIface)
	if err != nil {
		return err
	}

	conn, err := nftables.New()
	if err != nil {
		return fmt.Errorf("open nftables: %w", err)
	}

	table, chain := declare(conn)

	err = conn.Flush()
	if err != nil {
		return fmt.Errorf("create table %s: %w", tableName, err)
	}

	rules, err := conn.GetRules(table, chain)
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}

	kept, err := pruneRules(conn, rules, key, comment(key, cidr, outIface))
	if err != nil {
		return err
	}

	if !kept {
		rule.Table, rule.Chain = table, chain
		conn.AddRule(rule)
	}

	err = conn.Flush()
	if err != nil {
		return fmt.Errorf("apply masquerade rule: %w", err)
	}

	return nil
}

// Remove deletes the masquerade rule for key, if any. It never creates the
// table, so nodes that never masquerade are left without one.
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

	table, chain := declare(conn)

	rules, err := conn.GetRules(table, chain)
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}

	for _, existing := range rules {
		got, ok := userdata.GetString(existing.UserData, userdata.TypeComment)
		if ok && ownedBy(got, key) {
			err = conn.DelRule(existing)
			if err != nil {
				return fmt.Errorf("delete rule: %w", err)
			}
		}
	}

	err = conn.Flush()
	if err != nil {
		return fmt.Errorf("remove masquerade rule: %w", err)
	}

	return nil
}

// pruneRules queues deletion of key's rules, except one whose comment is
// exactly want, and reports whether that one was found.
func pruneRules(conn *nftables.Conn, rules []*nftables.Rule, key, want string) (bool, error) {
	kept := false

	for _, existing := range rules {
		got, hasComment := userdata.GetString(existing.UserData, userdata.TypeComment)
		if !hasComment || !ownedBy(got, key) {
			continue
		}

		if got == want && !kept {
			kept = true

			continue
		}

		err := conn.DelRule(existing)
		if err != nil {
			return false, fmt.Errorf("delete stale rule: %w", err)
		}
	}

	return kept, nil
}

// declare queues creation of kubedhcp's table and NAT chain; both calls are
// no-ops when they already exist.
func declare(conn *nftables.Conn) (*nftables.Table, *nftables.Chain) {
	table := conn.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: tableName})
	accept := nftables.ChainPolicyAccept
	chain := conn.AddChain(&nftables.Chain{
		Name:     chainName,
		Table:    table,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookPostrouting,
		Priority: nftables.ChainPriorityNATSource,
		Policy:   &accept,
	})

	return table, chain
}

// masqueradeRule builds `ip saddr <cidr> oifname <outIface> counter
// masquerade`, tagged with a comment that records key and the rule's inputs.
func masqueradeRule(key string, cidr netip.Prefix, outIface string) (*nftables.Rule, error) {
	if !cidr.Addr().Is4() {
		return nil, fmt.Errorf("%w: %s", errNotIPv4, cidr)
	}

	if outIface == "" || len(outIface) >= ifNameSize || strings.ContainsAny(outIface, " /\x00") {
		return nil, fmt.Errorf("%w: %q", errInterfaceName, outIface)
	}

	cidr = cidr.Masked()

	return &nftables.Rule{
		Exprs: []expr.Any{
			&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifName(outIface)},
			&expr.Payload{
				DestRegister: 1,
				Base:         expr.PayloadBaseNetworkHeader,
				Offset:       ipv4SourceOffset,
				Len:          ipv4AddrLen,
			},
			&expr.Bitwise{
				SourceRegister: 1,
				DestRegister:   1,
				Len:            ipv4AddrLen,
				Mask:           net.CIDRMask(cidr.Bits(), ipv4Bits),
				Xor:            make([]byte, ipv4AddrLen),
			},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: cidr.Addr().AsSlice()},
			&expr.Counter{},
			&expr.Masq{},
		},
		UserData: userdata.AppendString(nil, userdata.TypeComment, comment(key, cidr, outIface)),
	}, nil
}

func comment(key string, cidr netip.Prefix, outIface string) string {
	return fmt.Sprintf("kubedhcp subnet=%s cidr=%s oif=%s", key, cidr.Masked(), outIface)
}

func ownedBy(ruleComment, key string) bool {
	return strings.HasPrefix(ruleComment, "kubedhcp subnet="+key+" ")
}

func ifName(name string) []byte {
	buf := make([]byte, ifNameSize)
	copy(buf, name)

	return buf
}
