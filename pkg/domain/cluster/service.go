// Package cluster implements the cluster domain: the Kubernetes clusters of
// the platform, their node pools and the lifecycle of their Kubernetes version.
package cluster

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"golang.org/x/mod/semver"
)

const (
	// KindCluster is the kind of cluster resources.
	KindCluster = "Cluster"
	// KindClusterList is the kind of lists of clusters.
	KindClusterList = "ClusterList"

	// kubernetesProduct is the name of Kubernetes on endoflife.date.
	kubernetesProduct = "kubernetes"
	// TalosRepository is the Git repository whose tags are Talos releases.
	TalosRepository = "https://github.com/siderolabs/talos"
)

// ErrNotFound is returned if a cluster does not exist.
var ErrNotFound = errors.New("cluster not found")

// LifecycleSource provides the release cycles of a product.
type LifecycleSource interface {
	Cycles(ctx context.Context, product string) ([]endoflife.Cycle, error)
}

// ReleaseSource lists the released versions of a project.
type ReleaseSource interface {
	Versions(ctx context.Context, repository string) ([]string, error)
}

// Service provides read access to clusters.
type Service struct {
	repo       *Repository
	lifecycles LifecycleSource
	releases   ReleaseSource
	now        func() time.Time
}

// NewService creates a service backed by repo that looks up Kubernetes
// lifecycles in lifecycles and Talos releases in releases.
func NewService(repo *Repository, lifecycles LifecycleSource, releases ReleaseSource) *Service {
	return &Service{repo: repo, lifecycles: lifecycles, releases: releases, now: time.Now}
}

// List returns all clusters sorted by directory name.
func (s *Service) List(ctx context.Context) (ClusterList, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return ClusterList{}, err
	}

	data := s.external(ctx)

	clusters := make([]Cluster, 0, len(state.Clusters))
	for _, definition := range state.Clusters {
		clusters = append(clusters, s.newCluster(definition, state, data))
	}

	return ClusterList{
		APIVersion: meta.APIVersion,
		Kind:       KindClusterList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      clusters,
	}, nil
}

// Get returns the cluster in the directory with the given name.
func (s *Service) Get(ctx context.Context, name string) (Cluster, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return Cluster{}, err
	}

	for _, definition := range state.Clusters {
		if definition.Dir == name {
			return s.newCluster(definition, state, s.external(ctx)), nil
		}
	}

	return Cluster{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// external is the data from outside the repository that clusters are
// compared against. Failures are kept to explain unknown states.
type external struct {
	cycles    []endoflife.Cycle
	cyclesErr error
	talos     []string
	talosErr  error
}

func (s *Service) external(ctx context.Context) external {
	cycles, cyclesErr := s.lifecycles.Cycles(ctx, kubernetesProduct)
	talos, talosErr := s.releases.Versions(ctx, TalosRepository)

	return external{cycles: cycles, cyclesErr: cyclesErr, talos: talos, talosErr: talosErr}
}

func (s *Service) newCluster(definition Meta, state *State, data external) Cluster {
	cluster := newCluster(definition, state.Revision.Commit, s.lifecycle(definition, data.cycles, data.cyclesErr))
	cluster.Status.Talos = talosStatus(definition.TalosVersion, definition.KubernetesVersion, data.talos, data.talosErr)
	cluster.Status.Deployment = deployment(definition, state.Deployed, state.Charts)

	return cluster
}

// deployment links a cluster to the directory in deploy/clusters of the same
// name, such as prd-cph02. The instances are compared with the versions of the
// charts in charts/, which are published once merged.
func deployment(definition Meta, deployed []DeployedCluster, charts map[string]string) *Deployment {
	for _, candidate := range deployed {
		if candidate.Name != definition.Dir {
			continue
		}

		instances := slices.Clone(candidate.Instances)
		slices.SortFunc(instances, func(a, b Instance) int {
			return cmp.Or(cmp.Compare(a.Tenant, b.Tenant), cmp.Compare(a.Service, b.Service))
		})

		for i := range instances {
			instances[i].LatestVersion = charts[instances[i].Chart.Name]
			instances[i].UpdateAvailable = helmrepo.Newer(instances[i].LatestVersion, instances[i].Chart.Tag)
		}

		if instances == nil {
			instances = []Instance{}
		}

		return &Deployment{Name: candidate.Name, Environment: candidate.Environment, Instances: instances}
	}

	return nil
}

// talosStatus compares a Talos version with the released versions and finds
// the next one to upgrade to, which must support the Kubernetes version.
func talosStatus(pinned, kubernetes string, tags []string, tagsErr error) TalosStatus {
	if pinned == "" {
		return TalosStatus{State: TalosUnknown, Message: "No Talos version is pinned in meta.yaml."}
	}

	version := canonical(pinned)
	if !semver.IsValid(version) {
		return TalosStatus{State: TalosUnknown, Message: fmt.Sprintf("%q is not a valid version.", pinned)}
	}

	if tagsErr != nil {
		return TalosStatus{State: TalosUnknown, Message: "Release data is unavailable: " + tagsErr.Error()}
	}

	latest, latestPatch := latestReleases(tags, semver.MajorMinor(version))
	if latest == "" {
		return TalosStatus{State: TalosUnknown, Message: "No Talos releases were found."}
	}

	status := TalosStatus{
		State:          TalosUpToDate,
		LatestVersion:  latest,
		LatestPatch:    latestPatch,
		UpgradeVersion: talosStep(tags, pinned, kubernetes),
	}
	if semver.Compare(latest, version) > 0 {
		status.State = TalosUpdateAvailable
	}

	return status
}

// latestReleases returns the latest stable release among tags and the latest
// stable release of the given minor version, such as v1.14.
func latestReleases(tags []string, minor string) (string, string) {
	latest, latestPatch := "", ""

	for _, tag := range tags {
		candidate := canonical(tag)
		if !semver.IsValid(candidate) || semver.Prerelease(candidate) != "" || semver.Build(candidate) != "" {
			continue
		}

		if latest == "" || semver.Compare(candidate, latest) > 0 {
			latest = candidate
		}

		if semver.MajorMinor(candidate) == minor && (latestPatch == "" || semver.Compare(candidate, latestPatch) > 0) {
			latestPatch = candidate
		}
	}

	return latest, latestPatch
}

func canonical(version string) string {
	return "v" + strings.TrimPrefix(version, "v")
}

// lifecycle determines the lifecycle phase of the cluster's Kubernetes version.
func (s *Service) lifecycle(definition Meta, cycles []endoflife.Cycle, cyclesErr error) Lifecycle {
	if definition.KubernetesVersion == "" {
		return Lifecycle{Phase: Unknown, Message: "No Kubernetes version is pinned in meta.yaml."}
	}

	version := canonical(definition.KubernetesVersion)
	if !semver.IsValid(version) {
		return Lifecycle{Phase: Unknown, Message: fmt.Sprintf("%q is not a valid version.", definition.KubernetesVersion)}
	}

	name := strings.TrimPrefix(semver.MajorMinor(version), "v")

	if cyclesErr != nil {
		return Lifecycle{Phase: Unknown, Cycle: name, Message: "Lifecycle data is unavailable: " + cyclesErr.Error()}
	}

	latest := latestRelease(cycles)
	compatible := compatibleRelease(cycles, definition.TalosVersion)
	step := kubernetesStep(cycles, definition.KubernetesVersion, definition.TalosVersion)

	for _, cycle := range cycles {
		if cycle.Cycle != name {
			continue
		}

		now := s.now()
		lifecycle := Lifecycle{
			Phase:             Supported,
			Cycle:             name,
			LatestPatch:       cycle.Latest,
			LatestVersion:     latest,
			CompatibleVersion: compatible,
			UpgradeVersion:    step,
			SupportEndsAt:     date(cycle.Support),
			EndOfLifeAt:       date(cycle.EOL),
		}

		if cycle.Latest != "" {
			lifecycle.PatchAvailable = semver.Compare(canonical(cycle.Latest), version) > 0
		}

		switch {
		case cycle.EOL.Passed(now):
			lifecycle.Phase = Unsupported
		case cycle.Support.Passed(now):
			lifecycle.Phase = Maintenance
		}

		return lifecycle
	}

	return Lifecycle{
		Phase:             Unknown,
		Cycle:             name,
		LatestVersion:     latest,
		CompatibleVersion: compatible,
		UpgradeVersion:    step,
		Message:           "endoflife.date has no data for Kubernetes " + name + ".",
	}
}

// latestRelease returns the latest release of all cycles, such as 1.38.1.
func latestRelease(cycles []endoflife.Cycle) string {
	latest := ""

	for _, cycle := range cycles {
		if !semver.IsValid(canonical(cycle.Latest)) {
			continue
		}

		if latest == "" || semver.Compare(canonical(cycle.Latest), canonical(latest)) > 0 {
			latest = cycle.Latest
		}
	}

	return latest
}

// compatibleRelease returns the latest release of all cycles that the Talos
// version supports, according to the compatibility matrix of Talos, which is
// what talosctl upgrade-k8s enforces. It is empty if Talos is not pinned or
// newer than the matrix.
func compatibleRelease(cycles []endoflife.Cycle, talos string) string {
	target, ok := parseTalos(talos)
	if !ok {
		return ""
	}

	compatible := ""

	for _, cycle := range cycles {
		if !supportedBy(cycle.Latest, target) {
			continue
		}

		if compatible == "" || semver.Compare(canonical(cycle.Latest), canonical(compatible)) > 0 {
			compatible = cycle.Latest
		}
	}

	return compatible
}

func date(milestone endoflife.Milestone) *openapi_types.Date {
	if milestone.Date.IsZero() {
		return nil
	}

	return &openapi_types.Date{Time: milestone.Date}
}

func newCluster(definition Meta, revision string, lifecycle Lifecycle) Cluster {
	pools := make([]NodePool, 0, len(definition.Pools))
	total := 0

	for _, pool := range definition.Pools {
		nodes := make([]Node, 0, len(pool.Nodes))

		for _, node := range pool.Nodes {
			nodes = append(nodes, Node{Name: node.Name, Host: node.Host, Hostname: definition.Hostname(node.Name)})
		}

		total += len(nodes)
		pools = append(pools, NodePool{Name: pool.Name, Role: NodeRole(pool.Role), Nodes: nodes})
	}

	var oidc *OIDC
	if definition.OIDC != nil {
		oidc = &OIDC{
			IssuerURL:   definition.OIDC.IssuerURL,
			ClientID:    definition.OIDC.ClientID,
			ExtraScopes: definition.OIDC.ExtraScopes,
		}
	}

	return Cluster{
		APIVersion: meta.APIVersion,
		Kind:       KindCluster,
		Metadata:   meta.Object(definition.Dir, revision),
		Spec: ClusterSpec{
			Endpoint:             definition.Endpoint,
			Domain:               definition.Domain,
			KubernetesVersion:    definition.KubernetesVersion,
			TalosVersion:         definition.TalosVersion,
			CertificateAuthority: definition.CertificateAuthority,
			OIDC:                 oidc,
			Pools:                pools,
		},
		Status: ClusterStatus{Nodes: total, Kubernetes: lifecycle},
	}
}
