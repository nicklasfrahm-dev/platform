// Package talos generates the Talos machine configs of the clusters of the
// platform with the Talos Go library and applies them to their nodes through
// their Talos API, as talosctl would. It reports no progress itself, so that
// the client of up can present it.
//
// A cluster is a directory, such as clusters/prd-cph02, that contains:
//
//   - meta.yaml, which describes the cluster and its pools of nodes,
//   - patches/, the config patches applied to all, a role or a pool of nodes,
//   - secrets.yaml, the secret bundle, which is generated if it is missing.
//
// The configs of the pools are generated to gen/<pool>.yaml and the
// talosconfig to the root of the cluster directory.
package talos

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
)

const (
	// MetaFile describes a cluster within its directory.
	MetaFile = "meta.yaml"
	// GenDir contains the generated configs of the pools of a cluster.
	GenDir = "gen"
	// SecretBundleFile is the secret bundle of a cluster.
	SecretBundleFile = "secrets.yaml"
	// TalosconfigFile is the client configuration of talosctl for a cluster.
	TalosconfigFile = "talosconfig"
	// patchesDir contains the config patches of a cluster.
	patchesDir = "patches"
)

// Roles of the pools of a cluster.
const (
	RoleControlPlane = "controlplane"
	RoleWorker       = "worker"
)

var (
	// ErrNoCluster is returned if a directory has no meta.yaml.
	ErrNoCluster = errors.New("cluster not found")
	// ErrNoTalosconfig is returned if a cluster has no talosconfig yet.
	ErrNoTalosconfig = errors.New("talosconfig not found")
	// ErrInvalidMeta is returned if the meta.yaml of a cluster is invalid.
	ErrInvalidMeta = errors.New("invalid " + MetaFile)

	errMissingName     = errors.New("missing name")
	errMissingEndpoint = errors.New("missing endpoint")
	errNoPools         = errors.New("no pools defined")
	errInvalidRole     = errors.New("role must be " + RoleControlPlane + " or " + RoleWorker)
	errMissingHost     = errors.New("missing host")
)

// Cluster is a cluster directory with its meta.yaml and patches.
type Cluster struct {
	// Dir is the path of the cluster directory.
	Dir string
	// Meta is the parsed meta.yaml of the cluster.
	Meta cluster.Meta
	// Patches are the config patches of the cluster, sorted by name.
	Patches []Patch
}

// Load reads and validates the cluster in dir.
func Load(dir string) (*Cluster, error) {
	return LoadFS(os.DirFS(dir), dir)
}

// LoadFS reads and validates the cluster whose directory is fsys, such as
// a directory of a snapshot of the repository. dir is the path of the
// directory, which names the cluster and its files.
func LoadFS(fsys fs.FS, dir string) (*Cluster, error) {
	data, err := fs.ReadFile(fsys, MetaFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: no %s in %s", ErrNoCluster, MetaFile, dir)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", MetaFile, err)
	}

	var meta cluster.Meta

	err = yaml.Unmarshal(data, &meta)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidMeta, err)
	}

	meta.Dir = filepath.Base(dir)

	err = validate(meta)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidMeta, err)
	}

	patches, err := loadPatches(fsys, dir)
	if err != nil {
		return nil, err
	}

	return &Cluster{Dir: dir, Meta: meta, Patches: patches}, nil
}

// ConfigPath returns the path of the generated config of a pool.
func (c *Cluster) ConfigPath(pool string) string {
	return filepath.Join(c.Dir, GenDir, pool+".yaml")
}

// Nodes returns the number of nodes of the cluster.
func (c *Cluster) Nodes() int {
	nodes := 0
	for _, pool := range c.Meta.Pools {
		nodes += len(pool.Nodes)
	}

	return nodes
}

// Hostname returns the hostname of a node, qualified with the domain of the
// cluster, or an empty string if the node has no name.
func (c *Cluster) Hostname(node cluster.MetaNode) string {
	if node.Name == "" {
		return ""
	}

	return c.Meta.Hostname(node.Name)
}

// Talosconfig returns the path of the talosconfig of the cluster, which is
// generated to the root of the cluster directory, or to gen/ by older
// versions.
func (c *Cluster) Talosconfig() (string, error) {
	candidates := []string{
		filepath.Join(c.Dir, TalosconfigFile),
		filepath.Join(c.Dir, GenDir, TalosconfigFile),
	}

	for _, candidate := range candidates {
		_, err := os.Stat(candidate)
		if err == nil {
			return candidate, nil
		}
	}

	return "", fmt.Errorf("%w in %s", ErrNoTalosconfig, c.Dir)
}

func validate(meta cluster.Meta) error {
	if meta.Name == "" {
		return errMissingName
	}

	if meta.Endpoint == "" {
		return errMissingEndpoint
	}

	if len(meta.Pools) == 0 {
		return errNoPools
	}

	for _, pool := range meta.Pools {
		err := validatePool(pool)
		if err != nil {
			return err
		}
	}

	return nil
}

func validatePool(pool cluster.MetaPool) error {
	if pool.Name == "" {
		return fmt.Errorf("pool: %w", errMissingName)
	}

	if pool.Role != RoleControlPlane && pool.Role != RoleWorker {
		return fmt.Errorf("pool %q: %w", pool.Name, errInvalidRole)
	}

	for _, node := range pool.Nodes {
		if node.Host == "" {
			return fmt.Errorf("pool %q: node %q: %w", pool.Name, node.Name, errMissingHost)
		}
	}

	return nil
}
