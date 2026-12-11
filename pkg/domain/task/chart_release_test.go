package task_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// newChartVersion is the version charts are released to.
const newChartVersion = "1.1.0"

// instanceTarget is an instance deploying the target chart.
const instanceTarget = "prd-cph02/platform/cert-manager"

// fakeChartReleasePlanner returns a fixed release or error and records the
// targets and version it planned.
type fakeChartReleasePlanner struct {
	release service.ChartRelease
	err     error
	targets *[]service.ReleaseTarget
	version *string
}

func (p fakeChartReleasePlanner) PlanChartRelease(
	_ context.Context,
	_ string,
	targets []service.ReleaseTarget,
	version string,
) (service.ChartRelease, error) {
	if p.targets != nil {
		*p.targets = targets
	}

	if p.version != nil {
		*p.version = version
	}

	return p.release, p.err
}

// releaseSpec returns the spec of a task releasing the target chart.
func releaseSpec(targets ...task.TaskTarget) task.TaskSpec {
	return task.TaskSpec{Type: task.ChartRelease, Application: target, Targets: targets}
}

func TestChartReleaseDriver(t *testing.T) {
	t.Parallel()

	upgrade := func(instance, from string) service.Upgrade {
		return service.Upgrade{
			Target:     instance,
			File:       "deploy/clusters/" + instance + ".yml",
			Chart:      target,
			Key:        service.DefaultReleaseKey,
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

	change, err := task.NewChartReleaseDriver(fakeChartReleasePlanner{release: release}).Plan(t.Context(), releaseSpec())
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

		row := "| " + upgrade.Target + " | `chart.tag` | " + upgrade.Version + " | 1.1.0 |"
		if !strings.Contains(change.Description, row) {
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
		_, err := task.NewChartReleaseDriver(fakeChartReleasePlanner{err: testCase.err}).Plan(t.Context(), releaseSpec())
		if !errors.Is(err, testCase.want) {
			t.Errorf("got %v for %v, want %v", err, testCase.err, testCase.want)
		}

		if errors.Is(testCase.want, errBoom) && errors.Is(err, task.ErrInvalid) {
			t.Errorf("got %v, want it not to be invalid", err)
		}
	}
}

func TestChartReleaseDriverTargets(t *testing.T) {
	t.Parallel()

	var planned []service.ReleaseTarget

	planner := fakeChartReleasePlanner{
		release: service.ChartRelease{Chart: target, Version: newChartVersion, Revision: baseCommit},
		targets: &planned,
	}

	change, err := task.NewChartReleaseDriver(planner).Plan(t.Context(),
		releaseSpec(task.TaskTarget{Service: target}, task.TaskTarget{Service: dexChart, Key: imageTag}))
	if err != nil {
		t.Fatal(err)
	}

	want := []service.ReleaseTarget{{Service: target}, {Service: dexChart, Key: imageTag}}
	if !slices.Equal(planned, want) {
		t.Fatalf("got targets %v, want %v", planned, want)
	}

	if title := "feat(charts): release cert-manager 1.1.0 to cert-manager and dex"; change.Title != title {
		t.Fatalf("got title %q, want %q", change.Title, title)
	}
}

func TestChartReleaseDriverVersion(t *testing.T) {
	t.Parallel()

	var version string

	planner := fakeChartReleasePlanner{
		release: service.ChartRelease{Chart: target, Version: pinnedVersion, Revision: baseCommit},
		version: &version,
	}

	spec := releaseSpec()
	spec.Version = pinnedVersion

	change, err := task.NewChartReleaseDriver(planner).Plan(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}

	if version != spec.Version || !strings.Contains(change.Description, "that deploy another version") {
		t.Fatalf("got version %q and description %q, want the pinned version for all other versions",
			version, change.Description)
	}
}
