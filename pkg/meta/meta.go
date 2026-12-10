// Package meta defines the metadata shared by all resources of the up API,
// which follow the shape of Kubernetes resources.
package meta

//go:generate go tool oapi-codegen -config oapi-codegen.yaml ../api/openapi.yaml

// APIVersion is the API group and version of all resources.
const APIVersion = "up.nicklasfrahm.dev/v1"

// Object returns the metadata of a resource read from the given commit.
func Object(name, resourceVersion string) ObjectMeta {
	return ObjectMeta{Name: name, ResourceVersion: resourceVersion}
}

// List returns the metadata of a list of resources read from the given commit.
func List(resourceVersion string) ListMeta {
	return ListMeta{ResourceVersion: resourceVersion}
}
