package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// LeaseSpec records one active DHCP lease, replacing a /var/lib/dhcp/dhcpd.leases
// entry. kubedhcp creates, updates, and deletes these itself on every
// DISCOVER/REQUEST/RELEASE; nothing else should write to them.
type LeaseSpec struct {
	// VLAN is the VLAN ID this lease was handed out on, e.g. "0011".
	VLAN string `json:"vlan"`

	// MAC is the client's hardware address.
	MAC string `json:"mac"`

	// IP is the address leased to this MAC.
	IP string `json:"ip"`

	// Hostname is the client-supplied hostname (DHCP option 12), if any.
	Hostname string `json:"hostname,omitempty"`

	// ExpiresAt is when this lease stops being valid.
	ExpiresAt metav1.Time `json:"expiresAt"`
}

// LeaseStatus records what the lease-probing controller has observed about
// a lease, independent of kubedhcp's own DISCOVER/REQUEST/RELEASE writes to
// Spec.
type LeaseStatus struct {
	// LastSeenAt is the last time this lease's IP responded to a liveness
	// probe. A lease can be unexpired (per Spec.ExpiresAt) while its host is
	// powered off or unplugged; this is how that's surfaced.
	// +optional
	LastSeenAt *metav1.Time `json:"lastSeenAt,omitempty"`
}

// Lease is the Schema for the leases API.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="VLAN",type="string",JSONPath=".spec.vlan"
// +kubebuilder:printcolumn:name="MAC",type="string",JSONPath=".spec.mac"
// +kubebuilder:printcolumn:name="IP",type="string",JSONPath=".spec.ip"
// +kubebuilder:printcolumn:name="Expires At",type="string",JSONPath=".spec.expiresAt"
// +kubebuilder:printcolumn:name="Last Seen",type="date",JSONPath=".status.lastSeenAt"
type Lease struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LeaseSpec   `json:"spec,omitempty"`
	Status LeaseStatus `json:"status,omitempty"`
}

// LeaseList contains a list of Lease.
// +kubebuilder:object:root=true
type LeaseList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []Lease `json:"items"`
}

//nolint:gochecknoinits // idiomatic apimachinery scheme registration
func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &Lease{}, &LeaseList{})

		return nil
	})
}
