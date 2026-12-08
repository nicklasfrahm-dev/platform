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

	// PoolStart is the first address kubedhcp may lease out.
	PoolStart string `json:"poolStart"`

	// PoolEnd is the last address kubedhcp may lease out.
	PoolEnd string `json:"poolEnd"`

	// Router is the default gateway advertised to clients on this subnet.
	Router string `json:"router"`

	// Interface is the host network interface kubedhcp listens on to serve
	// this subnet, e.g. "eth1". Leaving it empty means this Subnet is
	// declared but not yet served: nothing binds to a live interface for it
	// until this field names one.
	// +optional
	Interface string `json:"interface,omitempty"`

	// DNSServers are the resolvers advertised to clients on this subnet.
	// +optional
	DNSServers []string `json:"dnsServers,omitempty"`

	// Masquerade source-NATs this subnet's traffic behind the node's address
	// on its default-route interface, giving clients outbound access without
	// any route back to the subnet upstream.
	// +optional
	Masquerade bool `json:"masquerade,omitempty"`
}

// Subnet is the Schema for the subnets API.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="CIDR",type="string",JSONPath=".spec.cidr"
// +kubebuilder:printcolumn:name="Router",type="string",JSONPath=".spec.router"
// +kubebuilder:printcolumn:name="Interface",type="string",JSONPath=".spec.interface"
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
