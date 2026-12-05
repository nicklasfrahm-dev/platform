// Package cluster implements the cluster domain: the Kubernetes clusters of
// the platform, their node pools and the lifecycle of their Kubernetes version.
package cluster

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"golang.org/x/mod/semver"
)

// kubernetesProduct is the name of Kubernetes on endoflife.date.
const kubernetesProduct = "kubernetes"

// ErrNotFound is returned if a cluster does not exist.
var ErrNotFound = errors.New("cluster not found")

// LifecycleSource provides the release cycles of a product.
type LifecycleSource interface {
	Cycles(ctx context.Context, product string) ([]endoflife.Cycle, error)
}

// Service provides read access to clusters.
type Service struct {
	repo       *Repository
	lifecycles LifecycleSource
	now        func() time.Time
}

// NewService creates a service backed by repo that looks up Kubernetes
// lifecycles in lifecycles.
func NewService(repo *Repository, lifecycles LifecycleSource) *Service {
	return &Service{repo: repo, lifecycles: lifecycles, now: time.Now}
}

// List returns all clusters sorted by directory name.
func (s *Service) List(ctx context.Context) ([]Cluster, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return nil, err
	}

	cycles, cyclesErr := s.lifecycles.Cycles(ctx, kubernetesProduct)

	clusters := make([]Cluster, 0, len(state.Clusters))
	for _, meta := range state.Clusters {
		clusters = append(clusters, newCluster(meta, state.Revision.Commit, s.lifecycle(meta, cycles, cyclesErr)))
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
			cycles, cyclesErr := s.lifecycles.Cycles(ctx, kubernetesProduct)

			return newCluster(meta, state.Revision.Commit, s.lifecycle(meta, cycles, cyclesErr)), nil
		}
	}

	return Cluster{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// lifecycle determines the lifecycle phase of the cluster's Kubernetes version.
func (s *Service) lifecycle(meta Meta, cycles []endoflife.Cycle, cyclesErr error) Lifecycle {
	if meta.KubernetesVersion == "" {
		return Lifecycle{Phase: Unknown, Message: "No Kubernetes version is pinned in meta.yaml."}
	}

	version := "v" + strings.TrimPrefix(meta.KubernetesVersion, "v")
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
			lifecycle.PatchAvailable = semver.Compare("v"+strings.TrimPrefix(cycle.Latest, "v"), version) > 0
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
