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
	PlanChartRelease(ctx context.Context, name string) (service.ChartRelease, error)
}

// ChartReleaseDriver deploys the version of a chart in charts/ to all of its
// outdated instances in a single pull request. It implements ChartRelease
// tasks.
type ChartReleaseDriver struct {
	releases ChartReleasePlanner
}

// NewChartReleaseDriver creates a driver that plans releases with releases.
func NewChartReleaseDriver(releases ChartReleasePlanner) *ChartReleaseDriver {
	return &ChartReleaseDriver{releases: releases}
}

// Plan implements Driver. The target is the name of the chart.
func (d *ChartReleaseDriver) Plan(ctx context.Context, target string) (Change, error) {
	release, err := d.releases.PlanChartRelease(ctx, target)
	if errors.Is(err, service.ErrInstanceNotFound) || errors.Is(err, service.ErrUpToDate) {
		return Change{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if err != nil {
		return Change{}, fmt.Errorf("failed to plan release of %s: %w", target, err)
	}

	var body strings.Builder

	fmt.Fprintf(&body, "Deploys version %s of the `%s` chart to all instances that deploy an older version.\n\n",
		release.Version, release.Chart)
	body.WriteString("| Instance | From | To |\n| --- | --- | --- |\n")

	files := make(map[string][]byte, len(release.Upgrades))

	for _, upgrade := range release.Upgrades {
		fmt.Fprintf(&body, "| %s | %s | %s |\n", upgrade.Target, upgrade.Version, upgrade.NewVersion)
		files[upgrade.File] = upgrade.Content
	}

	return Change{
		Title:       fmt.Sprintf("feat(charts): release %s %s to all instances", release.Chart, release.Version),
		Description: body.String(),
		Base:        release.Revision,
		Files:       files,
	}, nil
}
