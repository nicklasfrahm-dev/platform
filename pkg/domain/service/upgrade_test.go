package service_test

import (
	"errors"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
)

func TestPlanChartRelease(t *testing.T) {
	t.Parallel()

	got, err := newTestService().PlanChartRelease(t.Context(), dex, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	// Only the instance on prd-cph02 deploys an older version.
	if got.Chart != dex || got.Version != dexLatest || got.Revision != revision || len(got.Upgrades) != 1 {
		t.Fatalf("got %+v, want one upgrade to %s", got, dexLatest)
	}

	if upgrade := got.Upgrades[0]; upgrade.Target != "prd-cph02/platform/dex" || upgrade.File != dexCPH02 ||
		upgrade.Version != dexDeployed || upgrade.NewVersion != dexLatest {
		t.Errorf("got upgrade %+v", upgrade)
	}
}

func TestPlanChartReleaseErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		chart string
		want  error
	}{
		{name: "chart not in charts", chart: tempo, want: service.ErrUpToDate},
		{name: "not deployed", chart: "unknown", want: service.ErrInstanceNotFound},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := newTestService().PlanChartRelease(t.Context(), testCase.chart, nil, "")
			if !errors.Is(err, testCase.want) {
				t.Errorf("got error %v, want %v", err, testCase.want)
			}
		})
	}
}

const (
	imageTag    = "image.tag"
	gateway     = "envoy-gateway"
	gatewayFile = "deploy/clusters/prd-cph02/platform/gateway.yml"
	edgeFile    = "deploy/clusters/prd-cph02/platform/edge.yml"
)

// newTargetService serves two services that deploy the envoy-gateway chart,
// of which only gateway sets image.tag.
func newTargetService() *service.Service {
	chartRelease := "chart:\n  name: " + gateway + "\n  tag: 1.0.0\n"

	return service.NewService(service.NewRepository(staticSource{files: fstest.MapFS{
		gatewayFile:                       {Data: []byte(chartRelease + "image:\n  tag: 1.0.0\n")},
		edgeFile:                          {Data: []byte(chartRelease)},
		"charts/envoy-gateway/Chart.yaml": {Data: []byte("name: " + gateway + "\nversion: 1.1.0\n")},
	}}))
}

func TestPlanChartReleaseTargets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		targets []service.ReleaseTarget
		files   []string
		keys    []string
	}{
		{
			name:  "all instances",
			files: []string{edgeFile, gatewayFile},
			keys:  []string{service.DefaultReleaseKey, service.DefaultReleaseKey},
		},
		{
			name:    "key of a service",
			targets: []service.ReleaseTarget{{Service: "gateway", Key: imageTag}},
			files:   []string{gatewayFile},
			keys:    []string{imageTag},
		},
		{
			name:    "default key of a service",
			targets: []service.ReleaseTarget{{Service: "edge"}},
			files:   []string{edgeFile},
			keys:    []string{service.DefaultReleaseKey},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := newTargetService().PlanChartRelease(t.Context(), gateway, testCase.targets, "")
			if err != nil {
				t.Fatal(err)
			}

			files, keys := make([]string, 0, len(got.Upgrades)), make([]string, 0, len(got.Upgrades))
			for _, upgrade := range got.Upgrades {
				files, keys = append(files, upgrade.File), append(keys, upgrade.Key)
			}

			if !slices.Equal(files, testCase.files) || !slices.Equal(keys, testCase.keys) {
				t.Fatalf("got upgrades of %v at %v, want %v at %v", files, keys, testCase.files, testCase.keys)
			}
		})
	}
}

func TestPlanChartReleaseSetsKey(t *testing.T) {
	t.Parallel()

	got, err := newTargetService().PlanChartRelease(t.Context(), gateway,
		[]service.ReleaseTarget{{Service: "gateway", Key: imageTag}}, "")
	if err != nil {
		t.Fatal(err)
	}

	want := "chart:\n  name: " + gateway + "\n  tag: 1.0.0\nimage:\n  tag: 1.1.0\n"
	if content := string(got.Upgrades[0].Content); content != want {
		t.Fatalf("got release file\n%s\nwant\n%s", content, want)
	}
}

func TestPlanChartReleaseTargetErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		targets []service.ReleaseTarget
		want    error
	}{
		{name: "unknown service", targets: []service.ReleaseTarget{{Service: "unknown"}}, want: service.ErrInstanceNotFound},
		{
			name:    "missing key",
			targets: []service.ReleaseTarget{{Service: "edge", Key: imageTag}},
			want:    service.ErrMissingValue,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := newTargetService().PlanChartRelease(t.Context(), gateway, testCase.targets, "")
			if !errors.Is(err, testCase.want) {
				t.Errorf("got error %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestPlanChartReleaseVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		version string
		files   []string
		want    error
	}{
		// Both instances deploy 1.0.0, while charts/ has 1.1.0.
		{name: "roll back", version: "0.9.0", files: []string{edgeFile, gatewayFile}},
		{name: "pin older than charts", version: "1.0.1", files: []string{edgeFile, gatewayFile}},
		{name: "deployed already", version: "1.0.0", want: service.ErrUpToDate},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, err := newTargetService().PlanChartRelease(t.Context(), gateway, nil, testCase.version)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("got %v, want %v", err, testCase.want)
			}

			if testCase.want != nil {
				return
			}

			files := make([]string, 0, len(got.Upgrades))
			for _, upgrade := range got.Upgrades {
				files = append(files, upgrade.File)

				if upgrade.NewVersion != testCase.version {
					t.Errorf("got version %s for %s, want %s", upgrade.NewVersion, upgrade.File, testCase.version)
				}
			}

			if !slices.Equal(files, testCase.files) || got.Version != testCase.version {
				t.Fatalf("got %s for %v, want %s for %v", got.Version, files, testCase.version, testCase.files)
			}
		})
	}
}
