package chart

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"gopkg.in/yaml.v3"
)

// chartsDir contains one directory per chart.
const chartsDir = "charts"

// ConfigurationSource provides consistent snapshots of the configuration repository.
type ConfigurationSource interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// Definition is a parsed Chart.yaml file.
type Definition struct {
	// Path is the directory of the chart, relative to the repository root.
	Path string `yaml:"-"`
	// Source is the content of the Chart.yaml file.
	Source       []byte       `yaml:"-"`
	Name         string       `yaml:"name"`
	Version      string       `yaml:"version"`
	AppVersion   string       `yaml:"appVersion"`
	Type         string       `yaml:"type"`
	Description  string       `yaml:"description"`
	Icon         string       `yaml:"icon"`
	Dependencies []dependency `yaml:"dependencies"`
}

type dependency struct {
	Name       string `yaml:"name"`
	Version    string `yaml:"version"`
	Repository string `yaml:"repository"`
	Condition  string `yaml:"condition"`
}

// State is the raw chart configuration at a single revision.
type State struct {
	Revision configuration.Revision
	Charts   []Definition
}

// Repository reads charts from the configuration repository.
type Repository struct {
	source ConfigurationSource
}

// NewRepository creates a repository backed by source.
func NewRepository(source ConfigurationSource) *Repository {
	return &Repository{source: source}
}

// Load reads all charts from a single snapshot. Directories without a
// Chart.yaml are ignored.
func (r *Repository) Load(ctx context.Context) (*State, error) {
	snapshot, err := r.source.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	charts, err := ReadDefinitions(snapshot.FS)
	if err != nil {
		return nil, err
	}

	return &State{Revision: snapshot.Revision, Charts: charts}, nil
}

// ReadDefinitions reads the Chart.yaml of every chart in fsys, sorted by
// directory. Directories without a Chart.yaml are ignored.
func ReadDefinitions(fsys fs.FS) ([]Definition, error) {
	dirs, err := fs.ReadDir(fsys, chartsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list charts: %w", err)
	}

	charts := make([]Definition, 0, len(dirs))

	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}

		chartPath := path.Join(chartsDir, dir.Name())

		data, err := fs.ReadFile(fsys, path.Join(chartPath, "Chart.yaml"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("failed to read chart %s: %w", dir.Name(), err)
		}

		var definition Definition

		err = yaml.Unmarshal(data, &definition)
		if err != nil {
			return nil, fmt.Errorf("failed to parse chart %s: %w", dir.Name(), err)
		}

		definition.Path = chartPath
		definition.Source = data
		charts = append(charts, definition)
	}

	return charts, nil
}

// Versions maps the name of every chart in fsys, as published to the chart
// registry, to the version in its Chart.yaml.
func Versions(fsys fs.FS) (map[string]string, error) {
	definitions, err := ReadDefinitions(fsys)
	if err != nil {
		return nil, err
	}

	versions := make(map[string]string, len(definitions))
	for _, definition := range definitions {
		versions[definition.Name] = definition.Version
	}

	return versions, nil
}
