package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

const (
	// patchesDir holds the config patches of a cluster within its directory.
	patchesDir = "patches"
	// keyKubernetesVersion and keyTalosVersion pin the versions of a cluster
	// in its meta.yaml.
	keyKubernetesVersion = "kubernetesVersion"
	keyTalosVersion      = "talosVersion"
)

var (
	// ErrUpToDate is returned if a cluster has no upgrade step.
	ErrUpToDate = errors.New("no upgrade")
	// ErrInvalidMeta is returned if a version cannot be changed in a
	// meta.yaml, such as one that is not pinned.
	ErrInvalidMeta = errors.New("invalid meta.yaml")
)

// installerImage finds the installer images of a version in config patches,
// such as factory.talos.dev/installer/<schematic>:v1.14.7, as the value of an
// image key. The groups are the line up to the tag, the v prefix of the tag,
// the tag without it and the rest of the line.
var installerImage = regexp.MustCompile(`(?m)^(\s*image:\s*["']?(\S*installer\S*?)):` +
	`(v?)(\d+\.\d+\.\d+)(["']?\s*(?:#.*)?)$`)

// Upgrade is the change of the version of Kubernetes or Talos that a cluster
// pins, by one step.
type Upgrade struct {
	// Cluster is the directory of the cluster in clusters/.
	Cluster string
	// From and To are the versions, as pinned in the meta.yaml.
	From, To string
	// Revision is the commit the upgrade is planned on.
	Revision string
	// Files maps the changed files to their new content.
	Files map[string][]byte
	// Images are the installer images that are tagged with the new version.
	Images []ImageUpgrade
}

// ImageUpgrade is an installer image of a config patch that is tagged with
// the new version of Talos.
type ImageUpgrade struct {
	// File is the patch that references the image.
	File string
	// Repository is the image without its tag.
	Repository string
	// From and To are the tags.
	From, To string
}

// PlanKubernetesUpgrade plans the upgrade of the Kubernetes version of a
// cluster to the upgradeVersion of its status.
func (s *Service) PlanKubernetesUpgrade(ctx context.Context, name string) (Upgrade, error) {
	state, definition, err := s.definition(ctx, name)
	if err != nil {
		return Upgrade{}, err
	}

	cycles, err := s.lifecycles.Cycles(ctx, kubernetesProduct)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to read Kubernetes releases: %w", err)
	}

	step := kubernetesStep(cycles, definition.KubernetesVersion, definition.TalosVersion)
	if step == "" {
		return Upgrade{}, fmt.Errorf("%w: Kubernetes %s of %s has no newer release that Talos %s supports",
			ErrUpToDate, definition.KubernetesVersion, name, definition.TalosVersion)
	}

	return planMeta(state, definition, keyKubernetesVersion, definition.KubernetesVersion, step)
}

// PlanTalosUpgrade plans the upgrade of the Talos version of a cluster to the
// upgradeVersion of its status, which also tags the installer images of its
// config patches with it.
func (s *Service) PlanTalosUpgrade(ctx context.Context, name string) (Upgrade, error) {
	state, definition, err := s.definition(ctx, name)
	if err != nil {
		return Upgrade{}, err
	}

	tags, err := s.releases.Versions(ctx, TalosRepository)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to read Talos releases: %w", err)
	}

	step := talosStep(tags, definition.TalosVersion, definition.KubernetesVersion)
	if step == "" {
		return Upgrade{}, fmt.Errorf("%w: Talos %s of %s has no newer release that it can upgrade to and that "+
			"supports Kubernetes %s", ErrUpToDate, definition.TalosVersion, name, definition.KubernetesVersion)
	}

	upgrade, err := planMeta(state, definition, keyTalosVersion, definition.TalosVersion, step)
	if err != nil {
		return Upgrade{}, err
	}

	err = upgrade.tagInstallers(state.FS, definition.Dir)
	if err != nil {
		return Upgrade{}, err
	}

	return upgrade, nil
}

// definition returns the state and the meta.yaml of a cluster.
func (s *Service) definition(ctx context.Context, name string) (*State, Meta, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return nil, Meta{}, err
	}

	for _, definition := range state.Clusters {
		if definition.Dir == name {
			return state, definition, nil
		}
	}

	return nil, Meta{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// planMeta plans the change of the version of key in the meta.yaml of a
// cluster to step, written like the version it replaces, such as with a v.
func planMeta(state *State, definition Meta, key, from, step string) (Upgrade, error) {
	file := path.Join(clustersDir, definition.Dir, metaFile)

	source, err := fs.ReadFile(state.FS, file)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to read %s: %w", file, err)
	}

	version := withPrefixOf(from, step)

	content, err := replaceValue(source, key, version)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to update %s: %w", file, err)
	}

	return Upgrade{
		Cluster:  definition.Dir,
		From:     from,
		To:       version,
		Revision: state.Revision.Commit,
		Files:    map[string][]byte{file: content},
	}, nil
}

// tagInstallers tags the installer images of the config patches of a cluster
// that are tagged with the old version of Talos with the new one, keeping
// whether their tags start with a v.
func (u *Upgrade) tagInstallers(fsys fs.FS, dir string) error {
	oldTag, newTag := strings.TrimPrefix(u.From, "v"), strings.TrimPrefix(u.To, "v")

	patches, err := fs.Glob(fsys, path.Join(clustersDir, dir, patchesDir, "*.yaml"))
	if err != nil {
		return fmt.Errorf("failed to find patches: %w", err)
	}

	for _, file := range patches {
		source, err := fs.ReadFile(fsys, file)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", file, err)
		}

		content := installerImage.ReplaceAllFunc(source, func(line []byte) []byte {
			match := installerImage.FindSubmatch(line)
			if string(match[4]) != oldTag {
				return line
			}

			prefix := string(match[3])
			u.Images = append(u.Images, ImageUpgrade{
				File: file, Repository: string(match[2]), From: prefix + oldTag, To: prefix + newTag,
			})

			return []byte(string(match[1]) + ":" + prefix + newTag + string(match[5]))
		})

		if !bytes.Equal(content, source) {
			u.Files[file] = content
		}
	}

	return nil
}

// replaceValue replaces the scalar value of a top-level key of a YAML
// document in place, so that the rest of the document keeps its formatting.
func replaceValue(source []byte, key, value string) ([]byte, error) {
	var root yaml.Node

	err := yaml.Unmarshal(source, &root)
	if err != nil {
		return nil, fmt.Errorf("failed to parse: %w", err)
	}

	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: not a mapping", ErrInvalidMeta)
	}

	mapping := root.Content[0].Content

	for i := 0; i+1 < len(mapping); i += 2 {
		if mapping[i].Value != key {
			continue
		}

		node := mapping[i+1]
		if node.Kind != yaml.ScalarNode || node.Style != 0 {
			return nil, fmt.Errorf("%w: %s is not a plain scalar", ErrInvalidMeta, key)
		}

		lines := bytes.Split(source, []byte("\n"))
		line := lines[node.Line-1]
		start := node.Column - 1

		if !bytes.HasPrefix(line[start:], []byte(node.Value)) {
			return nil, fmt.Errorf("%w: %s is not where it was parsed", ErrInvalidMeta, key)
		}

		lines[node.Line-1] = slices.Concat(line[:start], []byte(value), line[start+len(node.Value):])

		return bytes.Join(lines, []byte("\n")), nil
	}

	return nil, fmt.Errorf("%w: %s is not pinned", ErrInvalidMeta, key)
}

// withPrefixOf writes version like current, with a leading v if current has
// one.
func withPrefixOf(current, version string) string {
	version = strings.TrimPrefix(version, "v")
	if strings.HasPrefix(current, "v") {
		return "v" + version
	}

	return version
}

// nextMinor returns the minor version after the one of a canonical version,
// such as v1.38 for v1.37.3.
func nextMinor(version string) string {
	major, minor, _ := strings.Cut(strings.TrimPrefix(semver.MajorMinor(version), "v"), ".")

	number, err := strconv.Atoi(minor)
	if err != nil {
		return ""
	}

	return "v" + major + "." + strconv.Itoa(number+1)
}

// parseTalos parses a Talos version for the compatibility matrix of Talos.
func parseTalos(version string) (*compatibility.TalosVersion, bool) {
	if version == "" {
		return nil, false
	}

	parsed, err := compatibility.ParseTalosVersion(&machine.VersionInfo{Tag: version})

	return parsed, err == nil
}

// supportedBy reports whether a Talos version supports a Kubernetes release,
// according to the compatibility matrix of Talos.
func supportedBy(kubernetes string, talos *compatibility.TalosVersion) bool {
	release, err := compatibility.ParseKubernetesVersion(kubernetes)

	return err == nil && release.SupportedWith(talos) == nil
}

// withinStep reports whether a canonical release is newer than version and
// of its minor version or the next one.
func withinStep(release, version string) bool {
	minor := semver.MajorMinor(release)

	return semver.IsValid(release) && semver.Compare(release, version) > 0 &&
		(minor == semver.MajorMinor(version) || minor == nextMinor(version))
}

// kubernetesStep returns the release that Kubernetes upgrades to next: the
// latest release of the next cycle, or else of the current one, that the
// Talos version supports, as Kubernetes is upgraded one minor version at a
// time. It is empty if there is none or compatibility is unknown.
func kubernetesStep(cycles []endoflife.Cycle, current, talos string) string {
	version := canonical(current)

	target, ok := parseTalos(talos)
	if current == "" || !ok || !semver.IsValid(version) {
		return ""
	}

	step := ""

	for _, cycle := range cycles {
		latest := canonical(cycle.Latest)
		if withinStep(latest, version) && supportedBy(cycle.Latest, target) &&
			(step == "" || semver.Compare(latest, canonical(step)) > 0) {
			step = cycle.Latest
		}
	}

	return step
}

// talosStep returns the release that Talos upgrades to next: the latest
// patch of the current minor version, or else of the next one, if Talos can
// upgrade to it and it supports the Kubernetes version, according to the
// compatibility matrix of Talos. It is empty otherwise. Without a pinned
// Kubernetes version, Talos runs its default one, which it supports.
func talosStep(tags []string, current, kubernetes string) string {
	version := canonical(current)

	host, valid := parseTalos(current)
	if !valid || !semver.IsValid(version) {
		return ""
	}

	step := nextTalos(tags, version)

	target, known := parseTalos(step)
	if !known || target.UpgradeableFrom(host) != nil || (kubernetes != "" && !supportedBy(kubernetes, target)) {
		return ""
	}

	return step
}

// nextTalos returns the latest patch of the minor version of a canonical
// Talos version among tags if it is newer, or else of the next minor version.
func nextTalos(tags []string, version string) string {
	_, step := latestReleases(tags, semver.MajorMinor(version))
	if semver.Compare(step, version) > 0 {
		return step
	}

	_, step = latestReleases(tags, nextMinor(version))

	return step
}
