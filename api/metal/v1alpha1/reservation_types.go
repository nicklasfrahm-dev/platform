package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ReservationSpec pins a MAC address to a fixed IP on a VLAN, replacing one
// isc-dhcp-server `host { hardware ethernet ...; fixed-address ...; }` block.
type ReservationSpec struct {
	// VLAN is the VLAN ID this reservation applies to, e.g. "0011".
	VLAN string `json:"vlan"`

	// MAC is the client's hardware address, e.g. "94:83:c4:ba:29:18".
	MAC string `json:"mac"`

	// IP is the fixed address handed out to this MAC.
	IP string `json:"ip"`

	// Hostname is an optional human-readable label for the reserved host.
	Hostname string `json:"hostname,omitempty"`
}

// Reservation is the Schema for the reservations API.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="VLAN",type="string",JSONPath=".spec.vlan"
// +kubebuilder:printcolumn:name="MAC",type="string",JSONPath=".spec.mac"
// +kubebuilder:printcolumn:name="IP",type="string",JSONPath=".spec.ip"
type Reservation struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec ReservationSpec `json:"spec,omitempty"`
}

// ReservationList contains a list of Reservation.
// +kubebuilder:object:root=true
type ReservationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []Reservation `json:"items"`
}

//nolint:gochecknoinits // idiomatic apimachinery scheme registration
func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &Reservation{}, &ReservationList{})

		return nil
	})
}
