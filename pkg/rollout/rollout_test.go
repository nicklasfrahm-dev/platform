package rollout_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/rollout"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
)

var (
	errUnavailable = errors.New("unavailable")
)

// newBundle generates an encoded secret bundle.
func newBundle(t *testing.T) string {
	t.Helper()

	data, err := talos.NewSecretBundle()
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// Files of repository and the hosts of its clusters.
const (
	cph02Meta  = "clusters/cph02/meta.yaml"
	cph02Patch = "clusters/cph02/patches/00-dns.yaml"
	cph99Meta  = "clusters/cph99/meta.yaml"
	hel01Meta  = "clusters/hel01/meta.yaml"
	readme     = "clusters/README.md"
	chart      = "charts/up/Chart.yaml"
	cph02Host  = "10.0.20.1"
	hel01Host  = "10.1.0.1"
	cph02      = "cph02"
	hel01      = "hel01"
)

func meta(name, host string) string {
	return fmt.Sprintf("name: %s\nendpoint: https://%s.example.com:6443\ndomain: example.com\n"+
		"pools:\n  - name: controlplane\n    role: controlplane\n    nodes:\n      - name: a\n        host: %s\n",
		name, name, host)
}

func repository() fstest.MapFS {
	return fstest.MapFS{
		cph02Meta:  {Data: []byte(meta(cph02, cph02Host))},
		cph02Patch: {Data: []byte("machine:\n  sysctls:\n    vm.test: \"1\"\n")},
		cph99Meta:  {Data: []byte(meta("cph99", "10.0.99.1"))},
		hel01Meta:  {Data: []byte(meta(hel01, hel01Host))},
		readme:     {Data: []byte("# Clusters\n")},
		chart:      {Data: []byte("name: up\n")},
	}
}

// staticSource serves fsys at the pushed commit.
type staticSource struct {
	fsys   fstest.MapFS
	commit string
}

func (s *staticSource) Sync(_ context.Context, target configuration.Revision) (configuration.Revision, error) {
	s.commit = target.Commit

	return target, nil
}

func (s *staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.fsys, Revision: configuration.Revision{Commit: s.commit}}, nil
}

// staticBundles holds the secret bundles of the clusters by name.
type staticBundles struct {
	bundles map[string]string
	err     error
}

func (s staticBundles) GetClusterSecretBundle(_ context.Context, name string) (secret.ClusterSecretBundle, error) {
	if s.err != nil {
		return secret.ClusterSecretBundle{}, s.err
	}

	value, ok := s.bundles[name]
	if !ok {
		return secret.ClusterSecretBundle{}, secret.ErrNotFound
	}

	return secret.ClusterSecretBundle{Spec: secret.ClusterSecretBundleSpec{Value: value}}, nil
}

// handleCase is a push handled by a Handler of repository.
type handleCase struct {
	name        string
	push        argocd.Push
	bundles     staticBundles
	reject      string
	wantApplied []string
	wantErr     bool
}

func TestHandle(t *testing.T) {
	t.Parallel()

	bundle := newBundle(t)
	imported := staticBundles{bundles: map[string]string{cph02: bundle, hel01: bundle}}

	tests := []handleCase{
		{
			name:        "changed clusters with secret bundle",
			push:        argocd.Push{Files: []string{chart, readme, cph02Patch, cph99Meta}},
			bundles:     imported,
			wantApplied: []string{cph02Host},
		},
		{
			name:        "truncated push",
			push:        argocd.Push{Truncated: true},
			bundles:     imported,
			wantApplied: []string{cph02Host, hel01Host},
		},
		{
			name:    "removed cluster",
			push:    argocd.Push{Files: []string{"clusters/old01/meta.yaml"}},
			bundles: staticBundles{bundles: map[string]string{"old01": bundle}},
		},
		{name: "no cluster changed", push: argocd.Push{Files: []string{chart}}},
		{
			name:    "secret provider fails",
			push:    argocd.Push{Files: []string{cph02Meta}},
			bundles: staticBundles{err: fmt.Errorf("%w: %w", secret.ErrProvider, errUnavailable)},
			wantErr: true,
		},
		{
			name:        "node rejects config",
			push:        argocd.Push{Files: []string{cph02Meta, hel01Meta}},
			bundles:     imported,
			reject:      cph02Host,
			wantApplied: []string{hel01Host},
			wantErr:     true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			test.run(t)
		})
	}
}

func (test handleCase) run(t *testing.T) {
	t.Helper()

	evt, err := argocd.PushEvent(argocd.Push{
		Repository: "https://github.com/example/platform", Branch: "main", After: "abc",
		Files: test.push.Files, Truncated: test.push.Truncated,
	})
	if err != nil {
		t.Fatal(err)
	}

	nodes := &talostest.Nodes{Reject: map[string]bool{test.reject: true}}
	handler := rollout.NewHandler(rollout.Options{
		Source:       &staticSource{fsys: repository()},
		Bundles:      test.bundles,
		Dial:         nodes.Dialer,
		PollInterval: time.Millisecond,
		Logger:       slog.New(slog.DiscardHandler),
	})

	err = handler.Handle(t.Context(), evt)
	if (err != nil) != test.wantErr {
		t.Fatalf("Handle() error = %v, want error %t", err, test.wantErr)
	}

	if applied := nodes.AppliedHosts(); !slices.Equal(applied, test.wantApplied) {
		t.Fatalf("got configs applied to %q, want %q", applied, test.wantApplied)
	}
}

func TestClusters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		push argocd.Push
		want []string
	}{
		{
			name: "files",
			push: argocd.Push{Files: []string{
				hel01Meta, cph02Meta, cph02Patch, readme, "deploy/clusters/cph02/platform/up.yml",
			}},
			want: []string{cph02, hel01},
		},
		{name: "truncated", push: argocd.Push{Truncated: true}, want: []string{cph02, "cph99", hel01}},
		{name: "none", push: argocd.Push{Files: []string{chart}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := rollout.Clusters(repository(), test.push)
			if err != nil || !slices.Equal(got, test.want) {
				t.Fatalf("Clusters() = %q, %v, want %q", got, err, test.want)
			}
		})
	}
}
