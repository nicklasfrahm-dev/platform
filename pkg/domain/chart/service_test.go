package chart_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// revision is the commit of the test configuration.
const revision = "abc"

// checkType fails if a resource or list has an unexpected type or version.
func checkType(t *testing.T, apiVersion, kind, resourceVersion, wantKind string) {
	t.Helper()

	if apiVersion != meta.APIVersion || kind != wantKind || resourceVersion != revision {
		t.Fatalf("got %s %s at %q, want %s %s at %q",
			apiVersion, kind, resourceVersion, meta.APIVersion, wantKind, revision)
	}
}

// staticSource serves a fixed snapshot.
type staticSource struct {
	files fstest.MapFS
}

func (s staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.files, Revision: configuration.Revision{Commit: revision}}, nil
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

const (
	// dexName is the name of the dex chart and its dependency.
	dexName = "dex"
	// latestDex is the latest upstream version of the dex dependency.
	latestDex = "0.25.0"
)

var errUpstream = errors.New("repository unavailable")

// staticUpstream serves latest versions by chart name.
type staticUpstream map[string]string

func (u staticUpstream) Latest(_ context.Context, _, chart string) (string, error) {
	version, ok := u[chart]
	if !ok {
		return "", errUpstream
	}

	return version, nil
}

func newTestService() *chart.Service {
	return newTestServiceWith(staticUpstream{dexName: latestDex})
}

func newTestServiceWith(upstream chart.UpstreamSource) *chart.Service {
	return chart.NewService(chart.NewRepository(staticSource{files: fstest.MapFS{
		"charts/dex/Chart.yaml":        {Data: []byte(dexChart)},
		"charts/service/Chart.yaml":    {Data: []byte("name: service\nversion: 0.3.3\n")},
		"charts/not-a-chart/README.md": {Data: []byte("no Chart.yaml")},
		"charts/README.md":             {Data: []byte("not a directory")},
	}}), upstream, helmrepo.Newer)
}

func TestServiceDependencyUpdates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		upstream staticUpstream
		updates  int
		latest   string
		hasError bool
	}{
		{name: "update available", upstream: staticUpstream{dexName: latestDex}, updates: 1, latest: latestDex},
		{name: "up to date", upstream: staticUpstream{dexName: "0.24.1"}, updates: 0, latest: "0.24.1"},
		{name: "upstream unavailable", upstream: staticUpstream{}, updates: 0, hasError: true},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := newTestServiceWith(testCase.upstream).Get(t.Context(), dexName)
			if err != nil {
				t.Fatal(err)
			}

			if got.Status.Updates != testCase.updates || len(got.Status.Dependencies) != 1 {
				t.Fatalf("unexpected status: %+v", got.Status)
			}

			dep := got.Status.Dependencies[0]
			if dep.LatestVersion != testCase.latest || (dep.Error != "") != testCase.hasError {
				t.Fatalf("unexpected dependency status: %+v", dep)
			}
		})
	}
}

func TestServiceList(t *testing.T) {
	t.Parallel()

	list, err := newTestService().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	checkType(t, list.APIVersion, list.Kind, list.Metadata.ResourceVersion, chart.KindChartList)

	names := make([]string, 0, len(list.Items))
	for _, c := range list.Items {
		checkType(t, c.APIVersion, c.Kind, c.Metadata.ResourceVersion, chart.KindChart)

		names = append(names, c.Metadata.Name)
	}

	if len(names) != 2 || names[0] != dexName || names[1] != "service" {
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
		{name: "with dependencies", chart: dexName, version: "1.2.0", deps: 1},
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

			if got.Status.Path != "charts/"+testCase.chart || got.Metadata.ResourceVersion != revision {
				t.Errorf("got status %+v", got.Status)
			}
		})
	}
}
