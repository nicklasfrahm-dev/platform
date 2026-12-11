package talos_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"

	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

const (
	basePatch = "machine:\n  network:\n    nameservers:\n      - 9.9.9.9\n"
	poolPatch = "machine:\n  sysctls:\n    vm.pool: \"1\"\n"
)

// loadPatchedCluster writes cph99 with a base patch and a patch of the pool
// pi5 and loads it.
func loadPatchedCluster(t *testing.T, meta string) *talos.Cluster {
	t.Helper()

	dir := writeCluster(t, meta)

	for name, data := range map[string]string{"00-dns.yaml": basePatch, "20-pool-pi5.yaml": poolPatch} {
		err := os.WriteFile(filepath.Join(dir, "patches", name), []byte(data), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	cls, err := talos.Load(dir)
	if err != nil {
		t.Fatal(err)
	}

	return cls
}

// newParsedBundle generates and parses a secret bundle.
func newParsedBundle(t *testing.T) *secrets.Bundle {
	t.Helper()

	data, err := talos.NewSecretBundle()
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := talos.ParseSecretBundle(data)
	if err != nil {
		t.Fatal(err)
	}

	return parsed
}

func TestGenerate(t *testing.T) {
	t.Parallel()

	configs, err := talos.Generate(loadPatchedCluster(t, validMeta), newParsedBundle(t))
	if err != nil {
		t.Fatal(err)
	}

	if configs.Talosconfig.Context != "cph99" {
		t.Fatalf("got talosconfig context %q, want cph99", configs.Talosconfig.Context)
	}

	tests := []struct {
		pool    string
		want    []string
		notWant []string
	}{
		{
			pool:    "controlplane",
			want:    []string{"type: controlplane", "9.9.9.9", talos.PoolLabel + ": controlplane"},
			notWant: []string{"vm.pool"},
		},
		{
			pool: "pi5",
			want: []string{
				"type: worker", "9.9.9.9", "vm.pool", talos.PoolLabel + ": pi5", talos.DefaultInstallImage(),
			},
		},
	}

	for _, test := range tests {
		config := string(configs.Pools[test.pool])

		for _, want := range test.want {
			if !strings.Contains(config, want) {
				t.Errorf("config of %s lacks %q", test.pool, want)
			}
		}

		for _, notWant := range test.notWant {
			if strings.Contains(config, notWant) {
				t.Errorf("config of %s contains %q", test.pool, notWant)
			}
		}
	}
}

func TestGenerateInvalid(t *testing.T) {
	t.Parallel()

	malformed := loadPatchedCluster(t, validMeta)
	malformed.Patches[0].Data = []byte("machine: [\n")

	tests := []struct {
		name    string
		cls     *talos.Cluster
		bundle  *secrets.Bundle
		wantErr error
	}{
		{
			name:   "http endpoint",
			cls:    loadPatchedCluster(t, strings.Replace(validMeta, "https://", "http://", 1)),
			bundle: newParsedBundle(t),
		},
		{name: "malformed patch", cls: malformed, bundle: newParsedBundle(t)},
		{
			name:    "incomplete secret bundle",
			cls:     loadPatchedCluster(t, validMeta),
			bundle:  &secrets.Bundle{},
			wantErr: talos.ErrInvalidSecretBundle,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := talos.Generate(test.cls, test.bundle)
			if err == nil || (test.wantErr != nil && !errors.Is(err, test.wantErr)) {
				t.Fatalf("Generate() error = %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestEnsureSecretBundle(t *testing.T) {
	t.Parallel()

	cls := loadPatchedCluster(t, validMeta)

	path, created, err := talos.EnsureSecretBundle(cls)
	if err != nil || !created {
		t.Fatalf("EnsureSecretBundle() = %q, %t, %v, want a new secret bundle", path, created, err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("got secret bundle %v, %v, want it readable by the user only", info, err)
	}

	_, created, err = talos.EnsureSecretBundle(cls)
	if err != nil || created {
		t.Fatalf("EnsureSecretBundle() = %t, %v, want the existing secret bundle", created, err)
	}

	_, err = talos.ReadSecretBundle(path)
	if err != nil {
		t.Fatal(err)
	}
}

func TestInstall(t *testing.T) {
	t.Parallel()

	cls := loadPatchedCluster(t, validMeta)

	configs, err := talos.Generate(cls, newParsedBundle(t))
	if err != nil {
		t.Fatal(err)
	}

	stale := cls.ConfigPath("removed")

	err = os.MkdirAll(filepath.Dir(stale), 0o750)
	if err == nil {
		err = os.WriteFile(stale, []byte("stale\n"), 0o600)
	}

	if err == nil {
		err = talos.Install(cls, configs)
	}

	if err != nil {
		t.Fatal(err)
	}

	_, err = os.Stat(stale)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v for a stale config, want it removed", err)
	}

	_, err = cls.Talosconfig()
	if err != nil {
		t.Fatal(err)
	}

	written, err := talos.WritePool(cls, configs, "pi5")
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(written) //nolint:gosec // Written by the test.
	if err != nil || string(data) != string(configs.Pools["pi5"]) {
		t.Fatalf("got %d bytes, %v, want the config of pi5", len(data), err)
	}
}
