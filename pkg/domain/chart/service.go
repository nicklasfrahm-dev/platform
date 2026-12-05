// Package chart implements the chart domain: the Helm charts maintained in
// the platform repository.
package chart

import (
	"context"
	"errors"
	"fmt"
	"path"
)

// ErrNotFound is returned if a chart does not exist.
var ErrNotFound = errors.New("chart not found")

// Service provides read access to charts.
type Service struct {
	repo *Repository
}

// NewService creates a service backed by repo.
func NewService(repo *Repository) *Service {
	return &Service{repo: repo}
}

// List returns all charts sorted by directory name.
func (s *Service) List(ctx context.Context) ([]Chart, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return nil, err
	}

	charts := make([]Chart, 0, len(state.Charts))
	for _, definition := range state.Charts {
		charts = append(charts, newChart(definition, state.Revision.Commit))
	}

	return charts, nil
}

// Get returns the chart in the directory with the given name.
func (s *Service) Get(ctx context.Context, name string) (Chart, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return Chart{}, err
	}

	for _, definition := range state.Charts {
		if path.Base(definition.Path) == name {
			return newChart(definition, state.Revision.Commit), nil
		}
	}

	return Chart{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

func newChart(definition Definition, revision string) Chart {
	dependencies := make([]Dependency, 0, len(definition.Dependencies))
	for _, dep := range definition.Dependencies {
		dependencies = append(dependencies, Dependency{
			Name:       dep.Name,
			Version:    dep.Version,
			Repository: dep.Repository,
			Condition:  dep.Condition,
		})
	}

	return Chart{
		Metadata: ObjectMeta{Name: path.Base(definition.Path)},
		Spec: ChartSpec{
			Name:         definition.Name,
			Version:      definition.Version,
			AppVersion:   definition.AppVersion,
			Type:         definition.Type,
			Description:  definition.Description,
			Icon:         definition.Icon,
			Dependencies: dependencies,
		},
		Status: ChartStatus{Path: definition.Path, Revision: revision},
	}
}
