package chart_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
)

// staticSource serves a fixed snapshot.
type staticSource struct {
	files fstest.MapFS
}

func (s staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.files, Revision: configuration.Revision{Commit: "abc"}}, nil
}

const dexChart = `apiVersion: v2
type: application
name: dex
description: Dex.
version: 1.2.0
appVersion: "0.24.1"
dependencies:
  - name: dex
    version: 0.24.1
    repository: "https://charts.dexidp.io"
    condition: dex.enabled
`

func newTestService() *chart.Service {
	return chart.NewService(chart.NewRepository(staticSource{files: fstest.MapFS{
		"charts/dex/Chart.yaml":        {Data: []byte(dexChart)},
		"charts/service/Chart.yaml":    {Data: []byte("name: service\nversion: 0.3.3\n")},
		"charts/not-a-chart/README.md": {Data: []byte("no Chart.yaml")},
		"charts/README.md":             {Data: []byte("not a directory")},
	}}))
}

func TestServiceList(t *testing.T) {
	t.Parallel()

	charts, err := newTestService().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(charts))
	for _, c := range charts {
		names = append(names, c.Metadata.Name)
	}

	if len(names) != 2 || names[0] != "dex" || names[1] != "service" {
		t.Fatalf("got charts %v, want [dex service]", names)
	}
}

func TestServiceGet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		chart   string
		version string
		deps    int
		wantErr error
	}{
		{name: "with dependencies", chart: "dex", version: "1.2.0", deps: 1},
		{name: "without dependencies", chart: "service", version: "0.3.3", deps: 0},
		{name: "missing", chart: "nope", wantErr: chart.ErrNotFound},
		{name: "without Chart.yaml", chart: "not-a-chart", wantErr: chart.ErrNotFound},
	}

	svc := newTestService()

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := svc.Get(t.Context(), testCase.chart)
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("got error %v, want %v", err, testCase.wantErr)
			}

			if testCase.wantErr != nil {
				return
			}

			if got.Spec.Version != testCase.version {
				t.Errorf("got version %q, want %q", got.Spec.Version, testCase.version)
			}

			if len(got.Spec.Dependencies) != testCase.deps {
				t.Errorf("got %d dependencies, want %d", len(got.Spec.Dependencies), testCase.deps)
			}

			if got.Status.Path != "charts/"+testCase.chart || got.Status.Revision != "abc" {
				t.Errorf("got status %+v", got.Status)
			}
		})
	}
}
