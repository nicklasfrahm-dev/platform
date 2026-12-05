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
	openapi_types "github.com/oapi-codegen/runtime/types"
	"golang.org/x/mod/semver"
)

const (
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
func (s *Service) List(ctx context.Context) ([]Cluster, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return nil, err
	}

	data := s.external(ctx)

	clusters := make([]Cluster, 0, len(state.Clusters))
	for _, meta := range state.Clusters {
		clusters = append(clusters, s.newCluster(meta, state, data))
	}

	return clusters, nil
}

// Get returns the cluster in the directory with the given name.
func (s *Service) Get(ctx context.Context, name string) (Cluster, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return Cluster{}, err
	}

	for _, meta := range state.Clusters {
		if meta.Dir == name {
			return s.newCluster(meta, state, s.external(ctx)), nil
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

func (s *Service) newCluster(meta Meta, state *State, data external) Cluster {
	cluster := newCluster(meta, state.Revision.Commit, s.lifecycle(meta, data.cycles, data.cyclesErr))
	cluster.Status.Talos = talosStatus(meta.TalosVersion, data.talos, data.talosErr)
	cluster.Status.Deployment = deployment(meta, state.Deployed)

	return cluster
}

// deployment links a cluster to the directory in deploy/clusters with the
// same location, such as prd-cph02 for cph02.
func deployment(meta Meta, deployed []DeployedCluster) *Deployment {
	for _, candidate := range deployed {
		if candidate.Location != meta.Dir {
			continue
		}

		releases := slices.Clone(candidate.Releases)
		slices.SortFunc(releases, func(a, b Release) int {
			return cmp.Or(cmp.Compare(a.Tenant, b.Tenant), cmp.Compare(a.Service, b.Service))
		})

		if releases == nil {
			releases = []Release{}
		}

		return &Deployment{Name: candidate.Name, Environment: candidate.Environment, Releases: releases}
	}

	return nil
}

// talosStatus compares a Talos version with the released versions.
func talosStatus(pinned string, tags []string, tagsErr error) TalosStatus {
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

	status := TalosStatus{State: TalosUpToDate, LatestVersion: latest, LatestPatch: latestPatch}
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
func (s *Service) lifecycle(meta Meta, cycles []endoflife.Cycle, cyclesErr error) Lifecycle {
	if meta.KubernetesVersion == "" {
		return Lifecycle{Phase: Unknown, Message: "No Kubernetes version is pinned in meta.yaml."}
	}

	version := canonical(meta.KubernetesVersion)
	if !semver.IsValid(version) {
		return Lifecycle{Phase: Unknown, Message: fmt.Sprintf("%q is not a valid version.", meta.KubernetesVersion)}
	}

	name := strings.TrimPrefix(semver.MajorMinor(version), "v")

	if cyclesErr != nil {
		return Lifecycle{Phase: Unknown, Cycle: name, Message: "Lifecycle data is unavailable: " + cyclesErr.Error()}
	}

	for _, cycle := range cycles {
		if cycle.Cycle != name {
			continue
		}

		now := s.now()
		lifecycle := Lifecycle{
			Phase:         Supported,
			Cycle:         name,
			LatestPatch:   cycle.Latest,
			SupportEndsAt: date(cycle.Support),
			EndOfLifeAt:   date(cycle.EOL),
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

	return Lifecycle{Phase: Unknown, Cycle: name, Message: "endoflife.date has no data for Kubernetes " + name + "."}
}

func date(milestone endoflife.Milestone) *openapi_types.Date {
	if milestone.Date.IsZero() {
		return nil
	}

	return &openapi_types.Date{Time: milestone.Date}
}

func newCluster(meta Meta, revision string, lifecycle Lifecycle) Cluster {
	pools := make([]NodePool, 0, len(meta.Pools))
	total := 0

	for _, pool := range meta.Pools {
		nodes := make([]Node, 0, len(pool.Nodes))

		for _, node := range pool.Nodes {
			hostname := node.Name
			if meta.Domain != "" {
				hostname += "." + meta.Domain
			}

			nodes = append(nodes, Node{Name: node.Name, Host: node.Host, Hostname: hostname})
		}

		total += len(nodes)
		pools = append(pools, NodePool{Name: pool.Name, Role: NodeRole(pool.Role), Nodes: nodes})
	}

	return Cluster{
		Metadata: ObjectMeta{Name: meta.Dir},
		Spec: ClusterSpec{
			Endpoint:          meta.Endpoint,
			Domain:            meta.Domain,
			KubernetesVersion: meta.KubernetesVersion,
			TalosVersion:      meta.TalosVersion,
			Pools:             pools,
		},
		Status: ClusterStatus{Nodes: total, Kubernetes: lifecycle, Revision: revision},
	}
}
