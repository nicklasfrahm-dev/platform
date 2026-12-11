package task

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
)

// errRevisionChanged is returned if the configuration changed while a change
// was planned, so that it is planned again.
var errRevisionChanged = errors.New("configuration changed while planning")

// ChartPlanner plans the upgrades of charts.
type ChartPlanner interface {
	PlanUpgrade(ctx context.Context, name, only string) (chart.Upgrade, error)
}

// ChartUpgradeDriver upgrades the dependencies of charts to their latest
// upstream version and bumps the version of each chart by the largest change
// of any of its dependencies. It implements ChartUpgrade tasks.
type ChartUpgradeDriver struct {
	charts ChartPlanner
}

// NewChartUpgradeDriver creates a driver that plans upgrades with charts.
func NewChartUpgradeDriver(charts ChartPlanner) *ChartUpgradeDriver {
	return &ChartUpgradeDriver{charts: charts}
}

// Plan implements Driver. The service of a target is the name of the chart
// directory and its key, if any, the only dependency to upgrade. Charts that
// are up to date are left out, unless all of them are.
func (d *ChartUpgradeDriver) Plan(ctx context.Context, spec TaskSpec) (Change, error) {
	targets := slices.Clone(spec.Targets)
	slices.SortFunc(targets, func(a, b TaskTarget) int { return cmp.Compare(a.Service, b.Service) })

	upgrades := make([]chart.Upgrade, 0, len(targets))

	for _, target := range targets {
		upgrade, err := d.charts.PlanUpgrade(ctx, target.Service, target.Key)
		if errors.Is(err, chart.ErrUpToDate) {
			continue
		}

		if errors.Is(err, chart.ErrNotFound) {
			return Change{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		if err != nil {
			return Change{}, fmt.Errorf("failed to plan upgrade of %s: %w", target.Service, err)
		}

		if len(upgrades) > 0 && upgrade.Revision != upgrades[0].Revision {
			return Change{}, errRevisionChanged
		}

		upgrades = append(upgrades, upgrade)
	}

	if len(upgrades) == 0 {
		return Change{}, fmt.Errorf("%w: %w: %s", ErrInvalid, chart.ErrUpToDate, FormatTargets(targets))
	}

	return upgradeChange(upgrades), nil
}

// upgradeChange returns the change that upgrades the charts.
func upgradeChange(upgrades []chart.Upgrade) Change {
	var body strings.Builder

	names := make([]string, 0, len(upgrades))
	files := make(map[string][]byte, len(upgrades))

	for _, upgrade := range upgrades {
		names = append(names, upgrade.Chart)
		files[upgrade.File] = upgrade.Content

		fmt.Fprintf(&body, "Upgrades the dependencies of the `%s` chart to their latest upstream versions "+
			"and bumps its version from %s to %s (%s).\n\n", upgrade.Chart, upgrade.Version, upgrade.NewVersion, upgrade.Level)
		body.WriteString("| Dependency | From | To |\n| --- | --- | --- |\n")

		for _, dep := range upgrade.Dependencies {
			fmt.Fprintf(&body, "| %s | %s | %s |\n", dep.Name, dep.From, dep.To)
		}

		if upgrade.NewAppVersion != upgrade.AppVersion {
			fmt.Fprintf(&body, "\nThe app version follows from %s to %s.\n", upgrade.AppVersion, upgrade.NewAppVersion)
		}

		body.WriteString("\n")
	}

	return Change{
		Title:       "feat(charts): upgrade dependencies of " + enumerate(names),
		Description: body.String(),
		Base:        upgrades[0].Revision,
		Files:       files,
	}
}

// enumerate joins names into a list for a sentence, such as a, b and c.
func enumerate(names []string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}

	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
