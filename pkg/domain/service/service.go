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

	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	// KindService is the kind of service resources.
	KindService = "Service"
	// KindServiceList is the kind of lists of services.
	KindServiceList = "ServiceList"
	// KindInstance is the kind of instance resources.
	KindInstance = "Instance"
	// KindInstanceList is the kind of lists of instances.
	KindInstanceList = "InstanceList"

	// LabelService labels an instance with its service.
	LabelService = "up.nicklasfrahm.dev/service"
	// LabelCluster labels an instance with its cluster.
	LabelCluster = "up.nicklasfrahm.dev/cluster"
	// LabelTenant labels an instance with its tenant.
	LabelTenant = "up.nicklasfrahm.dev/tenant"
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
func (s *Service) List(ctx context.Context) (ServiceList, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return ServiceList{}, err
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

	return ServiceList{
		APIVersion: meta.APIVersion,
		Kind:       KindServiceList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      resources,
	}, nil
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
func (s *Service) Instances(ctx context.Context, name string) (InstanceList, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return InstanceList{}, err
	}

	valueFiles, defined := state.ValueFiles[name]
	releases := releasesByService(state.Releases)[name]

	if !defined && len(releases) == 0 {
		return InstanceList{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	instances := make([]Instance, 0, len(releases))
	for _, release := range releases {
		instances = append(instances, newInstance(release, valueFiles, state.Charts, state.Revision.Commit))
	}

	return InstanceList{
		APIVersion: meta.APIVersion,
		Kind:       KindInstanceList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      instances,
	}, nil
}

// AllInstances returns the instances of all services sorted by service,
// cluster and tenant.
func (s *Service) AllInstances(ctx context.Context) (InstanceList, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return InstanceList{}, err
	}

	releases := releasesByService(state.Releases)

	names := make([]string, 0, len(releases))
	for name := range releases {
		names = append(names, name)
	}

	slices.Sort(names)

	instances := make([]Instance, 0, len(state.Releases))

	for _, name := range names {
		for _, release := range releases[name] {
			instances = append(instances, newInstance(release, state.ValueFiles[name], state.Charts, state.Revision.Commit))
		}
	}

	return InstanceList{
		APIVersion: meta.APIVersion,
		Kind:       KindInstanceList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      instances,
	}, nil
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
		APIVersion: meta.APIVersion,
		Kind:       KindService,
		Metadata:   meta.Object(name, state.Revision.Commit),
		Spec:       ServiceSpec{ValueFiles: valueFiles},
		Status: ServiceStatus{
			Instances: len(releases),
			Clusters:  slices.Compact(clusters),
		},
	}
}

// newInstance resolves the value files of a release in the same order as
// the ArgoCD ApplicationSet in charts/argocd-apps, skipping missing files,
// and compares its chart with the version in charts/.
func newInstance(release Release, valueFiles []string, charts map[string]string, revision string) Instance {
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

	latest := charts[release.Chart.Name]

	metadata := meta.Object(release.Cluster+"."+release.Tenant, revision)
	metadata.Labels = map[string]string{
		LabelService: release.Service,
		LabelCluster: release.Cluster,
		LabelTenant:  release.Tenant,
	}

	return Instance{
		APIVersion: meta.APIVersion,
		Kind:       KindInstance,
		Metadata:   metadata,
		Spec: InstanceSpec{
			Service:     release.Service,
			Cluster:     release.Cluster,
			Tenant:      release.Tenant,
			Chart:       release.Chart,
			ReleaseFile: release.Path,
		},
		Status: InstanceStatus{
			Environment:     environment,
			Location:        location,
			ValueFiles:      applied,
			LatestVersion:   latest,
			UpdateAvailable: helmrepo.Newer(latest, release.Chart.Tag),
		},
	}
}

// splitCluster splits a cluster name of the form <environment>-<location>.
func splitCluster(cluster string) (string, string) {
	parts := strings.Split(cluster, "-")

	return parts[0], parts[len(parts)-1]
}
