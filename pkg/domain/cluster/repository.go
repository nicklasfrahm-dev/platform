package cluster

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"gopkg.in/yaml.v3"
)

const (
	// clustersDir contains one directory per cluster.
	clustersDir = "clusters"
	// metaFile describes a cluster within its directory.
	metaFile = "meta.yaml"
)

// ConfigurationSource provides consistent snapshots of the configuration repository.
type ConfigurationSource interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// Meta is a parsed meta.yaml file, as also read by cmd/tman.
type Meta struct {
	// Dir is the name of the cluster's directory.
	Dir               string     `yaml:"-"`
	Name              string     `yaml:"name"`
	Endpoint          string     `yaml:"endpoint"`
	Domain            string     `yaml:"domain"`
	KubernetesVersion string     `yaml:"kubernetesVersion"`
	TalosVersion      string     `yaml:"talosVersion"`
	Pools             []metaPool `yaml:"pools"`
}

type metaPool struct {
	Name  string     `yaml:"name"`
	Role  string     `yaml:"role"`
	Nodes []metaNode `yaml:"nodes"`
}

type metaNode struct {
	Name string `yaml:"name"`
	Host string `yaml:"host"`
}

// State is the raw cluster configuration at a single revision.
type State struct {
	Revision configuration.Revision
	Clusters []Meta
}

// Repository reads clusters from the configuration repository.
type Repository struct {
	source ConfigurationSource
}

// NewRepository creates a repository backed by source.
func NewRepository(source ConfigurationSource) *Repository {
	return &Repository{source: source}
}

// Load reads the meta.yaml of every cluster from a single snapshot.
// Directories without a meta.yaml are ignored.
func (r *Repository) Load(ctx context.Context) (*State, error) {
	snapshot, err := r.source.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	dirs, err := fs.ReadDir(snapshot.FS, clustersDir)
	if errors.Is(err, fs.ErrNotExist) {
		return &State{Revision: snapshot.Revision}, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list clusters: %w", err)
	}

	clusters := make([]Meta, 0, len(dirs))

	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}

		data, err := fs.ReadFile(snapshot.FS, path.Join(clustersDir, dir.Name(), metaFile))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("failed to read cluster %s: %w", dir.Name(), err)
		}

		var meta Meta

		err = yaml.Unmarshal(data, &meta)
		if err != nil {
			return nil, fmt.Errorf("failed to parse cluster %s: %w", dir.Name(), err)
		}

		meta.Dir = dir.Name()
		clusters = append(clusters, meta)
	}

	return &State{Revision: snapshot.Revision, Clusters: clusters}, nil
}
