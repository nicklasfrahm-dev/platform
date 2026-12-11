package task

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
)

// ChartReleasePlanner plans the releases of charts to their instances.
type ChartReleasePlanner interface {
	PlanChartRelease(
		ctx context.Context,
		name string,
		targets []service.ReleaseTarget,
		version string,
	) (service.ChartRelease, error)
}

// ChartReleaseDriver deploys the version of a chart in charts/ to its
// outdated instances in a single pull request. It implements ChartRelease
// tasks.
type ChartReleaseDriver struct {
	releases ChartReleasePlanner
}

// NewChartReleaseDriver creates a driver that plans releases with releases.
func NewChartReleaseDriver(releases ChartReleasePlanner) *ChartReleaseDriver {
	return &ChartReleaseDriver{releases: releases}
}

// Plan implements Driver. The application is the name of the chart. The
// targets select the services whose instances deploy it, all of them without
// targets, and their keys the value of the release files that holds the
// version of the chart, service.DefaultReleaseKey by default. The version,
// if any, is released instead of the version in charts/.
func (d *ChartReleaseDriver) Plan(ctx context.Context, spec TaskSpec) (Change, error) {
	targets := make([]service.ReleaseTarget, 0, len(spec.Targets))
	for _, target := range spec.Targets {
		targets = append(targets, service.ReleaseTarget{Service: target.Service, Key: target.Key})
	}

	release, err := d.releases.PlanChartRelease(ctx, spec.Application, targets, spec.Version)
	if errors.Is(err, service.ErrInstanceNotFound) || errors.Is(err, service.ErrUpToDate) ||
		errors.Is(err, service.ErrMissingValue) {
		return Change{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if err != nil {
		return Change{}, fmt.Errorf("failed to plan release of %s: %w", spec.Application, err)
	}

	scope := "all instances"

	if len(spec.Targets) > 0 {
		services := make([]string, 0, len(spec.Targets))
		for _, target := range spec.Targets {
			services = append(services, target.Service)
		}

		scope = enumerate(services)
	}

	var body strings.Builder

	others := "an older"
	if spec.Version != "" {
		others = "another"
	}

	fmt.Fprintf(&body, "Deploys version %s of the `%s` chart to the instances of %s that deploy %s version.\n\n",
		release.Version, release.Chart, scope, others)
	body.WriteString("| Instance | Value | From | To |\n| --- | --- | --- | --- |\n")

	files := make(map[string][]byte, len(release.Upgrades))

	for _, upgrade := range release.Upgrades {
		fmt.Fprintf(&body, "| %s | `%s` | %s | %s |\n", upgrade.Target, upgrade.Key, upgrade.Version, upgrade.NewVersion)
		files[upgrade.File] = upgrade.Content
	}

	return Change{
		Title:       fmt.Sprintf("feat(charts): release %s %s to %s", release.Chart, release.Version, scope),
		Description: body.String(),
		Base:        release.Revision,
		Files:       files,
	}, nil
}
