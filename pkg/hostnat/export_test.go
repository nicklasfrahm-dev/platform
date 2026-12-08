package hostnat

import (
	"net/netip"

	"github.com/google/nftables/expr"
)

var (
	ErrNotIPv4       = errNotIPv4
	ErrInterfaceName = errInterfaceName
	ErrUnknownMode   = errUnknownMode
)

// Rule is the exported view of a desiredRule for testing.
type Rule struct {
	Chain   string
	Comment string
	Exprs   []expr.Any
}

// DesiredRules exposes desiredRules for testing.
func DesiredRules(key string, cidr netip.Prefix, uplink string, mode Mode) ([]Rule, error) {
	rules, err := desiredRules(key, cidr, uplink, mode)

	out := make([]Rule, 0, len(rules))
	for _, rule := range rules {
		out = append(out, Rule{Chain: rule.chain, Comment: rule.comment, Exprs: rule.exprs})
	}

	return out, err
}

// OwnedBy exposes ownedBy for testing.
func OwnedBy(ruleComment, key string) bool {
	return ownedBy(ruleComment, key)
}
