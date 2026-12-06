package task

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
)

// ChartPlanner plans the upgrades of charts.
type ChartPlanner interface {
	PlanUpgrade(ctx context.Context, name string) (chart.Upgrade, error)
}

// ChartUpgradeDriver upgrades all dependencies of a chart to their latest
// upstream version and bumps the chart's version by the largest change of
// any dependency. It implements ChartUpgrade tasks.
type ChartUpgradeDriver struct {
	charts ChartPlanner
}

// NewChartUpgradeDriver creates a driver that plans upgrades with charts.
func NewChartUpgradeDriver(charts ChartPlanner) *ChartUpgradeDriver {
	return &ChartUpgradeDriver{charts: charts}
}

// Plan implements Driver. The target is the name of the chart directory.
func (d *ChartUpgradeDriver) Plan(ctx context.Context, target string) (Change, error) {
	upgrade, err := d.charts.PlanUpgrade(ctx, target)
	if errors.Is(err, chart.ErrNotFound) || errors.Is(err, chart.ErrUpToDate) {
		return Change{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if err != nil {
		return Change{}, fmt.Errorf("failed to plan upgrade of %s: %w", target, err)
	}

	var body strings.Builder

	fmt.Fprintf(&body, "Upgrades the dependencies of the `%s` chart to their latest upstream versions "+
		"and bumps its version from %s to %s (%s).\n\n", upgrade.Chart, upgrade.Version, upgrade.NewVersion, upgrade.Level)
	body.WriteString("| Dependency | From | To |\n| --- | --- | --- |\n")

	for _, dep := range upgrade.Dependencies {
		fmt.Fprintf(&body, "| %s | %s | %s |\n", dep.Name, dep.From, dep.To)
	}

	if upgrade.NewAppVersion != upgrade.AppVersion {
		fmt.Fprintf(&body, "\nThe app version follows from %s to %s.\n", upgrade.AppVersion, upgrade.NewAppVersion)
	}

	return Change{
		Title:       "feat(charts): upgrade dependencies of " + upgrade.Chart,
		Description: body.String(),
		Base:        upgrade.Revision,
		Files:       map[string][]byte{upgrade.File: upgrade.Content},
	}, nil
}
