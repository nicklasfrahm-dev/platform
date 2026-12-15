package chart

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// chartFile is the name of the file that defines a chart.
const chartFile = "Chart.yaml"

var (
	// ErrUpToDate is returned if a chart has no dependency to upgrade.
	ErrUpToDate = errors.New("chart is up to date")
	// ErrInvalidVersion is returned if a version is not semantic versioning.
	ErrInvalidVersion = errors.New("invalid version")
	// ErrUnexpectedFormat is returned if a Chart.yaml cannot be edited.
	ErrUnexpectedFormat = errors.New("unexpected Chart.yaml format")
)

// Level is the part of a semantic version that changes in an upgrade.
type Level int

const (
	// Patch increments the patch version.
	Patch Level = iota
	// Minor increments the minor version and resets the patch version.
	Minor
	// Major increments the major version and resets the others.
	Major
)

// String implements fmt.Stringer.
func (l Level) String() string {
	switch l {
	case Major:
		return "major"
	case Minor:
		return "minor"
	case Patch:
		return "patch"
	}

	return strconv.Itoa(int(l))
}

// DependencyUpgrade is the upgrade of a single dependency.
type DependencyUpgrade struct {
	Name  string
	From  string
	To    string
	Level Level
}

// Upgrade upgrades all dependencies of a chart and bumps the chart's version
// by the largest change of any dependency.
type Upgrade struct {
	// Chart is the name of the chart directory.
	Chart string
	// File is the path of the Chart.yaml, relative to the repository root.
	File string
	// Revision is the commit the upgrade is based on.
	Revision string
	// Version and NewVersion are the versions of the chart.
	Version, NewVersion string
	// AppVersion and NewAppVersion are the app versions of the chart. They
	// only differ if the app version is the version of an upgraded dependency.
	AppVersion, NewAppVersion string
	// Level is the part of the chart version that is bumped.
	Level Level
	// Dependencies are the upgraded dependencies, in the order of the chart.
	Dependencies []DependencyUpgrade
	// Content is the upgraded Chart.yaml.
	Content []byte
}

// PlanUpgrade plans upgrading the dependencies of the chart in the directory
// with the given name to their latest upstream version: all of them, or only
// those named by only, unless it is empty.
func (s *Service) PlanUpgrade(ctx context.Context, name string, only []string) (Upgrade, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return Upgrade{}, err
	}

	for _, definition := range state.Charts {
		if path.Base(definition.Path) != name {
			continue
		}

		for _, wanted := range only {
			if !slices.ContainsFunc(definition.Dependencies, func(dep dependency) bool { return dep.Name == wanted }) {
				return Upgrade{}, fmt.Errorf("%w: %s has no dependency %s", ErrNotFound, name, wanted)
			}
		}

		upstream := s.resolve(ctx, []Definition{definition})

		return s.planUpgrade(definition, state.Revision.Commit, upstream, only)
	}

	return Upgrade{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

func (s *Service) planUpgrade(
	definition Definition,
	revision string,
	upstream map[dependencyKey]upstreamVersion,
	only []string,
) (Upgrade, error) {
	upgrade := Upgrade{
		Chart:         path.Base(definition.Path),
		File:          path.Join(definition.Path, chartFile),
		Revision:      revision,
		Version:       definition.Version,
		AppVersion:    definition.AppVersion,
		NewAppVersion: definition.AppVersion,
	}

	// Versions to write, by the index of the dependency.
	targets := make(map[int]string)

	for index, dep := range definition.Dependencies {
		latest, ok := s.outdated(dep, upstream, only)
		if !ok {
			continue
		}

		level, err := changeLevel(dep.Version, latest.version)
		if err != nil {
			return Upgrade{}, fmt.Errorf("failed to compare versions of %s: %w", dep.Name, err)
		}

		// Upstream may spell versions differently, such as v1.2.3 for 1.2.3.
		target := withPrefixOf(dep.Version, latest.version)

		upgrade.Dependencies = append(upgrade.Dependencies, DependencyUpgrade{
			Name:  dep.Name,
			From:  dep.Version,
			To:    target,
			Level: level,
		})
		upgrade.Level = max(upgrade.Level, level)
		targets[index] = target

		if strings.TrimPrefix(definition.AppVersion, "v") == strings.TrimPrefix(dep.Version, "v") {
			upgrade.NewAppVersion = withPrefixOf(definition.AppVersion, target)
		}
	}

	if len(upgrade.Dependencies) == 0 {
		return Upgrade{}, fmt.Errorf("%w: %s", ErrUpToDate, upgrade.Chart)
	}

	var err error

	upgrade.NewVersion, err = bump(definition.Version, upgrade.Level)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to bump version of %s: %w", upgrade.Chart, err)
	}

	upgrade.Content, err = rewrite(definition.Source, upgrade.NewVersion, upgrade.NewAppVersion, targets)
	if err != nil {
		return Upgrade{}, fmt.Errorf("failed to edit %s: %w", upgrade.File, err)
	}

	return upgrade, nil
}

// outdated returns the latest upstream version of a dependency, if it is
// newer and only names the dependency or is empty.
func (s *Service) outdated(
	dep dependency,
	upstream map[dependencyKey]upstreamVersion,
	only []string,
) (upstreamVersion, bool) {
	if len(only) > 0 && !slices.Contains(only, dep.Name) {
		return upstreamVersion{}, false
	}

	latest := upstream[dependencyKey{repository: dep.Repository, chart: dep.Name}]

	return latest, latest.err == nil && s.newer(latest.version, dep.Version)
}

// withPrefixOf spells version like current: with a "v" prefix if and only if
// current has one. Helm ignores the prefix when it resolves dependencies, so
// only the spelling of the repository is kept.
func withPrefixOf(current, version string) string {
	trimmed := strings.TrimPrefix(version, "v")
	if strings.HasPrefix(current, "v") {
		return "v" + trimmed
	}

	return trimmed
}

// semanticVersion is the release part of a semantic version.
type semanticVersion [3]int

// parseVersion parses the release part of a semantic version, such as
// v1.2.3, and ignores pre-release and build metadata.
func parseVersion(version string) (semanticVersion, error) {
	release := strings.TrimPrefix(version, "v")
	if i := strings.IndexAny(release, "-+_"); i >= 0 {
		release = release[:i]
	}

	parts := strings.Split(release, ".")
	if len(parts) != len(semanticVersion{}) {
		return semanticVersion{}, fmt.Errorf("%w: %q", ErrInvalidVersion, version)
	}

	var parsed semanticVersion

	for index, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return semanticVersion{}, fmt.Errorf("%w: %q", ErrInvalidVersion, version)
		}

		parsed[index] = number
	}

	return parsed, nil
}

// changeLevel returns the most significant part that differs between two
// versions. Versions that only differ in pre-release or build metadata are
// patches.
func changeLevel(current, latest string) (Level, error) {
	old, err := parseVersion(current)
	if err != nil {
		return Patch, err
	}

	updated, err := parseVersion(latest)
	if err != nil {
		return Patch, err
	}

	switch {
	case old[0] != updated[0]:
		return Major, nil
	case old[1] != updated[1]:
		return Minor, nil
	default:
		return Patch, nil
	}
}

// bump increments the given part of a version and resets the less
// significant ones. Pre-release and build metadata are dropped.
func bump(version string, level Level) (string, error) {
	parsed, err := parseVersion(version)
	if err != nil {
		return "", err
	}

	switch level {
	case Major:
		parsed = semanticVersion{parsed[0] + 1, 0, 0}
	case Minor:
		parsed = semanticVersion{parsed[0], parsed[1] + 1, 0}
	case Patch:
		parsed = semanticVersion{parsed[0], parsed[1], parsed[2] + 1}
	}

	prefix := ""
	if strings.HasPrefix(version, "v") {
		prefix = "v"
	}

	return fmt.Sprintf("%s%d.%d.%d", prefix, parsed[0], parsed[1], parsed[2]), nil
}

// replacement replaces the scalar value of a node.
type replacement struct {
	node  *yaml.Node
	value string
}

// rewrite sets the versions in a Chart.yaml. Only the values themselves are
// replaced, so that comments, quotes and indentation are kept.
func rewrite(source []byte, version, appVersion string, dependencies map[int]string) ([]byte, error) {
	var document yaml.Node

	err := yaml.Unmarshal(source, &document)
	if err != nil {
		return nil, fmt.Errorf("failed to parse: %w", err)
	}

	if document.Kind != yaml.DocumentNode || len(document.Content) == 0 {
		return nil, fmt.Errorf("%w: empty document", ErrUnexpectedFormat)
	}

	root := document.Content[0]

	versionNode := mappingValue(root, "version")
	if versionNode == nil {
		return nil, fmt.Errorf("%w: missing version", ErrUnexpectedFormat)
	}

	replacements := []replacement{{node: versionNode, value: version}}

	if appVersionNode := mappingValue(root, "appVersion"); appVersionNode != nil && appVersionNode.Value != appVersion {
		replacements = append(replacements, replacement{node: appVersionNode, value: appVersion})
	}

	dependencyReplacements, err := dependencyVersions(mappingValue(root, "dependencies"), dependencies)
	if err != nil {
		return nil, err
	}

	return replaceScalars(source, append(replacements, dependencyReplacements...))
}

// SetValue sets the scalar at the given path of mapping keys in a YAML
// document, such as chart.tag in a release file. Only the value itself is
// replaced, so that comments, quotes and indentation are kept.
func SetValue(source []byte, keys []string, value string) ([]byte, error) {
	node, err := scalar(source, keys)
	if err != nil {
		return nil, err
	}

	return replaceScalars(source, []replacement{{node: node, value: value}})
}

// Value returns the scalar at the given path of mapping keys in a YAML
// document, such as chart.tag in a release file.
func Value(source []byte, keys []string) (string, error) {
	node, err := scalar(source, keys)
	if err != nil {
		return "", err
	}

	return node.Value, nil
}

// scalar returns the scalar node at the given path of mapping keys in a YAML
// document.
func scalar(source []byte, keys []string) (*yaml.Node, error) {
	var document yaml.Node

	err := yaml.Unmarshal(source, &document)
	if err != nil {
		return nil, fmt.Errorf("failed to parse: %w", err)
	}

	if document.Kind != yaml.DocumentNode || len(document.Content) == 0 {
		return nil, fmt.Errorf("%w: empty document", ErrUnexpectedFormat)
	}

	node := document.Content[0]
	for _, key := range keys {
		node = mappingValue(node, key)
		if node == nil {
			return nil, fmt.Errorf("%w: missing %s", ErrUnexpectedFormat, strings.Join(keys, "."))
		}
	}

	if node.Kind != yaml.ScalarNode {
		return nil, fmt.Errorf("%w: %s is not a scalar", ErrUnexpectedFormat, strings.Join(keys, "."))
	}

	return node, nil
}

// dependencyVersions replaces the versions of the dependencies at the given
// indices of the dependencies node.
func dependencyVersions(dependencyNodes *yaml.Node, dependencies map[int]string) ([]replacement, error) {
	replacements := make([]replacement, 0, len(dependencies))

	for index, target := range dependencies {
		if dependencyNodes == nil || dependencyNodes.Kind != yaml.SequenceNode || index >= len(dependencyNodes.Content) {
			return nil, fmt.Errorf("%w: missing dependency %d", ErrUnexpectedFormat, index)
		}

		node := mappingValue(dependencyNodes.Content[index], "version")
		if node == nil {
			return nil, fmt.Errorf("%w: missing version of dependency %d", ErrUnexpectedFormat, index)
		}

		replacements = append(replacements, replacement{node: node, value: target})
	}

	return replacements, nil
}

// mappingValue returns the value of a key of a mapping node, or nil.
func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping.Kind != yaml.MappingNode {
		return nil
	}

	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}

	return nil
}

// replaceScalars replaces scalar values at the positions of their nodes,
// keeping their quotes.
func replaceScalars(source []byte, replacements []replacement) ([]byte, error) {
	lines := bytes.SplitAfter(source, []byte("\n"))

	// Replace from the end of a line, so that earlier columns stay valid.
	slices.SortFunc(replacements, func(a, b replacement) int {
		return cmp.Or(cmp.Compare(a.node.Line, b.node.Line), cmp.Compare(b.node.Column, a.node.Column))
	})

	for _, edit := range replacements {
		index := edit.node.Line - 1
		if index < 0 || index >= len(lines) {
			return nil, fmt.Errorf("%w: line %d out of range", ErrUnexpectedFormat, edit.node.Line)
		}

		line, err := replaceScalar([]rune(string(lines[index])), edit)
		if err != nil {
			return nil, err
		}

		lines[index] = []byte(string(line))
	}

	return bytes.Join(lines, nil), nil
}

func replaceScalar(line []rune, edit replacement) ([]rune, error) {
	quote := ""
	node := edit.node

	switch node.Style {
	case 0:
	case yaml.DoubleQuotedStyle:
		quote = `"`
	case yaml.SingleQuotedStyle:
		quote = "'"
	case yaml.TaggedStyle, yaml.LiteralStyle, yaml.FoldedStyle, yaml.FlowStyle:
		return nil, fmt.Errorf("%w: unsupported style of %q on line %d", ErrUnexpectedFormat, node.Value, node.Line)
	}

	old := []rune(quote + node.Value + quote)
	start := node.Column - 1

	if start < 0 || start+len(old) > len(line) || string(line[start:start+len(old)]) != string(old) {
		return nil, fmt.Errorf("%w: %q not found on line %d", ErrUnexpectedFormat, node.Value, node.Line)
	}

	updated := make([]rune, 0, len(line)-len(old)+len(edit.value)+2*len(quote))
	updated = append(updated, line[:start]...)
	updated = append(updated, []rune(quote+edit.value+quote)...)
	updated = append(updated, line[start+len(old):]...)

	return updated, nil
}
