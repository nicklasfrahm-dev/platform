package machine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"gopkg.in/yaml.v3"
)

const (
	// machinesDir contains one file per machine.
	machinesDir = "deploy/machines"
	// machineExt is the extension of machine files.
	machineExt = ".yaml"
)

// ConfigurationSource provides consistent snapshots of the configuration repository.
type ConfigurationSource interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// Definition is a parsed machine file.
type Definition struct {
	// File is the path of the file, relative to the repository root.
	File     string `yaml:"-"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Hardware *struct {
			Vendor string `yaml:"vendor"`
			Model  string `yaml:"model"`
		} `yaml:"hardware"`
		Interfaces []struct {
			Name string `yaml:"name"`
			MAC  string `yaml:"mac"`
		} `yaml:"interfaces"`
	} `yaml:"spec"`
}

// Name returns the name of the machine, falling back to the file name.
func (d Definition) Name() string {
	if d.Metadata.Name != "" {
		return d.Metadata.Name
	}

	return strings.TrimSuffix(path.Base(d.File), machineExt)
}

// State is the raw machine configuration at a single revision.
type State struct {
	Revision configuration.Revision
	Machines []Definition
	// Clusters are read from the same snapshot to find the nodes that run
	// on each machine.
	Clusters []cluster.Meta
}

// Repository reads machines from the configuration repository.
type Repository struct {
	source ConfigurationSource
}

// NewRepository creates a repository backed by source.
func NewRepository(source ConfigurationSource) *Repository {
	return &Repository{source: source}
}

// Load reads every machine and cluster from a single snapshot.
func (r *Repository) Load(ctx context.Context) (*State, error) {
	snapshot, err := r.source.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	machines, err := readMachines(snapshot.FS)
	if err != nil {
		return nil, err
	}

	clusters, err := cluster.ReadMetas(snapshot.FS)
	if err != nil {
		return nil, fmt.Errorf("failed to read clusters: %w", err)
	}

	return &State{Revision: snapshot.Revision, Machines: machines, Clusters: clusters}, nil
}

func readMachines(fsys fs.FS) ([]Definition, error) {
	files, err := fs.Glob(fsys, path.Join(machinesDir, "*"+machineExt))
	if err != nil {
		return nil, fmt.Errorf("failed to find machines: %w", err)
	}

	machines := make([]Definition, 0, len(files))

	for _, file := range files {
		data, err := fs.ReadFile(fsys, file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("failed to read machine %s: %w", file, err)
		}

		var definition Definition

		err = yaml.Unmarshal(data, &definition)
		if err != nil {
			return nil, fmt.Errorf("failed to parse machine %s: %w", file, err)
		}

		definition.File = file
		machines = append(machines, definition)
	}

	return machines, nil
}
