package task_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// fakePlanner returns a fixed upgrade or error.
type fakePlanner struct {
	upgrade chart.Upgrade
	err     error
}

func (p fakePlanner) PlanUpgrade(context.Context, string, []string) (chart.Upgrade, error) {
	return p.upgrade, p.err
}

// recordingPlanner records the chart and dependencies it was asked to
// upgrade.
type recordingPlanner struct {
	name string
	only []string
}

func (p *recordingPlanner) PlanUpgrade(_ context.Context, name string, only []string) (chart.Upgrade, error) {
	p.name, p.only = name, only

	return chart.Upgrade{Chart: name, File: "charts/" + name + "/Chart.yaml", Revision: baseCommit}, nil
}

// upgradeSpec returns the spec of a task upgrading the dependencies of a
// chart, all of them without dependencies.
func upgradeSpec(name string, dependencies ...string) task.TaskSpec {
	targets := make([]task.TaskTarget, 0, len(dependencies))
	for _, dependency := range dependencies {
		targets = append(targets, task.TaskTarget{Service: dependency})
	}

	return task.TaskSpec{Type: task.ChartUpgrade, Application: name, Targets: targets}
}

func TestChartUpgradeDriverTargets(t *testing.T) {
	t.Parallel()

	planner := &recordingPlanner{}

	_, err := task.NewChartUpgradeDriver(planner).Plan(t.Context(), upgradeSpec(dexChart, postgres, "redis"))
	if err != nil {
		t.Fatal(err)
	}

	if planner.name != dexChart || !slices.Equal(planner.only, []string{postgres, "redis"}) {
		t.Fatalf("got %s with %v, want the dependencies of dex", planner.name, planner.only)
	}
}

func TestChartUpgradeDriver(t *testing.T) {
	t.Parallel()

	upgrade := chart.Upgrade{
		Chart:         target,
		File:          "charts/cert-manager/Chart.yaml",
		Revision:      baseCommit,
		Version:       "1.0.1",
		NewVersion:    "1.1.0",
		AppVersion:    "1.19.1",
		NewAppVersion: "1.20.0",
		Level:         chart.Minor,
		Dependencies:  []chart.DependencyUpgrade{{Name: target, From: "1.19.1", To: "1.20.0", Level: chart.Minor}},
		Content:       []byte("version: 1.1.0\n"),
	}

	change, err := task.NewChartUpgradeDriver(fakePlanner{upgrade: upgrade}).Plan(t.Context(), upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	if change.Title != "feat(charts): upgrade dependencies of cert-manager" || change.Base != baseCommit {
		t.Fatalf("got title %q at %s", change.Title, change.Base)
	}

	if string(change.Files[upgrade.File]) != string(upgrade.Content) {
		t.Fatalf("got files %v, want the upgraded Chart.yaml", change.Files)
	}

	wants := []string{"from 1.0.1 to 1.1.0 (minor)", "| cert-manager | 1.19.1 | 1.20.0 |", "1.19.1 to 1.20.0"}
	for _, want := range wants {
		if !strings.Contains(change.Description, want) {
			t.Errorf("description does not contain %q:\n%s", want, change.Description)
		}
	}
}

func TestChartUpgradeDriverErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err  error
		want error
	}{
		{err: chart.ErrUpToDate, want: task.ErrInvalid},
		{err: chart.ErrNotFound, want: task.ErrInvalid},
		{err: errBoom, want: errBoom},
	}

	for _, testCase := range tests {
		_, err := task.NewChartUpgradeDriver(fakePlanner{err: testCase.err}).Plan(t.Context(), upgradeSpec(target))
		if !errors.Is(err, testCase.want) {
			t.Errorf("got %v for %v, want %v", err, testCase.err, testCase.want)
		}

		if errors.Is(testCase.want, errBoom) && errors.Is(err, task.ErrInvalid) {
			t.Errorf("got %v, want it not to be invalid", err)
		}
	}
}
