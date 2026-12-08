package hostnat

import (
	"net/netip"

	"github.com/google/nftables"
)

var (
	ErrNotIPv4       = errNotIPv4
	ErrInterfaceName = errInterfaceName
)

// MasqueradeRule exposes masqueradeRule for testing.
func MasqueradeRule(key string, cidr netip.Prefix, outIface string) (*nftables.Rule, error) {
	return masqueradeRule(key, cidr, outIface)
}

// OwnedBy exposes ownedBy for testing.
func OwnedBy(ruleComment, key string) bool {
	return ownedBy(ruleComment, key)
}
