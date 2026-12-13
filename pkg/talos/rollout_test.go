package talos_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
)

const (
	// testCluster is the cluster of rolloutSource.
	testCluster = "cph99"
	// alpacaHost is the host of alpaca, the first node of testCluster.
	alpacaHost = "10.0.0.1"
	// elkHost is the host of elk, the second node of testCluster.
	elkHost = "10.0.0.5"
)

func rolloutSource() fstest.MapFS {
	return fstest.MapFS{
		talos.MetaFile:                {Data: []byte(validMeta)},
		"patches/00-dns.yaml":         {Data: []byte(basePatch)},
		"patches/20-pool-pi5.yaml":    {Data: []byte(poolPatch)},
		talos.SecretBundleFile:        {Data: []byte("ignored: true\n")},
		"patches/not-a-patch.md":      {Data: []byte("ignored\n")},
		"patches/nested/00-skip.yaml": {Data: []byte("machine: [\n")},
	}
}

// newTestRollout returns a rollout of nodes that checks every millisecond
// whether a node is ready, for at most 50ms.
func newTestRollout(nodes *talostest.Nodes) *talos.Rollout {
	return &talos.Rollout{
		Dial: nodes.Dialer, PollInterval: time.Millisecond, ReadyTimeout: 50 * time.Millisecond,
	}
}

// newTestBundle generates an encoded secret bundle.
func newTestBundle(t *testing.T) []byte {
	t.Helper()

	data, err := talos.NewSecretBundle()
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestRolloutRun(t *testing.T) {
	t.Parallel()

	nodes := &talostest.Nodes{}

	var generated, applying, waiting []string

	rollout := newTestRollout(nodes)
	rollout.Hooks = talos.RolloutHooks{
		Generated: func(cls *talos.Cluster) { generated = append(generated, cls.Meta.Name) },
		Applying:  func(_ cluster.MetaPool, node cluster.MetaNode) { applying = append(applying, node.Host) },
		Waiting:   func(_ cluster.MetaPool, node cluster.MetaNode) { waiting = append(waiting, node.Host) },
	}

	results, err := rollout.Run(t.Context(), testCluster, rolloutSource(), newTestBundle(t))
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(generated, []string{testCluster}) {
		t.Fatalf("got Generated for %q, want it once for %s", generated, testCluster)
	}

	wantHosts := []string{alpacaHost, elkHost, "10.0.0.6"}
	if !slices.Equal(applying, wantHosts) || !slices.Equal(waiting, wantHosts) ||
		!slices.Equal(nodes.AppliedHosts(), wantHosts) {
		t.Fatalf("got nodes %q, waited for %q, applied %q, want %q in order",
			applying, waiting, nodes.AppliedHosts(), wantHosts)
	}

	if len(results) != len(wantHosts) {
		t.Fatalf("got %d results, want %d", len(results), len(wantHosts))
	}

	config, _ := nodes.Applied(elkHost)
	if !strings.Contains(string(config), "hostname: elk.srv.example.com") || !strings.Contains(string(config), "vm.pool") {
		t.Fatalf("got config %q for elk, want the config of pi5 with its hostname", config)
	}

	// Every node is ready before the next one is applied.
	calls := nodes.Calls()
	if calls[slices.Index(calls, alpacaHost+" status")+1] != elkHost+" apply" {
		t.Fatalf("got calls %q, want elk applied once alpaca was ready", calls)
	}
}

func TestRolloutRunStops(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		nodes   *talostest.Nodes
		wantErr error
		wantMsg string
	}{
		{
			name:    "config rejected",
			nodes:   &talostest.Nodes{Reject: map[string]bool{elkHost: true}},
			wantErr: talostest.ErrRejected,
		},
		{
			name:    "not ready",
			nodes:   &talostest.Nodes{Unready: map[string]bool{elkHost: true}},
			wantErr: talos.ErrNotReady,
			wantMsg: "stage is booting, unmet: " + talostest.UnmetCondition,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			results, err := newTestRollout(test.nodes).Run(t.Context(), testCluster, rolloutSource(), newTestBundle(t))
			if !errors.Is(err, talos.ErrRolloutStopped) || !errors.Is(err, test.wantErr) ||
				!strings.Contains(err.Error(), test.wantMsg) || !strings.Contains(err.Error(), "at elk, 1 of 3") {
				t.Fatalf("Run() error = %v, want %v at elk with %q", err, test.wantErr, test.wantMsg)
			}

			assertStoppedAtElk(t, results, test.nodes)
		})
	}
}

// assertStoppedAtElk checks that alpaca was rolled out and elk failed, so
// that the node after it was left alone.
func assertStoppedAtElk(t *testing.T, results []talos.NodeResult, nodes *talostest.Nodes) {
	t.Helper()

	if len(results) != 2 || results[0].Err != nil || results[1].Node.Name != "elk" || results[1].Err == nil {
		t.Fatalf("got results %+v, want alpaca rolled out and elk failed", results)
	}

	if _, applied := nodes.Applied("10.0.0.6"); applied {
		t.Fatal("got the node after elk applied, want it left alone")
	}
}

func TestRolloutRunInvalid(t *testing.T) {
	t.Parallel()

	bundle := string(newTestBundle(t))
	malformed := rolloutSource()
	malformed["patches/00-dns.yaml"] = &fstest.MapFile{Data: []byte("machine: [\n")}

	tests := []struct {
		name    string
		cluster string
		src     fstest.MapFS
		bundle  string
		wantErr error
	}{
		{name: "no secret bundle", cluster: testCluster, src: rolloutSource(), bundle: " \n"},
		{name: "incomplete secret bundle", cluster: testCluster, src: rolloutSource(), bundle: "cluster: {}\n"},
		{name: "path as name", cluster: "../cph99", src: rolloutSource(), bundle: bundle},
		{name: "empty name", cluster: "", src: rolloutSource(), bundle: bundle},
		{name: "no meta.yaml", cluster: testCluster, src: fstest.MapFS{}, bundle: bundle, wantErr: talos.ErrNoCluster},
		{name: "malformed patch", cluster: testCluster, src: malformed, bundle: bundle},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			nodes := &talostest.Nodes{}

			_, err := newTestRollout(nodes).Run(t.Context(), test.cluster, test.src, []byte(test.bundle))
			if err == nil || (test.wantErr != nil && !errors.Is(err, test.wantErr)) {
				t.Fatalf("Run() error = %v, want %v", err, test.wantErr)
			}

			if calls := nodes.Calls(); len(calls) != 0 {
				t.Fatalf("got calls %q, want no node touched", calls)
			}
		})
	}
}
