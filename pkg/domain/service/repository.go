package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"gopkg.in/yaml.v3"
)

const (
	// servicesDir contains a directory of layered value files per service.
	servicesDir = "deploy/services"
	// clustersDir contains release files at <cluster>/<tenant>/<service>.yml.
	clustersDir = "deploy/clusters"
	// releaseExt is the extension of release files picked up by ArgoCD.
	releaseExt = ".yml"
)

// ConfigurationSource provides consistent snapshots of the configuration repository.
type ConfigurationSource interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// Release is a release file that instantiates a service on a cluster.
type Release struct {
	Service string
	Cluster string
	Tenant  string
	Path    string
	Chart   ChartReference
	// Source is the content of the release file.
	Source []byte
}

// Layers returns the value files that may configure the release, in the
// same order as the ArgoCD ApplicationSet in charts/argocd-apps, before its
// release file. ArgoCD skips the files that do not exist.
func (r Release) Layers() []string {
	environment, _ := splitCluster(r.Cluster)
	dir := path.Join(servicesDir, r.Service)

	return []string{
		path.Join(dir, "00-base.yml"),
		path.Join(dir, "10-env-"+environment+".yml"),
		path.Join(dir, "20-cluster-"+r.Cluster+".yml"),
		path.Join(dir, "30-tenant-"+r.Tenant+".yml"),
	}
}

// State is the raw service configuration at a single revision.
type State struct {
	Revision configuration.Revision
	// ValueFiles maps service names to the paths of their value files.
	ValueFiles map[string][]string
	Releases   []Release
	// Charts maps the charts in charts/ to their versions.
	Charts map[string]string
}

// Repository reads services from the configuration repository.
type Repository struct {
	source ConfigurationSource
}

// NewRepository creates a repository backed by source.
func NewRepository(source ConfigurationSource) *Repository {
	return &Repository{source: source}
}

// Load reads all value files and release files from a single snapshot.
func (r *Repository) Load(ctx context.Context) (*State, error) {
	snapshot, err := r.source.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	valueFiles, err := readValueFiles(snapshot.FS)
	if err != nil {
		return nil, err
	}

	releases, err := ReadReleases(snapshot.FS)
	if err != nil {
		return nil, err
	}

	charts, err := chart.Versions(snapshot.FS)
	if err != nil {
		return nil, fmt.Errorf("failed to read chart versions: %w", err)
	}

	return &State{Revision: snapshot.Revision, ValueFiles: valueFiles, Releases: releases, Charts: charts}, nil
}

func readValueFiles(fsys fs.FS) (map[string][]string, error) {
	valueFiles := make(map[string][]string)

	services, err := fs.ReadDir(fsys, servicesDir)
	if errors.Is(err, fs.ErrNotExist) {
		return valueFiles, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list services: %w", err)
	}

	for _, service := range services {
		if !service.IsDir() {
			continue
		}

		dir := path.Join(servicesDir, service.Name())

		files, err := fs.ReadDir(fsys, dir)
		if err != nil {
			return nil, fmt.Errorf("failed to list value files of %s: %w", service.Name(), err)
		}

		paths := make([]string, 0, len(files))

		for _, file := range files {
			ext := path.Ext(file.Name())
			if file.Type().IsRegular() && (ext == ".yml" || ext == ".yaml") {
				paths = append(paths, path.Join(dir, file.Name()))
			}
		}

		valueFiles[service.Name()] = paths
	}

	return valueFiles, nil
}

// releaseFile is the part of a release file that describes the chart. The
// rest of the file holds values for the release.
type releaseFile struct {
	Chart struct {
		Name string `yaml:"name"`
		Tag  string `yaml:"tag"`
	} `yaml:"chart"`
}

// ReadReleases reads the release files of all clusters in fsys.
func ReadReleases(fsys fs.FS) ([]Release, error) {
	matches, err := fs.Glob(fsys, clustersDir+"/*/*/*"+releaseExt)
	if err != nil {
		return nil, fmt.Errorf("failed to find release files: %w", err)
	}

	releases := make([]Release, 0, len(matches))

	for _, match := range matches {
		parts := strings.Split(strings.TrimPrefix(match, clustersDir+"/"), "/")
		cluster, tenant, file := parts[0], parts[1], parts[2]

		data, err := fs.ReadFile(fsys, match)
		if err != nil {
			return nil, fmt.Errorf("failed to read release file: %w", err)
		}

		var release releaseFile

		err = yaml.Unmarshal(data, &release)
		if err != nil {
			return nil, fmt.Errorf("failed to parse release file %s: %w", match, err)
		}

		releases = append(releases, Release{
			Service: strings.TrimSuffix(file, releaseExt),
			Cluster: cluster,
			Tenant:  tenant,
			Path:    match,
			Chart:   ChartReference{Name: release.Chart.Name, Tag: release.Chart.Tag},
			Source:  data,
		})
	}

	return releases, nil
}
