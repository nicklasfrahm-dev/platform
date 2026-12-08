package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
)

var (
	// ErrInstanceNotFound is returned if an instance does not exist.
	ErrInstanceNotFound = errors.New("instance not found")
	// ErrUpToDate is returned if all instances of a chart deploy its version
	// in charts/.
	ErrUpToDate = errors.New("instances are up to date")
)

// InstanceTarget identifies an instance as <cluster>/<tenant>/<service>,
// which is its release file relative to deploy/clusters without the extension.
func InstanceTarget(cluster, tenant, service string) string {
	return path.Join(cluster, tenant, service)
}

// Upgrade deploys the version of a chart in charts/ to an instance.
type Upgrade struct {
	// Target identifies the instance, see InstanceTarget.
	Target string
	// File is the path of the release file, relative to the repository root.
	File string
	// Revision is the commit the upgrade is based on.
	Revision string
	// Chart is the name of the deployed chart.
	Chart string
	// Version and NewVersion are the deployed chart versions.
	Version, NewVersion string
	// Content is the upgraded release file.
	Content []byte
}

// ChartRelease deploys the version of a chart in charts/ to all of its
// instances that deploy an older version.
type ChartRelease struct {
	// Chart is the name of the chart.
	Chart string
	// Version is the version of the chart in charts/.
	Version string
	// Revision is the commit the release is based on.
	Revision string
	// Upgrades are the upgrades of the outdated instances, sorted by target.
	Upgrades []Upgrade
}

// PlanChartRelease plans deploying the version of the chart with the given
// name in charts/ to all of its outdated instances.
func (s *Service) PlanChartRelease(ctx context.Context, name string) (ChartRelease, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return ChartRelease{}, err
	}

	release := ChartRelease{Chart: name, Version: state.Charts[name], Revision: state.Revision.Commit}
	deployed := false

	for _, instance := range state.Releases {
		if instance.Chart.Name != name {
			continue
		}

		deployed = true

		if !helmrepo.Newer(release.Version, instance.Chart.Tag) {
			continue
		}

		upgrade, err := planUpgrade(instance, release.Version, release.Revision)
		if err != nil {
			return ChartRelease{}, err
		}

		release.Upgrades = append(release.Upgrades, upgrade)
	}

	if !deployed {
		return ChartRelease{}, fmt.Errorf("%w: no instance deploys %s", ErrInstanceNotFound, name)
	}

	if release.Version == "" {
		return ChartRelease{}, fmt.Errorf("%w: %s is not maintained in charts/", ErrUpToDate, name)
	}

	if len(release.Upgrades) == 0 {
		return ChartRelease{}, fmt.Errorf("%w: all instances deploy %s %s", ErrUpToDate, name, release.Version)
	}

	slices.SortFunc(release.Upgrades, func(a, b Upgrade) int { return cmp.Compare(a.Target, b.Target) })

	return release, nil
}

// planUpgrade sets the chart tag of the release file of an instance to latest.
func planUpgrade(release Release, latest, revision string) (Upgrade, error) {
	content, err := chart.SetValue(release.Source, []string{"chart", "tag"}, latest)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to edit %s: %w", release.Path, err)
	}

	return Upgrade{
		Target:     InstanceTarget(release.Cluster, release.Tenant, release.Service),
		File:       release.Path,
		Revision:   revision,
		Chart:      release.Chart.Name,
		Version:    release.Chart.Tag,
		NewVersion: latest,
		Content:    content,
	}, nil
}
