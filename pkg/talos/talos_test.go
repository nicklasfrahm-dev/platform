package talos_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

var errFailed = errors.New("failed")

const (
	outputFlag = "--output"
	patchFlag  = "--patch"
)

// fakeRunner records the commands it runs and fails the ones that fail
// says should fail.
type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	fail  func(args []string) bool
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)

	if f.fail != nil && f.fail(call) {
		return errFailed
	}

	return nil
}

// writeCluster writes a cluster directory with meta and the patch files.
func writeCluster(t *testing.T, meta string, patches ...string) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "cph99")

	err := os.MkdirAll(filepath.Join(dir, "patches"), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(dir, talos.MetaFile), []byte(meta), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	for _, patch := range patches {
		err = os.WriteFile(filepath.Join(dir, "patches", patch), []byte("{}\n"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

const validMeta = `
name: cph99
endpoint: https://cph99.example.com:6443
domain: example.com
kubernetesVersion: v1.37.3
talosVersion: v1.14.7
pools:
  - name: controlplane
    role: controlplane
    nodes:
      - name: alpaca
        host: 10.0.0.1
  - name: pi5
    role: worker
    nodes:
      - name: elk
        host: 10.0.0.5
      - host: 10.0.0.6
`

func TestLoad(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		meta    string
		wantErr string
	}{
		{name: "valid", meta: validMeta},
		{name: "missing name", meta: "endpoint: x\npools: [{name: a, role: worker}]", wantErr: "missing name"},
		{name: "missing endpoint", meta: "name: x\npools: [{name: a, role: worker}]", wantErr: "missing endpoint"},
		{name: "no pools", meta: "name: x\nendpoint: y", wantErr: "no pools defined"},
		{name: "pool without name", meta: "name: x\nendpoint: y\npools: [{role: worker}]", wantErr: "pool: missing name"},
		{
			name:    "invalid role",
			meta:    "name: x\nendpoint: y\npools: [{name: a, role: gpu}]",
			wantErr: `pool "a": role must be controlplane or worker`,
		},
		{
			name:    "node without host",
			meta:    "name: x\nendpoint: y\npools: [{name: a, role: worker, nodes: [{name: b}]}]",
			wantErr: `pool "a": node "b": missing host`,
		},
		{name: "malformed", meta: "name: [", wantErr: "invalid meta.yaml"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cls, err := talos.Load(writeCluster(t, test.meta))
			if test.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}

				if cls.Meta.Name != "cph99" || cls.Nodes() != 3 {
					t.Fatalf("got cluster %q with %d nodes, want cph99 with 3", cls.Meta.Name, cls.Nodes())
				}

				return
			}

			if err == nil || !errors.Is(err, talos.ErrInvalidMeta) || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("got error %v, want an invalid meta.yaml with %q", err, test.wantErr)
			}
		})
	}
}

func TestLoadMissing(t *testing.T) {
	t.Parallel()

	_, err := talos.Load(t.TempDir())
	if !errors.Is(err, talos.ErrNoCluster) {
		t.Fatalf("got error %v, want %v", err, talos.ErrNoCluster)
	}
}

func TestClassifyPatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		path string
		want talos.Patch
	}{
		{path: "p/00-dns.yaml", want: talos.Patch{Path: "p/00-dns.yaml", Kind: talos.PatchBase}},
		{path: "p/10-role-cp-oidc.yaml", want: talos.Patch{Path: "p/10-role-cp-oidc.yaml", Kind: talos.PatchControlPlane}},
		{path: "p/10-role-worker-disk.yaml", want: talos.Patch{Path: "p/10-role-worker-disk.yaml", Kind: talos.PatchWorker}},
		{path: "p/20-pool-gpu-a.yaml", want: talos.Patch{Path: "p/20-pool-gpu-a.yaml", Kind: talos.PatchPool, Pool: "gpu-a"}},
		{path: "p/misc.yaml", want: talos.Patch{Path: "p/misc.yaml", Kind: talos.PatchBase}},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			t.Parallel()

			if got := talos.ClassifyPatch(test.path); got != test.want {
				t.Fatalf("ClassifyPatch(%q) = %+v, want %+v", test.path, got, test.want)
			}
		})
	}
}

func TestGenConfigArgs(t *testing.T) {
	t.Parallel()

	cls, err := talos.Load(writeCluster(t, validMeta,
		"00-dns.yaml", "10-role-cp-oidc.yaml", "10-role-worker-disk.yaml", "20-pool-pi5.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	patch := func(name string) string { return "@" + filepath.Join(cls.Dir, "patches", name) }

	want := []string{
		"gen", "config", "cph99", "https://cph99.example.com:6443",
		"--with-secrets", "secrets.yaml", outputFlag, "out", "--force",
		"--kubernetes-version", "v1.37.3", "--talos-version", "v1.14.7",
		"--config-patch", patch("00-dns.yaml"),
		"--config-patch-control-plane", patch("10-role-cp-oidc.yaml"),
		"--config-patch-worker", patch("10-role-worker-disk.yaml"),
	}

	if got := talos.GenConfigArgs(cls, "secrets.yaml", "out"); !reflect.DeepEqual(got, want) {
		t.Fatalf("GenConfigArgs() = %q, want %q", got, want)
	}
}

func TestPoolLabelPatch(t *testing.T) {
	t.Parallel()

	for _, pool := range []string{"pi3", "controlplane", "gpu-a.100"} {
		t.Run(pool, func(t *testing.T) {
			t.Parallel()

			patch, err := talos.PoolLabelPatch(pool)
			if err != nil {
				t.Fatal(err)
			}

			var got struct {
				APIVersion string            `yaml:"apiVersion"`
				Kind       string            `yaml:"kind"`
				Labels     map[string]string `yaml:"labels"`
			}

			err = yaml.Unmarshal(patch, &got)
			if err != nil {
				t.Fatalf("unmarshal patch: %v\n%s", err, patch)
			}

			if got.APIVersion != "v1alpha1" || got.Kind != "KubeNodeConfig" ||
				!reflect.DeepEqual(got.Labels, map[string]string{talos.PoolLabel: pool}) {
				t.Fatalf("PoolLabelPatch(%q) = %+v", pool, got)
			}
		})
	}
}

func TestPatchArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		patchFiles []string
		want       []string
	}{
		{
			name:       "label patch only",
			patchFiles: []string{"/tmp/pool-label-pi.yaml"},
			want: []string{
				"machineconfig", "patch", "/tmp/worker.yaml",
				patchFlag, "@/tmp/pool-label-pi.yaml",
				outputFlag, "gen/pi.yaml",
			},
		},
		{
			name:       "pool patch before label patch",
			patchFiles: []string{"patches/20-pool-pi.yaml", "/tmp/pool-label-pi.yaml"},
			want: []string{
				"machineconfig", "patch", "/tmp/worker.yaml",
				patchFlag, "@patches/20-pool-pi.yaml",
				patchFlag, "@/tmp/pool-label-pi.yaml",
				outputFlag, "gen/pi.yaml",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := talos.PatchArgs("/tmp/worker.yaml", "gen/pi.yaml", test.patchFiles)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("PatchArgs() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestGenerator(t *testing.T) {
	t.Parallel()

	cls, err := talos.Load(writeCluster(t, validMeta, "20-pool-pi5.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	// talosctl gen config writes the base configs and the talosconfig.
	runner := &fakeRunner{fail: func(call []string) bool {
		if slices.Contains(call, "config") {
			out := call[slices.Index(call, outputFlag)+1]
			_ = os.WriteFile(filepath.Join(out, talos.TalosconfigFile), []byte("context: cph99\n"), 0o600)
		}

		return false
	}}
	generator := &talos.Generator{Runner: runner}
	base := generateBase(t, generator, cls)

	path, err := generator.GeneratePool(t.Context(), cls, base, cls.Meta.Pools[1])
	if err != nil || path != cls.ConfigPath("pi5") {
		t.Fatalf("GeneratePool() = %q, %v, want %q", path, err, cls.ConfigPath("pi5"))
	}

	last := runner.calls[len(runner.calls)-1]
	if !slices.Contains(last, "@"+filepath.Join(cls.Dir, "patches", "20-pool-pi5.yaml")) {
		t.Fatalf("got %q, want the pool patch to be applied", last)
	}
}

// generateBase generates the secret bundle and the base configs of cls and
// installs its talosconfig.
func generateBase(t *testing.T, generator *talos.Generator, cls *talos.Cluster) *talos.Base {
	t.Helper()

	secrets, created, err := generator.EnsureSecretBundle(t.Context(), cls)
	if err != nil || !created || secrets != filepath.Join(cls.Dir, talos.SecretBundleFile) {
		t.Fatalf("EnsureSecretBundle() = %q, %t, %v, want a new secret bundle", secrets, created, err)
	}

	base, err := generator.GenerateBase(t.Context(), cls, secrets)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = base.Close() })

	err = generator.Install(cls, base)
	if err != nil {
		t.Fatal(err)
	}

	talosconfig, err := cls.Talosconfig()
	if err != nil || talosconfig != filepath.Join(cls.Dir, talos.TalosconfigFile) {
		t.Fatalf("Talosconfig() = %q, %v, want it in the cluster directory", talosconfig, err)
	}

	return base
}

func TestApply(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		fail            func(call []string) bool
		wantMaintenance bool
		wantErr         bool
		wantCalls       int
	}{
		{name: "applied", wantCalls: 1},
		{
			name:            "maintenance mode",
			fail:            func(call []string) bool { return !slices.Contains(call, "--insecure") },
			wantMaintenance: true,
			wantCalls:       2,
		},
		{
			name:      "rejected",
			fail:      func([]string) bool { return true },
			wantErr:   true,
			wantCalls: 2,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			runner := &fakeRunner{fail: test.fail}
			applier := &talos.Applier{Runner: runner, Talosconfig: "talosconfig"}

			maintenance, err := applier.Apply(t.Context(), "10.0.0.1", []byte("version: v1alpha1\n"))
			if (err != nil) != test.wantErr || maintenance != test.wantMaintenance {
				t.Fatalf("Apply() = %t, %v, want %t, error %t", maintenance, err, test.wantMaintenance, test.wantErr)
			}

			if len(runner.calls) != test.wantCalls {
				t.Fatalf("got %d calls, want %d: %q", len(runner.calls), test.wantCalls, runner.calls)
			}
		})
	}
}

func TestWaitTalos(t *testing.T) {
	t.Parallel()

	attempts := 0
	runner := &fakeRunner{fail: func([]string) bool {
		attempts++

		return attempts < 3
	}}
	applier := &talos.Applier{Runner: runner, Talosconfig: "talosconfig", PollInterval: time.Millisecond}

	err := applier.WaitTalos(t.Context(), "10.0.0.1")
	if err != nil || attempts != 3 {
		t.Fatalf("WaitTalos() = %v after %d attempts, want success after 3", err, attempts)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	applier.Runner = &fakeRunner{fail: func([]string) bool { return true }}

	err = applier.WaitKubernetes(ctx, "alpaca")
	if !errors.Is(err, talos.ErrKubernetesTimeout) {
		t.Fatalf("WaitKubernetes() = %v, want %v", err, talos.ErrKubernetesTimeout)
	}
}

func TestNodeConfig(t *testing.T) {
	t.Parallel()

	pool := []byte("version: v1alpha1\n---\napiVersion: v1alpha1\nkind: HostnameConfig\nauto: stable\n" +
		"---\napiVersion: v1alpha1\nkind: KubeNodeConfig\n")

	tests := []struct {
		name     string
		hostname string
		want     string
	}{
		{
			name:     "hostname",
			hostname: "alpaca.example.com",
			want: "version: v1alpha1\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\n" +
				"\n---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostname: alpaca.example.com\n",
		},
		{
			name: "no hostname",
			want: "version: v1alpha1\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := string(talos.NodeConfig(pool, test.hostname)); got != test.want {
				t.Fatalf("NodeConfig() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestHostname(t *testing.T) {
	t.Parallel()

	cls := &talos.Cluster{Meta: cluster.Meta{Domain: "example.com"}}

	if got := cls.Hostname(cluster.MetaNode{Name: "alpaca"}); got != "alpaca.example.com" {
		t.Fatalf("Hostname() = %q, want alpaca.example.com", got)
	}

	if got := cls.Hostname(cluster.MetaNode{Host: "10.0.0.1"}); got != "" {
		t.Fatalf("Hostname() = %q, want none for a node without a name", got)
	}
}
