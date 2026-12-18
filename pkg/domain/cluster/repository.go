package cluster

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
	// clustersDir contains one directory per cluster.
	clustersDir = "clusters"
	// metaFile describes a cluster within its directory.
	metaFile = "meta.yaml"
	// deployDir contains the release files of a cluster at
	// <environment>-<location>/<tenant>/<service>.yml.
	deployDir = "deploy/clusters"
	// releaseExt is the extension of release files picked up by ArgoCD.
	releaseExt = ".yml"
)

// ConfigurationSource provides consistent snapshots of the configuration repository.
type ConfigurationSource interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// Meta is a parsed meta.yaml file, as also read by `up talos` (pkg/talos).
type Meta struct {
	// Dir is the name of the cluster's directory.
	Dir               string     `yaml:"-"`
	Name              string     `yaml:"name"`
	Endpoint          string     `yaml:"endpoint"`
	Domain            string     `yaml:"domain"`
	KubernetesVersion string     `yaml:"kubernetesVersion"`
	TalosVersion      string     `yaml:"talosVersion"`
	// CertificateAuthority is the PEM-encoded certificate authority of the
	// Kubernetes API, which is public.
	CertificateAuthority string `yaml:"certificateAuthority"`
	// OIDC is the OIDC authentication of the Kubernetes API, if it has any.
	OIDC  *MetaOIDC  `yaml:"oidc"`
	Pools []MetaPool `yaml:"pools"`
}

// MetaOIDC is the OIDC authentication of the Kubernetes API in a meta.yaml
// file. It must match the authentication configured by the patches.
type MetaOIDC struct {
	IssuerURL   string   `yaml:"issuerURL"` //nolint:tagliatelle // Matches the API.
	ClientID    string   `yaml:"clientID"`  //nolint:tagliatelle // Matches the API.
	ExtraScopes []string `yaml:"extraScopes"`
}

// MetaPool is a node pool in a meta.yaml file.
type MetaPool struct {
	Name  string     `yaml:"name"`
	Role  string     `yaml:"role"`
	Nodes []MetaNode `yaml:"nodes"`
}

// MetaNode is a node in a meta.yaml file. Its name is the name of the
// machine in deploy/machines.
type MetaNode struct {
	Name string `yaml:"name"`
	Host string `yaml:"host"`
}

// ServerSubdomain is the subdomain of the domain of a cluster that qualifies
// the hostnames of its nodes.
const ServerSubdomain = "srv"

// Hostname returns the fully qualified hostname of a node of the cluster,
// which has the form <node>.srv.<domain>.
func (m Meta) Hostname(node string) string {
	if m.Domain == "" {
		return node
	}

	return node + "." + ServerSubdomain + "." + m.Domain
}

// DeployedCluster is a directory in deploy/clusters.
type DeployedCluster struct {
	Name        string
	Environment string
	Location    string
	Instances   []Instance
}

// releaseFile is the part of a release file that describes the chart.
type releaseFile struct {
	Chart struct {
		Name string `yaml:"name"`
		Tag  string `yaml:"tag"`
	} `yaml:"chart"`
}

// State is the raw cluster configuration at a single revision.
type State struct {
	Revision configuration.Revision
	// FS holds the files of the revision.
	FS       fs.FS
	Clusters []Meta
	Deployed []DeployedCluster
	// Charts maps the charts in charts/ to their versions.
	Charts map[string]string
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

	clusters, err := ReadMetas(snapshot.FS)
	if err != nil {
		return nil, err
	}

	deployed, err := readDeployed(snapshot.FS)
	if err != nil {
		return nil, err
	}

	charts, err := chart.Versions(snapshot.FS)
	if err != nil {
		return nil, fmt.Errorf("failed to read chart versions: %w", err)
	}

	return &State{
		Revision: snapshot.Revision,
		FS:       snapshot.FS,
		Clusters: clusters,
		Deployed: deployed,
		Charts:   charts,
	}, nil
}

// ReadMetas reads the meta.yaml of every cluster in fsys, sorted by directory.
// Directories without a meta.yaml are ignored.
func ReadMetas(fsys fs.FS) ([]Meta, error) {
	dirs, err := fs.ReadDir(fsys, clustersDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list clusters: %w", err)
	}

	clusters := make([]Meta, 0, len(dirs))

	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}

		data, err := fs.ReadFile(fsys, path.Join(clustersDir, dir.Name(), metaFile))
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

	return clusters, nil
}

// readDeployed reads the release files of every cluster in deploy/clusters.
func readDeployed(fsys fs.FS) ([]DeployedCluster, error) {
	dirs, err := fs.ReadDir(fsys, deployDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list deployed clusters: %w", err)
	}

	deployed := make([]DeployedCluster, 0, len(dirs))

	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}

		parts := strings.Split(dir.Name(), "-")
		cluster := DeployedCluster{Name: dir.Name(), Environment: parts[0], Location: parts[len(parts)-1]}

		matches, err := fs.Glob(fsys, path.Join(deployDir, dir.Name(), "*", "*"+releaseExt))
		if err != nil {
			return nil, fmt.Errorf("failed to find release files: %w", err)
		}

		for _, match := range matches {
			instance, err := readInstance(fsys, match)
			if err != nil {
				return nil, err
			}

			cluster.Instances = append(cluster.Instances, instance)
		}

		deployed = append(deployed, cluster)
	}

	return deployed, nil
}

func readInstance(fsys fs.FS, file string) (Instance, error) {
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		return Instance{}, fmt.Errorf("failed to read release file: %w", err)
	}

	var parsed releaseFile

	err = yaml.Unmarshal(data, &parsed)
	if err != nil {
		return Instance{}, fmt.Errorf("failed to parse release file %s: %w", file, err)
	}

	return Instance{
		Service:     strings.TrimSuffix(path.Base(file), releaseExt),
		Tenant:      path.Base(path.Dir(file)),
		Chart:       ChartReference{Name: parsed.Chart.Name, Tag: parsed.Chart.Tag},
		ReleaseFile: file,
	}, nil
}
