package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
)

var (
	// ErrInstanceNotFound is returned if an instance does not exist.
	ErrInstanceNotFound = errors.New("instance not found")
	// ErrUpToDate is returned if all instances of a chart deploy its version
	// in charts/.
	ErrUpToDate = errors.New("instances are up to date")
	// ErrMissingValue is returned if a release file lacks the value that
	// holds the version of its chart.
	ErrMissingValue = errors.New("missing value")
)

// DefaultReleaseKey is the value of a release file that holds the version of
// its chart.
const DefaultReleaseKey = "chart.tag"

// ReleaseTarget selects the instances of a service that a chart release
// changes.
type ReleaseTarget struct {
	// Service is the name of the service.
	Service string
	// Key is the dotted path of the value of the release files that holds
	// the version of the chart, DefaultReleaseKey if empty.
	Key string
}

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
	// Key is the dotted path of the value that holds the version.
	Key string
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

// PlanChartRelease plans deploying a version of the chart with the given name
// to the instances of the services that targets select, or to all of them
// without targets. Without a version, it deploys the version in charts/ to
// the instances that deploy an older one. With a version, it deploys that
// version to all instances that deploy another one, which may be newer.
func (s *Service) PlanChartRelease(
	ctx context.Context,
	name string,
	targets []ReleaseTarget,
	version string,
) (ChartRelease, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return ChartRelease{}, err
	}

	release := ChartRelease{Chart: name, Version: cmp.Or(version, state.Charts[name]), Revision: state.Revision.Commit}
	outdated := outdatedBy(release.Version, version != "")
	deployed := make(map[string]bool)

	for _, instance := range state.Releases {
		key, selected := releaseKey(targets, instance.Service)
		if instance.Chart.Name != name || !selected {
			continue
		}

		deployed[instance.Service] = true

		upgrade, changed, err := planUpgrade(instance, key, release.Version, release.Revision, outdated)
		if err != nil {
			return ChartRelease{}, err
		}

		if changed {
			release.Upgrades = append(release.Upgrades, upgrade)
		}
	}

	err = checkDeployed(name, targets, deployed)
	if err != nil {
		return ChartRelease{}, err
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

// outdatedBy reports whether an instance that deploys a version is outdated
// by a release of latest: if it deploys an older version, or another one if
// the release pins latest.
func outdatedBy(latest string, pinned bool) func(current string) bool {
	if pinned {
		return func(current string) bool { return current != latest }
	}

	return func(current string) bool { return helmrepo.Newer(latest, current) }
}

// releaseKey returns the key of the release files of the instances of
// service, and whether targets select them. Without targets, all instances
// are selected with DefaultReleaseKey.
func releaseKey(targets []ReleaseTarget, service string) (string, bool) {
	if len(targets) == 0 {
		return DefaultReleaseKey, true
	}

	for _, target := range targets {
		if target.Service == service {
			return cmp.Or(target.Key, DefaultReleaseKey), true
		}
	}

	return "", false
}

// checkDeployed checks that the chart is deployed by an instance, and by one
// of every targeted service.
func checkDeployed(name string, targets []ReleaseTarget, deployed map[string]bool) error {
	if len(deployed) == 0 {
		return fmt.Errorf("%w: no instance deploys %s", ErrInstanceNotFound, name)
	}

	for _, target := range targets {
		if !deployed[target.Service] {
			return fmt.Errorf("%w: no instance of %s deploys %s", ErrInstanceNotFound, target.Service, name)
		}
	}

	return nil
}

// planUpgrade sets the value at key of the release file of an instance to
// latest, if outdated reports that the version it holds is outdated.
func planUpgrade(release Release, key, latest, revision string, outdated func(string) bool) (Upgrade, bool, error) {
	path := strings.Split(key, ".")

	current, err := chart.Value(release.Source, path)
	if errors.Is(err, chart.ErrUnexpectedFormat) {
		return Upgrade{}, false, fmt.Errorf("%w: %s has no %s: %w", ErrMissingValue, release.Path, key, err)
	}

	if err != nil {
		return Upgrade{}, false, fmt.Errorf("failed to read %s: %w", release.Path, err)
	}

	if !outdated(current) {
		return Upgrade{}, false, nil
	}

	content, err := chart.SetValue(release.Source, path, latest)
	if err != nil {
		return Upgrade{}, false, fmt.Errorf("failed to edit %s: %w", release.Path, err)
	}

	return Upgrade{
		Target:     InstanceTarget(release.Cluster, release.Tenant, release.Service),
		File:       release.Path,
		Revision:   revision,
		Chart:      release.Chart.Name,
		Key:        key,
		Version:    current,
		NewVersion: latest,
		Content:    content,
	}, true, nil
}
