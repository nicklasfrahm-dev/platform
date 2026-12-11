package task

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
)

const (
	// targetSeparator separates targets in their text form.
	targetSeparator = ","
	// keySeparator separates the service of a target from its key in its
	// text form.
	keySeparator = ":"
)

// ParseTargets parses targets in their text form: service[:key], separated
// by commas, such as cert-manager,envoy-gateway:image.tag. Whitespace around
// targets is ignored.
func ParseTargets(text string) ([]TaskTarget, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}

	parts := strings.Split(text, targetSeparator)
	targets := make([]TaskTarget, 0, len(parts))

	for _, part := range parts {
		serviceName, key, _ := strings.Cut(strings.TrimSpace(part), keySeparator)
		if serviceName == "" {
			return nil, fmt.Errorf("%w: target %q without service", ErrInvalid, part)
		}

		targets = append(targets, TaskTarget{Service: serviceName, Key: key})
	}

	return targets, nil
}

// FormatTargets returns the text form of targets, which ParseTargets parses.
func FormatTargets(targets []TaskTarget) string {
	parts := make([]string, 0, len(targets))

	for _, target := range targets {
		part := target.Service
		if target.Key != "" {
			part += keySeparator + target.Key
		}

		parts = append(parts, part)
	}

	return strings.Join(parts, targetSeparator)
}

// validateSpec checks that a task of a supported type can be created as
// specified.
func validateSpec(spec TaskSpec) error {
	switch spec.Type {
	case ChartUpgrade:
		if spec.Application != "" {
			return fmt.Errorf("%w: %s tasks have no application", ErrInvalid, spec.Type)
		}

		if len(spec.Targets) == 0 {
			return fmt.Errorf("%w: missing targets", ErrInvalid)
		}
	case ChartRelease:
		if spec.Application == "" {
			return fmt.Errorf("%w: missing application", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: unsupported type %q", ErrInvalid, spec.Type)
	}

	services := make(map[string]bool, len(spec.Targets))

	for _, target := range spec.Targets {
		if target.Service == "" {
			return fmt.Errorf("%w: target without service", ErrInvalid)
		}

		if services[target.Service] {
			return fmt.Errorf("%w: duplicate target %s", ErrInvalid, target.Service)
		}

		services[target.Service] = true
	}

	return nil
}

// normalized returns the targets of spec sorted by service, with the keys
// that their type defaults to set, so that equal specs are equal.
func normalized(spec TaskSpec) []TaskTarget {
	targets := slices.Clone(spec.Targets)

	for i := range targets {
		if spec.Type == ChartRelease {
			targets[i].Key = cmp.Or(targets[i].Key, service.DefaultReleaseKey)
		}
	}

	slices.SortFunc(targets, func(a, b TaskTarget) int { return cmp.Compare(a.Service, b.Service) })

	return targets
}

// specID identifies the change of a spec: equal specs have the same ID.
func specID(spec TaskSpec) string {
	return string(spec.Type) + "/" + spec.Application + "/" + FormatTargets(normalized(spec))
}

// Overlaps reports whether two specs change the same files, so that they
// must not be in progress at once: they are of the same type, release the
// same application, and share a target. A release without targets changes
// all instances of its application.
func Overlaps(spec, other TaskSpec) bool {
	if spec.Type != other.Type || spec.Application != other.Application {
		return false
	}

	if spec.Type == ChartRelease && (len(spec.Targets) == 0 || len(other.Targets) == 0) {
		return true
	}

	for _, target := range spec.Targets {
		if slices.ContainsFunc(other.Targets, func(t TaskTarget) bool { return t.Service == target.Service }) {
			return true
		}
	}

	return false
}
