// Package v1alpha1 contains API Schema definitions for the metal.nicklasfrahm.dev v1alpha1 API group.
// +kubebuilder:object:generate=true
// +groupName=metal.nicklasfrahm.dev
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

//nolint:gochecknoglobals // idiomatic apimachinery scheme registration
var (
	// GroupVersion is the API group and version used to register these types.
	GroupVersion = schema.GroupVersion{Group: "metal.nicklasfrahm.dev", Version: "v1alpha1"}

	// SchemeBuilder adds the types in this group-version to a Scheme.
	SchemeBuilder = &runtime.SchemeBuilder{}

	// AddToScheme adds the types in this group-version to the given Scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// init registers the common meta types (ListOptions, etc.) for this
// group-version; without it, List/Watch against these types fails scheme
// conversion at runtime.
//
//nolint:gochecknoinits // see above
func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		metav1.AddToGroupVersion(scheme, GroupVersion)

		return nil
	})
}
