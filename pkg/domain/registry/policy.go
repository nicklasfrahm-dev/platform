package registry

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

const (
	// KindCleanupPolicy is the kind of cleanup policies.
	KindCleanupPolicy = "CleanupPolicy"
	// KindCleanupPolicyList is the kind of lists of cleanup policies.
	KindCleanupPolicyList = "CleanupPolicyList"

	// maxPolicyName is the maximum length of the name of a policy, like a
	// Kubernetes label value.
	maxPolicyName = 63
	// maxCleanedVersions bounds the versions listed in the status of a policy.
	maxCleanedVersions = 100
	// hoursPerDay converts the age of policies to durations.
	hoursPerDay = 24
)

var (
	// ErrPolicyNotFound is returned if a cleanup policy does not exist.
	ErrPolicyNotFound = errors.New("cleanup policy not found")
	// ErrInvalidPolicy is returned if a cleanup policy cannot be applied.
	ErrInvalidPolicy = errors.New("invalid cleanup policy")

	// policyName matches valid names of policies: lower case letters, digits
	// and hyphens, starting and ending with a letter or digit.
	policyName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// ValidatePolicy reports why a policy with the given name and spec cannot be
// stored, wrapped in ErrInvalidPolicy.
func ValidatePolicy(name string, spec CleanupPolicySpec) error {
	if len(name) > maxPolicyName || !policyName.MatchString(name) {
		return fmt.Errorf("%w: name %q must consist of at most %d lower case letters, digits and hyphens "+
			"and start and end with a letter or digit", ErrInvalidPolicy, name, maxPolicyName)
	}

	if spec.Pattern == "" {
		return fmt.Errorf("%w: pattern must be set", ErrInvalidPolicy)
	}

	_, err := compilePattern(spec.Pattern)
	if err != nil {
		return fmt.Errorf("%w: pattern: %w", ErrInvalidPolicy, err)
	}

	if spec.OlderThanDays < 0 || spec.KeepLatest < 0 {
		return fmt.Errorf("%w: olderThanDays and keepLatest must not be negative", ErrInvalidPolicy)
	}

	// Without either, every version but the newest would be deleted, which is
	// more likely a mistake than intended.
	if spec.OlderThanDays == 0 && spec.KeepLatest == 0 {
		return fmt.Errorf("%w: at least one of olderThanDays and keepLatest must be set", ErrInvalidPolicy)
	}

	return nil
}

// compilePattern compiles the pattern of a policy, which must match the
// whole name of an artifact.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	compiled, err := regexp.Compile(`^(?:` + pattern + `)$`)
	if err != nil {
		return nil, fmt.Errorf("failed to compile pattern: %w", err)
	}

	return compiled, nil
}

// SortPolicies sorts policies in the order they are evaluated: by priority,
// lowest first, then by name.
func SortPolicies(policies []CleanupPolicy) {
	slices.SortFunc(policies, func(a, b CleanupPolicy) int {
		return cmp.Or(cmp.Compare(a.Spec.Priority, b.Spec.Priority), cmp.Compare(a.Metadata.Name, b.Metadata.Name))
	})
}

// rule is a policy with its compiled pattern.
type rule struct {
	name    string
	spec    CleanupPolicySpec
	pattern *regexp.Regexp
}

// rules are the policies in the order they are evaluated.
type rules []rule

// compileRules compiles policies in the order they are evaluated. Policies
// that cannot be applied are left out and reported.
func compileRules(policies []CleanupPolicy) (rules, map[string]error) {
	policies = slices.Clone(policies)
	SortPolicies(policies)

	compiled := make(rules, 0, len(policies))
	invalid := make(map[string]error)

	for _, policy := range policies {
		err := ValidatePolicy(policy.Metadata.Name, policy.Spec)
		if err != nil {
			invalid[policy.Metadata.Name] = err

			continue
		}

		pattern, _ := compilePattern(policy.Spec.Pattern)
		compiled = append(compiled, rule{name: policy.Metadata.Name, spec: policy.Spec, pattern: pattern})
	}

	return compiled, invalid
}

// match returns the first policy that matches the name of an artifact.
func (r rules) match(name string) (rule, bool) {
	for _, candidate := range r {
		if candidate.pattern.MatchString(name) {
			return candidate, true
		}
	}

	return rule{}, false
}

// Matches reports whether the pattern of a policy matches the name of an
// artifact. Invalid patterns match nothing.
func Matches(spec CleanupPolicySpec, name string) bool {
	pattern, err := compilePattern(spec.Pattern)

	return err == nil && pattern.MatchString(name)
}

// plan returns the tagged versions that a policy deletes, oldest first.
// Versions are kept if they are among the newest, which always includes the
// newest one, if they are not old enough, or if they are in use and the
// policy does not include versions in use. The latest stable release of an
// artifact is in use, too. Untagged versions are never planned, as they may
// be the platforms of a multi-platform image.
func plan(spec CleanupPolicySpec, versions []Version, inUse func(Version) bool, now time.Time) []Version {
	newest := taggedVersions(versions)
	latest := latestVersion(newest)
	keep := max(spec.KeepLatest, 1)
	cutoff := now.Add(-time.Duration(spec.OlderThanDays) * hoursPerDay * time.Hour)

	var deletions []Version

	for i, version := range newest {
		switch {
		case i < keep:
		case spec.OlderThanDays > 0 && version.CreatedAt.After(cutoff):
		case !spec.IncludeDeployed && (inUse(version) || hasTag(version, latest)):
		default:
			deletions = append(deletions, version)
		}
	}

	slices.Reverse(deletions)

	return deletions
}

// taggedVersions returns the versions that have tags other than referrer
// tags, newest first.
func taggedVersions(versions []Version) []Version {
	tagged := slices.DeleteFunc(slices.Clone(versions), func(version Version) bool {
		return len(releaseTags(version)) == 0
	})

	slices.SortStableFunc(tagged, func(a, b Version) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})

	return tagged
}

// releaseTags returns the tags of a version that are not referrer tags.
func releaseTags(version Version) []string {
	return slices.DeleteFunc(slices.Clone(version.Metadata.Container.Tags), referrerTag.MatchString)
}

// hasTag reports whether a version has a tag. An empty tag is never found.
func hasTag(version Version, tag string) bool {
	return tag != "" && slices.Contains(version.Metadata.Container.Tags, tag)
}

// cleanedVersion describes a version that a policy deleted.
func cleanedVersion(artifact string, version Version) CleanedVersion {
	return CleanedVersion{
		Artifact:  artifact,
		Digest:    version.Name,
		Tags:      releaseTags(version),
		CreatedAt: version.CreatedAt,
	}
}
