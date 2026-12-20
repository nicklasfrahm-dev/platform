package registry

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// KindCleanupPolicy is the kind of cleanup policies.
	KindCleanupPolicy = "CleanupPolicy"
	// KindCleanupPolicyList is the kind of lists of cleanup policies.
	KindCleanupPolicyList = "CleanupPolicyList"
	// KindCleanupRunList is the kind of lists of runs of a cleanup policy.
	KindCleanupRunList = "CleanupRunList"

	// maxPolicyName is the maximum length of the name of a policy, like a
	// Kubernetes label value.
	maxPolicyName = 63
	// maxDisplayName is the maximum length of the display name of a policy.
	maxDisplayName = 100
	// defaultPolicyName names policies whose display name has no letters or
	// digits.
	defaultPolicyName = "policy"
	// reservedPolicyName is the path of the page that creates a policy in the
	// web interface, which no policy may be named.
	reservedPolicyName = "new"
	// maxCleanedVersions bounds the versions listed in the status of a policy.
	maxCleanedVersions = 100
)

var (
	// ErrPolicyNotFound is returned if a cleanup policy does not exist.
	ErrPolicyNotFound = errors.New("cleanup policy not found")
	// ErrInvalidPolicy is returned if a cleanup policy cannot be applied.
	ErrInvalidPolicy = errors.New("invalid cleanup policy")

	// policyName matches valid names of policies: lower case letters, digits
	// and hyphens, starting and ending with a letter or digit.
	policyName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// slugSeparators are the runs of characters that PolicyName replaces with
	// a hyphen.
	slugSeparators = regexp.MustCompile(`[^a-z0-9]+`)
)

// ValidatePolicy reports why a policy with the given name and spec cannot be
// stored, wrapped in ErrInvalidPolicy.
func ValidatePolicy(name string, spec CleanupPolicySpec) error {
	if len(name) > maxPolicyName || !policyName.MatchString(name) {
		return fmt.Errorf("%w: name %q must consist of at most %d lower case letters, digits and hyphens "+
			"and start and end with a letter or digit", ErrInvalidPolicy, name, maxPolicyName)
	}

	if name == reservedPolicyName {
		return fmt.Errorf("%w: name %q is reserved", ErrInvalidPolicy, name)
	}

	if utf8.RuneCountInString(spec.DisplayName) > maxDisplayName {
		return fmt.Errorf("%w: display name must be at most %d characters", ErrInvalidPolicy, maxDisplayName)
	}

	if spec.Pattern == "" {
		return fmt.Errorf("%w: pattern must be set", ErrInvalidPolicy)
	}

	_, err := compilePattern(spec.Pattern)
	if err != nil {
		return fmt.Errorf("%w: pattern: %w", ErrInvalidPolicy, err)
	}

	return validateConditions(spec)
}

// validateConditions reports why the conditions of a policy cannot be
// applied.
func validateConditions(spec CleanupPolicySpec) error {
	if spec.OlderThan < 0 || spec.KeepLatest < 0 {
		return fmt.Errorf("%w: olderThan and keepLatest must not be negative", ErrInvalidPolicy)
	}

	if spec.OlderThanUnit != "" && !spec.OlderThanUnit.Valid() {
		return fmt.Errorf("%w: olderThanUnit must be one of %s, %s and %s", ErrInvalidPolicy,
			AgeUnitHours, AgeUnitDays, AgeUnitMonths)
	}

	// Without either, every version but the newest would be deleted, which is
	// more likely a mistake than intended.
	if spec.OlderThan == 0 && spec.KeepLatest == 0 {
		return fmt.Errorf("%w: at least one of olderThan and keepLatest must be set", ErrInvalidPolicy)
	}

	return nil
}

// ReservedPolicyName reports whether no policy may be named name.
func ReservedPolicyName(name string) bool {
	return name == reservedPolicyName
}

// PolicyName derives the name of a policy from its display name: lower case
// letters and digits, with every other run of characters replaced by a
// hyphen, such as images-older-than-two-weeks. Letters with accents keep
// only their base letter if it is ASCII, and are dropped otherwise.
func PolicyName(displayName string) string {
	slug := slugSeparators.ReplaceAllString(strings.ToLower(foldASCII(displayName)), "-")
	slug = strings.Trim(slug, "-")

	if len(slug) > maxPolicyName {
		slug = strings.TrimRight(slug[:maxPolicyName], "-")
	}

	if slug == "" {
		return defaultPolicyName
	}

	return slug
}

// foldASCII replaces the letters of common Latin alphabets with their base
// letter, such as ä with a, and keeps all other characters.
func foldASCII(text string) string {
	return asciiFolds.Replace(text)
}

// asciiFolds are the replacements of foldASCII.
//
//nolint:gochecknoglobals // A fixed table, like a constant.
var asciiFolds = strings.NewReplacer(
	"ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue",
	"æ", "ae", "ø", "o", "å", "a", "Æ", "Ae", "Ø", "O", "Å", "A",
	"á", "a", "à", "a", "â", "a", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o",
	"ú", "u", "ù", "u", "û", "u", "ç", "c", "ñ", "n",
)

// PolicyTitle returns the display name of a policy, or its name if it has
// none.
func PolicyTitle(policy CleanupPolicy) string {
	if policy.Spec.DisplayName != "" {
		return policy.Spec.DisplayName
	}

	return policy.Metadata.Name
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
	cutoff := Before(now, spec.OlderThan, spec.OlderThanUnit)

	var deletions []Version

	for i, version := range newest {
		switch {
		case i < keep:
		case spec.OlderThan > 0 && version.CreatedAt.After(cutoff):
		case !spec.IncludeDeployed && (inUse(version) || hasTag(version, latest)):
		default:
			deletions = append(deletions, version)
		}
	}

	slices.Reverse(deletions)

	return deletions
}

// Before returns the time an amount of a unit before from. Days and months are
// calendar days and months, and an empty unit means days.
func Before(from time.Time, amount int, unit AgeUnit) time.Time {
	switch unit {
	case AgeUnitHours:
		return from.Add(-time.Duration(amount) * time.Hour)
	case AgeUnitMonths:
		return from.AddDate(0, -amount, 0)
	case AgeUnitDays:
	}

	return from.AddDate(0, 0, -amount)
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
