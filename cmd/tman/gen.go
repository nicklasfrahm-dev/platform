package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const (
	genDirPerm  = 0o750
	genFilePerm = 0o600
	patchFlag   = "--patch"
)

func (a *application) newGenCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "gen <cluster>",
		Short: "Generate Talos machine configs for a cluster",
		Args:  cobra.ExactArgs(1),
		RunE:  a.runGen,
	}
}

func (a *application) runGen(_ *cobra.Command, args []string) error {
	clusterDir := filepath.Join(a.clusterHome, args[0])

	err := checkDeps("talosctl")
	if err != nil {
		return err
	}

	meta, err := loadMeta(clusterDir)
	if err != nil {
		return err
	}

	patches, err := loadPatches(clusterDir)
	if err != nil {
		return err
	}

	secretBundle, err := ensureSecretBundle(clusterDir)
	if err != nil {
		return err
	}

	tmpDir, cleanup, err := runTalosGenConfig(meta, patches, secretBundle)
	if err != nil {
		return err
	}

	defer cleanup()

	genDir := filepath.Join(clusterDir, "gen")

	err = installGeneratedConfigs(clusterDir, genDir, tmpDir, meta, patches)
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintf(os.Stdout, "Generated configs for cluster: %s\n", meta.Name)

	return nil
}

func ensureSecretBundle(clusterDir string) (string, error) {
	secretBundle := filepath.Join(clusterDir, "secrets.yaml")

	_, err := os.Stat(secretBundle)
	if os.IsNotExist(err) {
		_, _ = fmt.Fprintf(os.Stdout, "Generating secret bundle: %s\n", secretBundle)

		err = execTalosctl("gen", "secrets", "--output-file", secretBundle)
		if err != nil {
			return "", fmt.Errorf("gen secrets: %w", err)
		}
	}

	return secretBundle, nil
}

func runTalosGenConfig(meta *Meta, patches []Patch, secretBundle string) (string, func(), error) {
	tmpDir, err := os.MkdirTemp("", "tman-gen-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp dir: %w", err)
	}

	cleanup := func() { _ = os.RemoveAll(tmpDir) }

	genArgs := buildGenArgs(meta, secretBundle, tmpDir, patches)

	err = execTalosctl(genArgs...)
	if err != nil {
		cleanup()

		return "", nil, fmt.Errorf("talosctl gen config: %w", err)
	}

	return tmpDir, cleanup, nil
}

func buildGenArgs(meta *Meta, secretBundle, outputDir string, patches []Patch) []string {
	args := []string{
		"gen", "config",
		meta.Name, meta.Endpoint,
		"--with-secrets", secretBundle,
		"--output", outputDir,
		"--force",
	}

	if meta.KubernetesVersion != "" {
		args = append(args, "--kubernetes-version", meta.KubernetesVersion)
	}

	if meta.TalosVersion != "" {
		args = append(args, "--talos-version", meta.TalosVersion)
	}

	for _, patch := range patches {
		switch patch.Kind {
		case PatchBase:
			args = append(args, "--config-patch", "@"+patch.Path)
		case PatchCP:
			args = append(args, "--config-patch-control-plane", "@"+patch.Path)
		case PatchWorker:
			args = append(args, "--config-patch-worker", "@"+patch.Path)
		case PatchPool:
			// applied per-pool in installGeneratedConfigs
		}
	}

	return args
}

func installGeneratedConfigs(clusterDir, genDir, tmpDir string, meta *Meta, patches []Patch) error {
	poolPatchPaths := buildPoolPatchPaths(patches)

	err := os.RemoveAll(genDir)
	if err != nil {
		return fmt.Errorf("wipe gen dir: %w", err)
	}

	err = os.MkdirAll(genDir, genDirPerm)
	if err != nil {
		return fmt.Errorf("create gen dir: %w", err)
	}

	err = copyFile(filepath.Join(tmpDir, "talosconfig"), filepath.Join(clusterDir, "talosconfig"))
	if err != nil {
		return fmt.Errorf("copy talosconfig: %w", err)
	}

	for _, pool := range meta.Pools {
		err = generatePoolConfig(pool, tmpDir, genDir, poolPatchPaths)
		if err != nil {
			return err
		}
	}

	return nil
}

func buildPoolPatchPaths(patches []Patch) map[string]string {
	paths := map[string]string{}

	for _, patch := range patches {
		if patch.Kind == PatchPool {
			paths[patch.Pool] = patch.Path
		}
	}

	return paths
}

func generatePoolConfig(pool Pool, tmpDir, genDir string, poolPatchPaths map[string]string) error {
	baseConfig := "controlplane.yaml"
	if pool.Role == "worker" {
		baseConfig = "worker.yaml"
	}

	src := filepath.Join(tmpDir, baseConfig)
	dst := filepath.Join(genDir, pool.Name+".yaml")

	labelPatch, err := poolLabelPatch(pool.Name)
	if err != nil {
		return fmt.Errorf("build label patch for pool %q: %w", pool.Name, err)
	}

	labelPatchFile := filepath.Join(tmpDir, "pool-label-"+pool.Name+".yaml")

	err = os.WriteFile(labelPatchFile, labelPatch, genFilePerm)
	if err != nil {
		return fmt.Errorf("write label patch for pool %q: %w", pool.Name, err)
	}

	var patchFiles []string

	patchFile, hasPatch := poolPatchPaths[pool.Name]
	if hasPatch {
		patchFiles = append(patchFiles, patchFile)
	}

	// Apply the label last so the pool name always wins over a pool patch.
	patchFiles = append(patchFiles, labelPatchFile)

	err = execTalosctl(buildPoolPatchArgs(src, dst, patchFiles)...)
	if err != nil {
		return fmt.Errorf("patch pool %q: %w", pool.Name, err)
	}

	_, _ = fmt.Fprintf(os.Stdout, "  Generated gen/%s.yaml\n", pool.Name)

	return nil
}

// PoolLabel is the node label that carries the name of a node's pool, so that
// workloads can be scheduled onto or kept off specific pools.
const PoolLabel = "platform.nicklasfrahm.dev/pool"

type kubeNodeConfig struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Labels     map[string]string `yaml:"labels"`
}

// poolLabelPatch returns a Talos config patch that labels a pool's nodes with
// the pool's name.
func poolLabelPatch(pool string) ([]byte, error) {
	patch, err := yaml.Marshal(kubeNodeConfig{
		APIVersion: "v1alpha1",
		Kind:       "KubeNodeConfig",
		Labels:     map[string]string{PoolLabel: pool},
	})
	if err != nil {
		return nil, fmt.Errorf("marshal KubeNodeConfig: %w", err)
	}

	return patch, nil
}

func buildPoolPatchArgs(src, dst string, patchFiles []string) []string {
	args := []string{"machineconfig", "patch", src}

	for _, patchFile := range patchFiles {
		args = append(args, patchFlag, "@"+patchFile)
	}

	return append(args, "--output", dst)
}

func copyFile(src, dst string) error {
	srcFile, err := os.Open(src) //nolint:gosec
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}

	defer func() { _ = srcFile.Close() }()

	out, err := os.Create(dst) //nolint:gosec
	if err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}

	_, err = io.Copy(out, srcFile)

	closeErr := out.Close()
	if closeErr != nil && err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}

	return nil
}
