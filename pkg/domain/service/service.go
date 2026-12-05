// Package service implements the service domain: services deployed by the
// platform and their instances across clusters.
package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// ErrNotFound is returned if a service does not exist.
var ErrNotFound = errors.New("service not found")

// Service provides read access to services.
type Service struct {
	repo *Repository
}

// NewService creates a service backed by repo.
func NewService(repo *Repository) *Service {
	return &Service{repo: repo}
}

// List returns all services sorted by name. A service exists if it has value
// files or at least one release file, as ArgoCD ignores missing value files.
func (s *Service) List(ctx context.Context) ([]Resource, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return nil, err
	}

	releases := releasesByService(state.Releases)

	names := make([]string, 0, len(state.ValueFiles)+len(releases))
	for name := range state.ValueFiles {
		names = append(names, name)
	}

	for name := range releases {
		names = append(names, name)
	}

	slices.Sort(names)
	names = slices.Compact(names)

	resources := make([]Resource, 0, len(names))
	for _, name := range names {
		resources = append(resources, newResource(name, state, releases[name]))
	}

	return resources, nil
}

// Get returns a single service.
func (s *Service) Get(ctx context.Context, name string) (Resource, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return Resource{}, err
	}

	releases := releasesByService(state.Releases)[name]

	if _, ok := state.ValueFiles[name]; !ok && len(releases) == 0 {
		return Resource{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	return newResource(name, state, releases), nil
}

// Instances returns the instances of a service sorted by cluster and tenant.
func (s *Service) Instances(ctx context.Context, name string) ([]Instance, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return nil, err
	}

	valueFiles, defined := state.ValueFiles[name]
	releases := releasesByService(state.Releases)[name]

	if !defined && len(releases) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	instances := make([]Instance, 0, len(releases))
	for _, release := range releases {
		instances = append(instances, newInstance(release, valueFiles))
	}

	return instances, nil
}

// releasesByService groups releases by service, sorted by cluster and tenant.
func releasesByService(releases []Release) map[string][]Release {
	grouped := make(map[string][]Release)
	for _, release := range releases {
		grouped[release.Service] = append(grouped[release.Service], release)
	}

	for _, group := range grouped {
		slices.SortFunc(group, func(a, b Release) int {
			return cmp.Or(cmp.Compare(a.Cluster, b.Cluster), cmp.Compare(a.Tenant, b.Tenant))
		})
	}

	return grouped
}

func newResource(name string, state *State, releases []Release) Resource {
	clusters := make([]string, 0, len(releases))
	for _, release := range releases {
		clusters = append(clusters, release.Cluster)
	}

	valueFiles := state.ValueFiles[name]
	if valueFiles == nil {
		valueFiles = []string{}
	}

	return Resource{
		Metadata: ObjectMeta{Name: name},
		Spec:     ServiceSpec{ValueFiles: valueFiles},
		Status: ServiceStatus{
			Instances: len(releases),
			Clusters:  slices.Compact(clusters),
			Revision:  state.Revision.Commit,
		},
	}
}

// newInstance resolves the value files of a release in the same order as
// the ArgoCD ApplicationSet in charts/argocd-apps, skipping missing files.
func newInstance(release Release, valueFiles []string) Instance {
	environment, location := splitCluster(release.Cluster)
	dir := path.Join(servicesDir, release.Service)

	layers := []string{
		path.Join(dir, "00-base.yml"),
		path.Join(dir, "10-env-"+environment+".yml"),
		path.Join(dir, "20-cluster-"+release.Cluster+".yml"),
		path.Join(dir, "30-tenant-"+release.Tenant+".yml"),
	}

	applied := make([]string, 0, len(layers)+1)

	for _, layer := range layers {
		if slices.Contains(valueFiles, layer) {
			applied = append(applied, layer)
		}
	}

	applied = append(applied, release.Path)

	return Instance{
		Metadata: ObjectMeta{Name: release.Cluster + "/" + release.Tenant},
		Spec: InstanceSpec{
			Service:     release.Service,
			Cluster:     release.Cluster,
			Environment: environment,
			Location:    location,
			Tenant:      release.Tenant,
			Chart:       release.Chart,
			ReleaseFile: release.Path,
			ValueFiles:  applied,
		},
	}
}

// splitCluster splits a cluster name of the form <environment>-<location>.
func splitCluster(cluster string) (string, string) {
	parts := strings.Split(cluster, "-")

	return parts[0], parts[len(parts)-1]
}
