package talos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
)

const (
	genDirMode  = 0o750
	genFileMode = 0o600
)

// PoolLabel is the node label that carries the name of a node's pool, so that
// workloads can be scheduled onto or kept off specific pools.
const PoolLabel = "platform.nicklasfrahm.dev/pool"

// Generator generates the configs of a cluster with talosctl. The steps are
// separate, so that their progress can be reported:
//
//  1. EnsureSecretBundle generates the secret bundle if it is missing.
//  2. GenerateBase generates the base configs of the roles.
//  3. Install replaces the generated configs and installs the talosconfig.
//  4. GeneratePool generates the config of every pool.
type Generator struct {
	Runner Runner
}

// EnsureSecretBundle generates the secret bundle of the cluster unless it
// exists. It returns its path and whether it was generated.
func (g *Generator) EnsureSecretBundle(ctx context.Context, cls *Cluster) (string, bool, error) {
	path := filepath.Join(cls.Dir, SecretBundleFile)

	_, err := os.Stat(path)
	if err == nil {
		return path, false, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return "", false, fmt.Errorf("failed to find secret bundle: %w", err)
	}

	err = g.Runner.Run(ctx, "talosctl", "gen", "secrets", "--output-file", path)
	if err != nil {
		return "", false, fmt.Errorf("failed to generate secret bundle: %w", err)
	}

	return path, true, nil
}

// Base are the base configs of the roles and the talosconfig of a cluster in
// a temporary directory, which Close removes.
type Base struct {
	dir string
}

// Close removes the base configs.
func (b *Base) Close() error {
	err := os.RemoveAll(b.dir)
	if err != nil {
		return fmt.Errorf("failed to remove base configs: %w", err)
	}

	return nil
}

// GenerateBase generates the base configs of the roles of the cluster with
// the patches of all nodes and of the roles, as well as the talosconfig.
func (g *Generator) GenerateBase(ctx context.Context, cls *Cluster, secretBundle string) (*Base, error) {
	dir, err := os.MkdirTemp("", "up-talos-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temporary directory: %w", err)
	}

	base := &Base{dir: dir}

	err = g.Runner.Run(ctx, "talosctl", GenConfigArgs(cls, secretBundle, dir)...)
	if err != nil {
		_ = base.Close()

		return nil, fmt.Errorf("failed to generate base configs: %w", err)
	}

	return base, nil
}

// GenConfigArgs returns the arguments of talosctl that generate the base
// configs of the cluster to dir.
func GenConfigArgs(cls *Cluster, secretBundle, dir string) []string {
	args := []string{
		"gen", "config",
		cls.Meta.Name, cls.Meta.Endpoint,
		"--with-secrets", secretBundle,
		"--output", dir,
		"--force",
	}

	if cls.Meta.KubernetesVersion != "" {
		args = append(args, "--kubernetes-version", cls.Meta.KubernetesVersion)
	}

	if cls.Meta.TalosVersion != "" {
		args = append(args, "--talos-version", cls.Meta.TalosVersion)
	}

	for _, patch := range cls.Patches {
		switch patch.Kind {
		case PatchBase:
			args = append(args, "--config-patch", "@"+patch.Path)
		case PatchControlPlane:
			args = append(args, "--config-patch-control-plane", "@"+patch.Path)
		case PatchWorker:
			args = append(args, "--config-patch-worker", "@"+patch.Path)
		case PatchPool:
			// Pool patches are applied by GeneratePool.
		}
	}

	return args
}

// Install removes the previously generated configs of the cluster and
// installs the talosconfig of base to the root of the cluster directory.
func (g *Generator) Install(cls *Cluster, base *Base) error {
	genDir := filepath.Join(cls.Dir, GenDir)

	err := os.RemoveAll(genDir)
	if err != nil {
		return fmt.Errorf("failed to remove generated configs: %w", err)
	}

	err = os.MkdirAll(genDir, genDirMode)
	if err != nil {
		return fmt.Errorf("failed to create %s: %w", genDir, err)
	}

	err = copyFile(filepath.Join(base.dir, TalosconfigFile), filepath.Join(cls.Dir, TalosconfigFile))
	if err != nil {
		return fmt.Errorf("failed to install talosconfig: %w", err)
	}

	return nil
}

// GeneratePool generates the config of a pool from the base config of its
// role, its pool patch and the label of the pool. It returns the path of the
// generated config.
func (g *Generator) GeneratePool(ctx context.Context, cls *Cluster, base *Base, pool cluster.MetaPool) (string, error) {
	src := filepath.Join(base.dir, RoleControlPlane+".yaml")
	if pool.Role == RoleWorker {
		src = filepath.Join(base.dir, RoleWorker+".yaml")
	}

	labelPatch, err := PoolLabelPatch(pool.Name)
	if err != nil {
		return "", err
	}

	labelPatchFile := filepath.Join(base.dir, "pool-label-"+pool.Name+".yaml")

	err = os.WriteFile(labelPatchFile, labelPatch, genFileMode)
	if err != nil {
		return "", fmt.Errorf("failed to write label patch of pool %s: %w", pool.Name, err)
	}

	var patchFiles []string

	for _, patch := range cls.Patches {
		if patch.Kind == PatchPool && patch.Pool == pool.Name {
			patchFiles = append(patchFiles, patch.Path)
		}
	}

	// The label is applied last, so that the name of the pool always wins
	// over a pool patch.
	patchFiles = append(patchFiles, labelPatchFile)

	dst := cls.ConfigPath(pool.Name)

	err = g.Runner.Run(ctx, "talosctl", PatchArgs(src, dst, patchFiles)...)
	if err != nil {
		return "", fmt.Errorf("failed to generate config of pool %s: %w", pool.Name, err)
	}

	return dst, nil
}

// kubeNodeConfig is the Talos config document that labels a node.
type kubeNodeConfig struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Labels     map[string]string `yaml:"labels"`
}

// PoolLabelPatch returns a config patch that labels the nodes of a pool with
// the name of the pool.
func PoolLabelPatch(pool string) ([]byte, error) {
	patch, err := yaml.Marshal(kubeNodeConfig{
		APIVersion: "v1alpha1",
		Kind:       "KubeNodeConfig",
		Labels:     map[string]string{PoolLabel: pool},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to build label patch of pool %s: %w", pool, err)
	}

	return patch, nil
}

// PatchArgs returns the arguments of talosctl that apply the patch files in
// order to the config src and write it to dst.
func PatchArgs(src, dst string, patchFiles []string) []string {
	args := []string{"machineconfig", "patch", src}

	for _, patchFile := range patchFiles {
		args = append(args, "--patch", "@"+patchFile)
	}

	return append(args, "--output", dst)
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src) //nolint:gosec // The source is generated by talosctl.
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", src, err)
	}

	err = os.WriteFile(dst, data, genFileMode) //nolint:gosec // The cluster directory is chosen by the user.
	if err != nil {
		return fmt.Errorf("failed to write %s: %w", dst, err)
	}

	return nil
}

// Base must be closed like a file to remove the base configs.
var _ io.Closer = (*Base)(nil)
