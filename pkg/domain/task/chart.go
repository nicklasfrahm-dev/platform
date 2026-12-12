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
	PlanUpgrade(ctx context.Context, name string, only []string) (chart.Upgrade, error)
}

// ChartUpgradeDriver upgrades the dependencies of a chart to their latest
// upstream version and bumps the chart's version by the largest change of
// any upgraded dependency. It implements ChartUpgrade tasks.
type ChartUpgradeDriver struct {
	charts ChartPlanner
}

// NewChartUpgradeDriver creates a driver that plans upgrades with charts.
func NewChartUpgradeDriver(charts ChartPlanner) *ChartUpgradeDriver {
	return &ChartUpgradeDriver{charts: charts}
}

// Plan implements Driver. The application is the name of the chart directory
// and the services of the targets the dependencies to upgrade, all of them
// without targets.
func (d *ChartUpgradeDriver) Plan(ctx context.Context, spec TaskSpec) (Change, error) {
	only := make([]string, 0, len(spec.Targets))
	for _, target := range spec.Targets {
		only = append(only, target.Service)
	}

	upgrade, err := d.charts.PlanUpgrade(ctx, spec.Application, only)
	if errors.Is(err, chart.ErrNotFound) || errors.Is(err, chart.ErrUpToDate) {
		return Change{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if err != nil {
		return Change{}, fmt.Errorf("failed to plan upgrade of %s: %w", spec.Application, err)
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

// enumerate joins names into a list for a sentence, such as a, b and c.
func enumerate(names []string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}

	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
