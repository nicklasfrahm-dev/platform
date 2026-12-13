package talos_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
)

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

			if got := talos.ClassifyPatch(test.path); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("ClassifyPatch(%q) = %+v, want %+v", test.path, got, test.want)
			}
		})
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

func TestApply(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		nodes           *talostest.Nodes
		wantMaintenance bool
		wantErr         error
		wantCalls       []string
	}{
		{name: "applied", nodes: &talostest.Nodes{}, wantCalls: []string{alpacaHost + " apply"}},
		{
			name:            "maintenance mode",
			nodes:           &talostest.Nodes{Maintenance: map[string]bool{alpacaHost: true}},
			wantMaintenance: true,
			wantCalls:       []string{alpacaHost + " apply", alpacaHost + " apply in maintenance mode"},
		},
		{
			name:      "rejected",
			nodes:     &talostest.Nodes{Reject: map[string]bool{alpacaHost: true}},
			wantErr:   talostest.ErrRejected,
			wantCalls: []string{alpacaHost + " apply", alpacaHost + " apply in maintenance mode"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			applier := &talos.Applier{Dialer: test.nodes}

			maintenance, err := applier.Apply(t.Context(), alpacaHost, []byte("version: v1alpha1\n"))
			if !errors.Is(err, test.wantErr) || (test.wantErr == nil) != (err == nil) ||
				maintenance != test.wantMaintenance {
				t.Fatalf("Apply() = %t, %v, want %t, %v", maintenance, err, test.wantMaintenance, test.wantErr)
			}

			if calls := test.nodes.Calls(); !slices.Equal(calls, test.wantCalls) {
				t.Fatalf("got calls %q, want %q", calls, test.wantCalls)
			}
		})
	}
}

func TestWaitTalos(t *testing.T) {
	t.Parallel()

	nodes := &talostest.Nodes{Down: 2}
	applier := &talos.Applier{Dialer: nodes, PollInterval: time.Millisecond}

	err := applier.WaitTalos(t.Context(), alpacaHost)
	if calls := nodes.Calls(); err != nil || len(calls) != 3 {
		t.Fatalf("WaitTalos() = %v after %q, want success after 3 attempts", err, calls)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	applier.Dialer = &talostest.Nodes{Down: 1 << 30}

	err = applier.WaitTalos(ctx, alpacaHost)
	if !errors.Is(err, talos.ErrTalosTimeout) {
		t.Fatalf("WaitTalos() = %v, want %v", err, talos.ErrTalosTimeout)
	}
}

func TestWaitReady(t *testing.T) {
	t.Parallel()

	applier := &talos.Applier{Dialer: &talostest.Nodes{}, PollInterval: time.Millisecond}

	err := applier.WaitReady(t.Context(), alpacaHost)
	if err != nil {
		t.Fatalf("WaitReady() = %v, want the node to be ready", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	applier.Dialer = &talostest.Nodes{Unready: map[string]bool{alpacaHost: true}}

	err = applier.WaitReady(ctx, alpacaHost)
	if !errors.Is(err, talos.ErrNotReady) ||
		!strings.Contains(err.Error(), "stage is booting, unmet: "+talostest.UnmetCondition) {
		t.Fatalf("WaitReady() = %v, want %v with the unmet conditions", err, talos.ErrNotReady)
	}
}

func TestKubernetesNodes(t *testing.T) {
	t.Parallel()

	ready := &corev1.Node{
		Name: "alpaca",
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
		}},
	}
	notReady := &corev1.Node{
		Name: "bison",
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: corev1.ConditionFalse},
		}},
	}
	nodes := &talos.KubernetesNodes{Client: fake.NewClientset(ready, notReady), PollInterval: time.Millisecond}

	err := nodes.WaitReady(t.Context(), "alpaca")
	if err != nil {
		t.Fatalf("WaitReady(alpaca) = %v, want it to be ready", err)
	}

	for _, name := range []string{"bison", "missing"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)

		err = nodes.WaitReady(ctx, name)

		cancel()

		if !errors.Is(err, talos.ErrKubernetesTimeout) {
			t.Fatalf("WaitReady(%s) = %v, want %v", name, err, talos.ErrKubernetesTimeout)
		}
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

	if got := cls.Hostname(cluster.MetaNode{Name: "alpaca"}); got != "alpaca.srv.example.com" {
		t.Fatalf("Hostname() = %q, want alpaca.srv.example.com", got)
	}

	if got := cls.Hostname(cluster.MetaNode{Host: alpacaHost}); got != "" {
		t.Fatalf("Hostname() = %q, want none for a node without a name", got)
	}
}
