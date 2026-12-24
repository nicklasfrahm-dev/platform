// Package talosrelease implements the Talos release domain: the Talos
// release that the overlays under patches/ build against, pinned in a
// talos.json per organization, and the TalosRelease tasks that adopt newer
// releases for it and the talos/pkg/machinery of the root module.
package talosrelease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/gomodule"
)

const (
	// TalosRepository is the Git repository whose tags are Talos releases.
	TalosRepository = "https://github.com/siderolabs/talos"
	// MachineryModule is the Go module of Talos that the overlay installers
	// and the root module require, which is released with every release of
	// Talos.
	MachineryModule = "github.com/siderolabs/talos/pkg/machinery"

	// patchesDir contains one directory per organization.
	patchesDir = "patches"
	// versionsFile pins the Talos release of the overlays of an
	// organization.
	versionsFile = "talos.json"
	// goModFile and goSumFile are the files of an installer module or the
	// root module that an upgrade changes.
	goModFile = "go.mod"
	goSumFile = "go.sum"
)

var (
	// ErrNotFound is returned if an organization pins no Talos release.
	ErrNotFound = errors.New("patches not found")
	// ErrUpToDate is returned if the patches already build against the
	// latest stable Talos release.
	ErrUpToDate = errors.New("patches are up to date")
	// ErrInvalidVersions is returned if a talos.json cannot be upgraded.
	ErrInvalidVersions = errors.New("invalid talos.json")
	// ErrNoRelease is returned if Talos has no stable release.
	ErrNoRelease = errors.New("no stable Talos release")
)

// ConfigurationSource provides consistent snapshots of the configuration repository.
type ConfigurationSource interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// ReleaseSource lists the released versions of a project.
type ReleaseSource interface {
	Versions(ctx context.Context, repository string) ([]string, error)
}

// PkgsSource returns the siderolabs/pkgs version that a Talos release is
// built from, see TalosPkgs.
type PkgsSource interface {
	PkgsVersion(ctx context.Context, talosVersion string) (string, error)
}

// ModuleUpgrader requires a module at a version in a Go module, computing
// its vendorHash with Upgrade or not with Require, see gomodule.Toolchain.
type ModuleUpgrader interface {
	Upgrade(ctx context.Context, src fs.FS, module, version string) (gomodule.Upgrade, error)
	Require(ctx context.Context, src fs.FS, module, version string) (gomodule.Upgrade, error)
}

// Versions is a talos.json: the Talos release that the overlays of an
// organization build against, the siderolabs/pkgs version that it is built
// from and the vendorHash of every installer module, keyed by its directory
// relative to the organization.
type Versions struct {
	TalosVersion string            `json:"talosVersion"`
	PkgsVersion  string            `json:"pkgsVersion"`
	VendorHashes map[string]string `json:"vendorHashes"`
}

// Status is the Talos release of the patches of an organization and the
// latest stable Talos release.
type Status struct {
	TalosVersion  string
	LatestVersion string
}

// Outdated reports whether a newer stable Talos release is out.
func (s Status) Outdated() bool {
	return semver.Compare(s.LatestVersion, s.TalosVersion) > 0
}

// Upgrade is the planned upgrade of the patches of an organization to a
// Talos release.
type Upgrade struct {
	// Organization is the directory of the patches under patches/.
	Organization string
	// Revision is the commit the upgrade is based on.
	Revision string
	// From and To are the talos.json before and after the upgrade.
	From Versions
	To   Versions
	// RootMachinery is the talos/pkg/machinery that the root module required
	// before the upgrade, or empty if the upgrade leaves it unchanged.
	RootMachinery string
	// Files maps the paths of the changed files to their new content.
	Files map[string][]byte
}

// Modules returns the installer modules of the upgrade, sorted.
func (u Upgrade) Modules() []string {
	return slices.Sorted(maps.Keys(u.To.VendorHashes))
}

// Service plans the upgrades of the patches.
type Service struct {
	config   ConfigurationSource
	releases ReleaseSource
	pkgs     PkgsSource
	modules  ModuleUpgrader
}

// NewService creates a service that reads the patches from config, looks
// up Talos releases in releases and their pkgs version in pkgs, and upgrades
// the installer modules with modules.
func NewService(config ConfigurationSource, releases ReleaseSource, pkgs PkgsSource,
	modules ModuleUpgrader,
) *Service {
	return &Service{config: config, releases: releases, pkgs: pkgs, modules: modules}
}

// Organizations returns the organizations under patches/ that pin a Talos
// release, sorted.
func (s *Service) Organizations(ctx context.Context) ([]string, error) {
	snapshot, err := s.config.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	matches, err := fs.Glob(snapshot.FS, path.Join(patchesDir, "*", versionsFile))
	if err != nil {
		return nil, fmt.Errorf("failed to find %s files: %w", versionsFile, err)
	}

	organizations := make([]string, 0, len(matches))
	for _, match := range matches {
		organizations = append(organizations, path.Base(path.Dir(match)))
	}

	slices.Sort(organizations)

	return organizations, nil
}

// Status returns the Talos release of the patches of organization and the
// latest stable one.
func (s *Service) Status(ctx context.Context, organization string) (Status, error) {
	snapshot, err := s.config.Snapshot(ctx)
	if err != nil {
		return Status{}, fmt.Errorf("failed to get configuration: %w", err)
	}

	versions, err := readVersions(snapshot.FS, organization)
	if err != nil {
		return Status{}, err
	}

	latest, err := s.latestTalos(ctx)
	if err != nil {
		return Status{}, err
	}

	return Status{TalosVersion: versions.TalosVersion, LatestVersion: latest}, nil
}

// PlanUpgrade plans the upgrade of the patches of organization to the latest
// stable Talos release: its talos.json pins the release, its pkgs version
// and the vendorHash of every installer module, which requires the
// talos/pkg/machinery of the release, as does the root module. It returns
// ErrUpToDate if no newer release is out.
func (s *Service) PlanUpgrade(ctx context.Context, organization string) (Upgrade, error) {
	snapshot, err := s.config.Snapshot(ctx)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to get configuration: %w", err)
	}

	from, err := readVersions(snapshot.FS, organization)
	if err != nil {
		return Upgrade{}, err
	}

	latest, err := s.latestTalos(ctx)
	if err != nil {
		return Upgrade{}, err
	}

	status := Status{TalosVersion: from.TalosVersion, LatestVersion: latest}
	if !status.Outdated() {
		return Upgrade{}, fmt.Errorf("%w: %s builds against Talos %s, the latest stable release",
			ErrUpToDate, organization, from.TalosVersion)
	}

	pkgsVersion, err := s.pkgs.PkgsVersion(ctx, latest)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to get pkgs version of Talos %s: %w", latest, err)
	}

	upgrade := Upgrade{
		Organization: organization,
		Revision:     snapshot.Revision.Commit,
		From:         from,
		To: Versions{
			TalosVersion: latest,
			PkgsVersion:  pkgsVersion,
			VendorHashes: make(map[string]string, len(from.VendorHashes)),
		},
		Files: make(map[string][]byte),
	}

	for _, dir := range slices.Sorted(maps.Keys(from.VendorHashes)) {
		err = s.upgradeModule(ctx, snapshot.FS, &upgrade, dir)
		if err != nil {
			return Upgrade{}, err
		}
	}

	err = s.upgradeRoot(ctx, snapshot.FS, &upgrade)
	if err != nil {
		return Upgrade{}, err
	}

	content, err := encodeVersions(upgrade.To)
	if err != nil {
		return Upgrade{}, err
	}

	upgrade.Files[versionsPath(organization)] = content

	return upgrade, nil
}

// upgradeModule requires the talos/pkg/machinery of upgrade.To in the
// installer module in dir and records its changed files and vendorHash.
func (s *Service) upgradeModule(ctx context.Context, fsys fs.FS, upgrade *Upgrade, dir string) error {
	moduleDir := path.Join(patchesDir, upgrade.Organization, dir)

	src, err := fs.Sub(fsys, moduleDir)
	if err != nil {
		return fmt.Errorf("failed to open installer module %s: %w", moduleDir, err)
	}

	result, err := s.modules.Upgrade(ctx, src, MachineryModule, upgrade.To.TalosVersion)
	if err != nil {
		return fmt.Errorf("failed to upgrade %s in %s: %w", MachineryModule, moduleDir, err)
	}

	upgrade.To.VendorHashes[dir] = result.VendorHash

	addChanged(upgrade.Files, fsys, moduleDir, result)

	return nil
}

// upgradeRoot requires the talos/pkg/machinery of upgrade.To in the root
// module, which up is built from, so that its compatibility matrix knows
// which upgrades the release supports. The root module is left unchanged if
// it does not require talos/pkg/machinery or already requires the release or
// a newer one.
func (s *Service) upgradeRoot(ctx context.Context, fsys fs.FS, upgrade *Upgrade) error {
	content, err := fs.ReadFile(fsys, goModFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("failed to read %s: %w", goModFile, err)
	}

	file, err := modfile.ParseLax(goModFile, content, nil)
	if err != nil {
		return fmt.Errorf("failed to parse %s: %w", goModFile, err)
	}

	current := ""

	for _, require := range file.Require {
		if require.Mod.Path == MachineryModule {
			current = require.Mod.Version
		}
	}

	if current == "" || semver.Compare(current, upgrade.To.TalosVersion) >= 0 {
		return nil
	}

	result, err := s.modules.Require(ctx, fsys, MachineryModule, upgrade.To.TalosVersion)
	if err != nil {
		return fmt.Errorf("failed to upgrade %s in the root module: %w", MachineryModule, err)
	}

	upgrade.RootMachinery = current

	addChanged(upgrade.Files, fsys, ".", result)

	return nil
}

// addChanged adds the go.mod and go.sum of the upgraded module in dir that
// differ from those in fsys to files.
func addChanged(files map[string][]byte, fsys fs.FS, dir string, result gomodule.Upgrade) {
	for name, content := range map[string][]byte{goModFile: result.GoMod, goSumFile: result.GoSum} {
		file := path.Join(dir, name)

		current, err := fs.ReadFile(fsys, file)
		if err == nil && bytes.Equal(current, content) {
			continue
		}

		files[file] = content
	}
}

// latestTalos returns the latest stable Talos release.
func (s *Service) latestTalos(ctx context.Context) (string, error) {
	tags, err := s.releases.Versions(ctx, TalosRepository)
	if err != nil {
		return "", fmt.Errorf("failed to list Talos releases: %w", err)
	}

	latest := latestRelease(tags)
	if latest == "" {
		return "", fmt.Errorf("%w in %s", ErrNoRelease, TalosRepository)
	}

	return latest, nil
}

// latestRelease returns the latest stable release among tags, or nothing if
// none is stable.
func latestRelease(tags []string) string {
	latest := ""

	for _, tag := range tags {
		candidate := "v" + strings.TrimPrefix(tag, "v")
		if !semver.IsValid(candidate) || semver.Prerelease(candidate) != "" || semver.Build(candidate) != "" {
			continue
		}

		if latest == "" || semver.Compare(candidate, latest) > 0 {
			latest = candidate
		}
	}

	return latest
}

// versionsPath returns the path of the talos.json of organization.
func versionsPath(organization string) string {
	return path.Join(patchesDir, organization, versionsFile)
}

// readVersions reads and validates the talos.json of organization.
func readVersions(fsys fs.FS, organization string) (Versions, error) {
	if organization == "" || strings.Contains(organization, "/") || !fs.ValidPath(organization) {
		return Versions{}, fmt.Errorf("%w: %q is not an organization", ErrNotFound, organization)
	}

	content, err := fs.ReadFile(fsys, versionsPath(organization))
	if errors.Is(err, fs.ErrNotExist) {
		return Versions{}, fmt.Errorf("%w: %s has no %s", ErrNotFound, organization, versionsFile)
	}

	if err != nil {
		return Versions{}, fmt.Errorf("failed to read %s: %w", versionsPath(organization), err)
	}

	var versions Versions

	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()

	err = decoder.Decode(&versions)
	if err != nil {
		return Versions{}, fmt.Errorf("%w: %s: %w", ErrInvalidVersions, versionsPath(organization), err)
	}

	err = versions.validate()
	if err != nil {
		return Versions{}, fmt.Errorf("%s: %w", versionsPath(organization), err)
	}

	return versions, nil
}

// validate checks that the Talos release is a version and that the
// installer modules are directories below the organization.
func (v Versions) validate() error {
	if !semver.IsValid(v.TalosVersion) {
		return fmt.Errorf("%w: talosVersion %q is not a version", ErrInvalidVersions, v.TalosVersion)
	}

	for dir := range v.VendorHashes {
		if !fs.ValidPath(dir) || dir == "." {
			return fmt.Errorf("%w: vendorHashes key %q is not a directory", ErrInvalidVersions, dir)
		}
	}

	return nil
}

// encodeVersions encodes versions as talos.json is formatted.
func encodeVersions(versions Versions) ([]byte, error) {
	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")

	err := encoder.Encode(versions)
	if err != nil {
		return nil, fmt.Errorf("failed to encode %s: %w", versionsFile, err)
	}

	return buffer.Bytes(), nil
}
