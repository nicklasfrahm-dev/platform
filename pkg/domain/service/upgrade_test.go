package service_test

import (
	"errors"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
)

func TestPlanChartRelease(t *testing.T) {
	t.Parallel()

	got, err := newTestService().PlanChartRelease(t.Context(), dex)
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

			_, err := newTestService().PlanChartRelease(t.Context(), testCase.chart)
			if !errors.Is(err, testCase.want) {
				t.Errorf("got error %v, want %v", err, testCase.want)
			}
		})
	}
}
