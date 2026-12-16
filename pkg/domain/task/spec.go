package task

import (
	"fmt"
	"slices"
	"strings"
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
	if !slices.Contains([]TaskType{ChartUpgrade, ChartRelease, TalosRollout, KubernetesUpgrade, TalosUpgrade}, spec.Type) {
		return fmt.Errorf("%w: unsupported type %q", ErrInvalid, spec.Type)
	}

	if spec.Application == "" {
		return fmt.Errorf("%w: missing application", ErrInvalid)
	}

	if spec.Type != ChartRelease && spec.Version != "" {
		return fmt.Errorf("%w: %s tasks have no version", ErrInvalid, spec.Type)
	}

	// A TalosRollout task rolls out its cluster as the served commit
	// specifies it, and the upgrades of a cluster change all of its nodes.
	if (spec.Type == TalosRollout || spec.Type == KubernetesUpgrade || spec.Type == TalosUpgrade) &&
		len(spec.Targets) > 0 {
		return fmt.Errorf("%w: %s tasks have no targets", ErrInvalid, spec.Type)
	}

	return validateTargets(spec)
}

// validateTargets checks that the targets of spec name distinct services,
// with keys only if its type has them.
func validateTargets(spec TaskSpec) error {
	services := make(map[string]bool, len(spec.Targets))

	for _, target := range spec.Targets {
		if target.Service == "" {
			return fmt.Errorf("%w: target without service", ErrInvalid)
		}

		if spec.Type == ChartUpgrade && target.Key != "" {
			return fmt.Errorf("%w: %s targets name dependencies without keys", ErrInvalid, spec.Type)
		}

		if services[target.Service] {
			return fmt.Errorf("%w: duplicate target %s", ErrInvalid, target.Service)
		}

		services[target.Service] = true
	}

	return nil
}

// specID identifies the binding of a spec: its type and application, of
// which only one task may be in progress at a time.
func specID(spec TaskSpec) string {
	return string(spec.Type) + "/" + spec.Application
}

// Overlaps reports whether two specs are bound to the same type and
// application, so that they must not be in progress at once.
func Overlaps(spec, other TaskSpec) bool {
	return specID(spec) == specID(other)
}
