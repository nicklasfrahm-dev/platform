// Package chart implements the chart domain: the Helm charts maintained in
// the platform repository and the upstream versions of their dependencies.
package chart

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sync"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"golang.org/x/sync/errgroup"
)

const (
	// KindChart is the kind of chart resources.
	KindChart = "Chart"
	// KindChartList is the kind of lists of charts.
	KindChartList = "ChartList"

	// lookupConcurrency bounds the number of parallel upstream lookups.
	lookupConcurrency = 8
	// lookupTimeout bounds a single upstream lookup.
	lookupTimeout = 30 * time.Second
)

// ErrNotFound is returned if a chart does not exist.
var ErrNotFound = errors.New("chart not found")

// UpstreamSource resolves the latest version of a chart in a repository.
type UpstreamSource interface {
	Latest(ctx context.Context, repository, chart string) (string, error)
}

// Newer reports whether candidate is a higher version than current.
type Newer func(candidate, current string) bool

// Service provides read access to charts.
type Service struct {
	repo     *Repository
	upstream UpstreamSource
	newer    Newer
}

// NewService creates a service backed by repo that checks the dependencies of
// charts against upstream. newer decides whether a version is an update.
func NewService(repo *Repository, upstream UpstreamSource, newer Newer) *Service {
	return &Service{repo: repo, upstream: upstream, newer: newer}
}

// List returns all charts sorted by directory name.
func (s *Service) List(ctx context.Context) (ChartList, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return ChartList{}, err
	}

	upstream := s.resolve(ctx, state.Charts)

	charts := make([]Chart, 0, len(state.Charts))
	for _, definition := range state.Charts {
		charts = append(charts, s.newChart(definition, state.Revision.Commit, upstream))
	}

	return ChartList{
		APIVersion: meta.APIVersion,
		Kind:       KindChartList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      charts,
	}, nil
}

// Get returns the chart in the directory with the given name.
func (s *Service) Get(ctx context.Context, name string) (Chart, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return Chart{}, err
	}

	for _, definition := range state.Charts {
		if path.Base(definition.Path) == name {
			upstream := s.resolve(ctx, []Definition{definition})

			return s.newChart(definition, state.Revision.Commit, upstream), nil
		}
	}

	return Chart{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// dependencyKey identifies a chart in an upstream repository.
type dependencyKey struct {
	repository string
	chart      string
}

// upstreamVersion is the result of an upstream lookup.
type upstreamVersion struct {
	version string
	err     error
}

// resolve looks up the latest version of every dependency concurrently.
func (s *Service) resolve(ctx context.Context, definitions []Definition) map[dependencyKey]upstreamVersion {
	results := make(map[dependencyKey]upstreamVersion)

	var resultsMu sync.Mutex

	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(lookupConcurrency)

	for _, definition := range definitions {
		for _, dep := range definition.Dependencies {
			key := dependencyKey{repository: dep.Repository, chart: dep.Name}

			resultsMu.Lock()
			_, seen := results[key]
			results[key] = upstreamVersion{}
			resultsMu.Unlock()

			if seen {
				continue
			}

			group.Go(func() error {
				lookupCtx, cancel := context.WithTimeout(groupCtx, lookupTimeout)
				defer cancel()

				version, err := s.upstream.Latest(lookupCtx, key.repository, key.chart)

				resultsMu.Lock()
				results[key] = upstreamVersion{version: version, err: err}
				resultsMu.Unlock()

				// Lookups fail individually; they never cancel each other.
				return nil
			})
		}
	}

	_ = group.Wait()

	return results
}

func (s *Service) newChart(definition Definition, revision string, upstream map[dependencyKey]upstreamVersion) Chart {
	dependencies := make([]Dependency, 0, len(definition.Dependencies))
	statuses := make([]DependencyStatus, 0, len(definition.Dependencies))
	updates := 0

	for _, dep := range definition.Dependencies {
		dependencies = append(dependencies, Dependency{
			Name:       dep.Name,
			Version:    dep.Version,
			Repository: dep.Repository,
			Condition:  dep.Condition,
		})

		status := DependencyStatus{Name: dep.Name, Version: dep.Version}

		latest := upstream[dependencyKey{repository: dep.Repository, chart: dep.Name}]
		if latest.err != nil {
			status.Error = latest.err.Error()
		} else {
			status.LatestVersion = latest.version
			status.UpdateAvailable = s.newer(latest.version, dep.Version)
		}

		if status.UpdateAvailable {
			updates++
		}

		statuses = append(statuses, status)
	}

	return Chart{
		APIVersion: meta.APIVersion,
		Kind:       KindChart,
		Metadata:   meta.Object(path.Base(definition.Path), revision),
		Spec: ChartSpec{
			Name:         definition.Name,
			Version:      definition.Version,
			AppVersion:   definition.AppVersion,
			Type:         definition.Type,
			Description:  definition.Description,
			Icon:         definition.Icon,
			Dependencies: dependencies,
		},
		Status: ChartStatus{
			Path:         definition.Path,
			Dependencies: statuses,
			Updates:      updates,
		},
	}
}
