package talos

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	yamlv4 "go.yaml.in/yaml/v4"
	"gopkg.in/yaml.v3"
)

const (
	genDirMode  = 0o750
	genFileMode = 0o600
)

// PoolLabel is the node label that carries the name of a node's pool, so that
// workloads can be scheduled onto or kept off specific pools.
const PoolLabel = "platform.nicklasfrahm.dev/pool"

// EnsureSecretBundle generates the secret bundle of the cluster unless it
// exists. It returns its path and whether it was generated.
func EnsureSecretBundle(cls *Cluster) (string, bool, error) {
	path := filepath.Join(cls.Dir, SecretBundleFile)

	_, err := os.Stat(path)
	if err == nil {
		return path, false, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return "", false, fmt.Errorf("failed to find secret bundle: %w", err)
	}

	data, err := NewSecretBundle()
	if err != nil {
		return "", false, err
	}

	err = os.WriteFile(path, data, genFileMode)
	if err != nil {
		return "", false, fmt.Errorf("failed to write secret bundle: %w", err)
	}

	return path, true, nil
}

// ReadSecretBundle reads and parses the secret bundle at path.
func ReadSecretBundle(path string) (*secrets.Bundle, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The cluster directory is chosen by the user.
	if err != nil {
		return nil, fmt.Errorf("failed to read secret bundle: %w", err)
	}

	return ParseSecretBundle(data)
}

// Install removes the previously generated configs of the cluster and
// writes the talosconfig of configs to the root of the cluster directory.
func Install(cls *Cluster, configs *Configs) error {
	genDir := filepath.Join(cls.Dir, GenDir)

	err := os.RemoveAll(genDir)
	if err != nil {
		return fmt.Errorf("failed to remove generated configs: %w", err)
	}

	err = os.MkdirAll(genDir, genDirMode)
	if err != nil {
		return fmt.Errorf("failed to create %s: %w", genDir, err)
	}

	data, err := yamlv4.Marshal(configs.Talosconfig)
	if err != nil {
		return fmt.Errorf("failed to encode talosconfig: %w", err)
	}

	err = os.WriteFile(filepath.Join(cls.Dir, TalosconfigFile), data, genFileMode)
	if err != nil {
		return fmt.Errorf("failed to install talosconfig: %w", err)
	}

	return nil
}

// WritePool writes the config of the pool called name to gen/<pool>.yaml and
// returns its path.
func WritePool(cls *Cluster, configs *Configs, name string) (string, error) {
	path := cls.ConfigPath(name)

	err := os.WriteFile(path, configs.Pools[name], genFileMode)
	if err != nil {
		return "", fmt.Errorf("failed to write config of pool %s: %w", name, err)
	}

	return path, nil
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
