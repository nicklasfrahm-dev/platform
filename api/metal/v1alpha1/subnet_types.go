package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// SubnetSpec defines a VLAN's DHCP pool, replacing one isc-dhcp-server
// `subnet { }` block.
type SubnetSpec struct {
	// CIDR is the subnet's network range, e.g. "10.0.11.0/24".
	CIDR string `json:"cidr"`

	// PoolStart is the first address kraut may lease out.
	PoolStart string `json:"poolStart"`

	// PoolEnd is the last address kraut may lease out.
	PoolEnd string `json:"poolEnd"`

	// Router is the default gateway advertised to clients on this subnet.
	Router string `json:"router"`

	// Interface is the host network interface kraut listens on to serve
	// this subnet, e.g. "eth1". Leaving it empty means this Subnet is
	// declared but not yet served: nothing binds to a live interface for it
	// until this field names one.
	// +optional
	Interface string `json:"interface,omitempty"`

	// VLAN serves this subnet tagged with this 802.1Q VLAN ID on a VLAN
	// interface named <interface>.<vlan>, instead of untagged on the
	// interface itself. Several Subnets with different VLANs can share one
	// interface, making it a trunk.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=4094
	// +optional
	VLAN int32 `json:"vlan,omitempty"`

	// DNSServers are the resolvers advertised to clients on this subnet.
	// +optional
	DNSServers []string `json:"dnsServers,omitempty"`

	// Uplink sets how this subnet reaches beyond the node, through the node's
	// default-route interface.
	// +kubebuilder:default=Routed
	// +optional
	Uplink UplinkMode `json:"uplink,omitempty"`
}

// UplinkMode is how a subnet's traffic crosses the node's default-route
// interface.
// +kubebuilder:validation:Enum=Masquerade;Routed;Isolated
type UplinkMode string

const (
	// UplinkMasquerade source-NATs the subnet behind the node's address, so
	// clients get outbound access without any route back to them upstream.
	UplinkMasquerade UplinkMode = "Masquerade"

	// UplinkRouted forwards the subnet's traffic unchanged; reaching clients
	// relies on the upstream network routing the subnet via the node.
	UplinkRouted UplinkMode = "Routed"

	// UplinkIsolated drops traffic between the subnet and the uplink in both
	// directions.
	UplinkIsolated UplinkMode = "Isolated"
)

// Subnet is the Schema for the subnets API.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="CIDR",type="string",JSONPath=".spec.cidr"
// +kubebuilder:printcolumn:name="Router",type="string",JSONPath=".spec.router"
// +kubebuilder:printcolumn:name="Interface",type="string",JSONPath=".spec.interface"
// +kubebuilder:printcolumn:name="VLAN",type="integer",JSONPath=".spec.vlan"
type Subnet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec SubnetSpec `json:"spec,omitempty"`
}

// SubnetList contains a list of Subnet.
// +kubebuilder:object:root=true
type SubnetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []Subnet `json:"items"`
}

//nolint:gochecknoinits // idiomatic apimachinery scheme registration
func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &Subnet{}, &SubnetList{})

		return nil
	})
}
