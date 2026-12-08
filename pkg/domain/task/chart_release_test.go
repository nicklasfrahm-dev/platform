package task_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// newChartVersion is the version charts are released to.
const newChartVersion = "1.1.0"

// instanceTarget is an instance deploying the target chart.
const instanceTarget = "prd-cph02/platform/cert-manager"

// fakeChartReleasePlanner returns a fixed release or error.
type fakeChartReleasePlanner struct {
	release service.ChartRelease
	err     error
}

func (p fakeChartReleasePlanner) PlanChartRelease(context.Context, string) (service.ChartRelease, error) {
	return p.release, p.err
}

func TestChartReleaseDriver(t *testing.T) {
	t.Parallel()

	upgrade := func(instance, from string) service.Upgrade {
		return service.Upgrade{
			Target:     instance,
			File:       "deploy/clusters/" + instance + ".yml",
			Chart:      target,
			Version:    from,
			NewVersion: newChartVersion,
			Content:    []byte("tag: 1.1.0 # " + instance + "\n"),
		}
	}

	release := service.ChartRelease{
		Chart:    target,
		Version:  newChartVersion,
		Revision: baseCommit,
		Upgrades: []service.Upgrade{upgrade(instanceTarget, "1.0.0"), upgrade("stg-hel01/platform/cert-manager", "1.0.1")},
	}

	change, err := task.NewChartReleaseDriver(fakeChartReleasePlanner{release: release}).Plan(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}

	want := "feat(charts): release cert-manager 1.1.0 to all instances"
	if change.Title != want || change.Base != baseCommit {
		t.Fatalf("got title %q at %s, want %q at %s", change.Title, change.Base, want, baseCommit)
	}

	if len(change.Files) != len(release.Upgrades) {
		t.Fatalf("got %d files, want one per upgraded instance", len(change.Files))
	}

	for _, upgrade := range release.Upgrades {
		if string(change.Files[upgrade.File]) != string(upgrade.Content) {
			t.Errorf("got %q for %s, want the upgraded release file", change.Files[upgrade.File], upgrade.File)
		}

		if row := "| " + upgrade.Target + " | " + upgrade.Version + " | 1.1.0 |"; !strings.Contains(change.Description, row) {
			t.Errorf("description does not contain %q:\n%s", row, change.Description)
		}
	}
}

func TestChartReleaseDriverErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err  error
		want error
	}{
		{err: service.ErrUpToDate, want: task.ErrInvalid},
		{err: service.ErrInstanceNotFound, want: task.ErrInvalid},
		{err: errBoom, want: errBoom},
	}

	for _, testCase := range tests {
		_, err := task.NewChartReleaseDriver(fakeChartReleasePlanner{err: testCase.err}).Plan(t.Context(), target)
		if !errors.Is(err, testCase.want) {
			t.Errorf("got %v for %v, want %v", err, testCase.err, testCase.want)
		}

		if errors.Is(testCase.want, errBoom) && errors.Is(err, task.ErrInvalid) {
			t.Errorf("got %v, want it not to be invalid", err)
		}
	}
}
