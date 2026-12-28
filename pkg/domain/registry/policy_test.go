package registry_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	owner         = "nicklasfrahm-dev"
	day           = 24 * time.Hour
	imagesPolicy  = "images"
	imagesPattern = "images/.*"
	axonImage     = "images/axon"
	// upValues is the base value file of the service up.
	upValues = "deploy/services/up/00-base.yml"
)

// now returns the time the policies are applied at in tests.
func now() time.Time {
	return time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
}

// digest returns a valid digest that is derived from n.
func digest(n int) string {
	return fmt.Sprintf("sha256:%064x", n)
}

// referrer returns the tag of a signature of the version with digest.
func referrer(digest string) string {
	return "sha256-" + digest[len("sha256:"):] + ".sig"
}

// version returns a version with the digest of n that was pushed age ago.
func version(n int, age time.Duration, tags ...string) registry.Version {
	version := registry.Version{ID: int64(n), Name: digest(n), CreatedAt: now().Add(-age)}
	version.Metadata.Container.Tags = tags

	return version
}

func digests(versions []registry.Version) []string {
	names := make([]string, 0, len(versions))
	for _, version := range versions {
		names = append(names, version.Name)
	}

	return names
}

func TestValidatePolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		policy string
		spec   registry.CleanupPolicySpec
		valid  bool
	}{
		{
			name:   "age",
			policy: imagesPolicy,
			spec:   registry.CleanupPolicySpec{Pattern: imagesPattern, OlderThan: 14},
			valid:  true,
		},
		{
			name:   "count",
			policy: imagesPolicy,
			spec:   registry.CleanupPolicySpec{Pattern: imagesPattern, KeepLatest: 5},
			valid:  true,
		},
		{name: "no condition", policy: imagesPolicy, spec: registry.CleanupPolicySpec{Pattern: imagesPattern}},
		{name: "no pattern", policy: imagesPolicy, spec: registry.CleanupPolicySpec{KeepLatest: 5}},
		{name: "invalid pattern", policy: imagesPolicy, spec: registry.CleanupPolicySpec{Pattern: "(", KeepLatest: 5}},
		{
			name:   "negative",
			policy: imagesPolicy,
			spec:   registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: -1, OlderThan: 1},
		},
		{name: "invalid name", policy: "Images", spec: registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: 5}},
		{name: "empty name", policy: "", spec: registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: 5}},
		{name: "reserved name", policy: "new", spec: registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: 5}},
		{
			name:   "unknown unit",
			policy: imagesPolicy,
			spec:   registry.CleanupPolicySpec{Pattern: ".*", OlderThan: 2, OlderThanUnit: "Weeks"},
		},
		{
			name:   "long display name",
			policy: imagesPolicy,
			spec:   registry.CleanupPolicySpec{DisplayName: strings.Repeat("ä", 101), Pattern: ".*", KeepLatest: 5},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := registry.ValidatePolicy(test.policy, test.spec)
			if (err == nil) != test.valid || (err != nil && !errors.Is(err, registry.ErrInvalidPolicy)) {
				t.Fatalf("got %v, want valid %t", err, test.valid)
			}
		})
	}
}

func TestPolicyName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		displayName string
		want        string
	}{
		{displayName: "Images older than two weeks", want: "images-older-than-two-weeks"},
		{displayName: "  Charts: keep 5!  ", want: "charts-keep-5"},
		{displayName: "Größe der Bilder", want: "groesse-der-bilder"},
		{displayName: "Café crème", want: "cafe-creme"},
		{displayName: "!!!", want: "policy"},
		{displayName: strings.Repeat("a", 60) + " bcdef", want: strings.Repeat("a", 60) + "-bc"},
		{displayName: strings.Repeat("a", 62) + " b", want: strings.Repeat("a", 62)},
	}

	for _, test := range tests {
		t.Run(test.displayName, func(t *testing.T) {
			t.Parallel()

			got := registry.PolicyName(test.displayName)
			valid := registry.ValidatePolicy(got, registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: 1})

			if got != test.want || valid != nil {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestBefore(t *testing.T) {
	t.Parallel()

	endOfMarch := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		from   time.Time
		amount int
		unit   registry.AgeUnit
		want   time.Time
	}{
		{name: "hours", from: now(), amount: 36, unit: registry.AgeUnitHours, want: now().Add(-36 * time.Hour)},
		{name: "days", from: now(), amount: 14, unit: registry.AgeUnitDays, want: now().AddDate(0, 0, -14)},
		{name: "days by default", from: now(), amount: 14, want: now().AddDate(0, 0, -14)},
		{name: "months", from: now(), amount: 2, unit: registry.AgeUnitMonths, want: now().AddDate(0, -2, 0)},
		// Go normalizes February 31 to March 3.
		{name: "month end", from: endOfMarch, amount: 1, unit: registry.AgeUnitMonths, want: endOfMarch.AddDate(0, -1, 0)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := registry.Before(test.from, test.amount, test.unit); !got.Equal(test.want) {
				t.Fatalf("got %s, want %s", got, test.want)
			}
		})
	}
}

func TestMatches(t *testing.T) {
	t.Parallel()

	spec := registry.CleanupPolicySpec{Pattern: imagesPattern}

	if !registry.Matches(spec, "images/up") {
		t.Fatal("images/.* does not match images/up")
	}

	// Patterns match the whole name.
	if registry.Matches(spec, "charts/images/up") {
		t.Fatal("images/.* matches charts/images/up")
	}
}

// planVersions are the versions of an artifact, newest first: a prerelease,
// the latest stable release, older releases, a platform and a signature.
func planVersions() []registry.Version {
	return []registry.Version{
		version(5, 1*day, "2.0.0-rc.1"),
		version(4, 5*day, "1.3.0"),
		version(3, 20*day, "1.2.0"),
		version(2, 30*day, "1.1.0"),
		version(1, 40*day, "1.0.0"),
		version(6, 50*day),
		version(7, 50*day, referrer(digest(1))),
	}
}

// deployedTags returns whether a version has any of the tags.
func deployedTags(tags ...string) func(registry.Version) bool {
	return func(version registry.Version) bool {
		return slices.ContainsFunc(version.Metadata.Container.Tags, func(tag string) bool {
			return slices.Contains(tags, tag)
		})
	}
}

type planTest struct {
	name     string
	spec     registry.CleanupPolicySpec
	deployed []string
	want     []string
}

func planTests() []planTest {
	return []planTest{
		{
			name: "keep latest",
			spec: registry.CleanupPolicySpec{KeepLatest: 2},
			want: []string{digest(1), digest(2), digest(3)},
		},
		{
			name: "older than keeps the latest stable release and the newest version",
			spec: registry.CleanupPolicySpec{OlderThan: 14},
			want: []string{digest(1), digest(2), digest(3)},
		},
		{
			name: "both",
			spec: registry.CleanupPolicySpec{OlderThan: 25, KeepLatest: 1},
			want: []string{digest(1), digest(2)},
		},
		{
			name:     "deployed",
			spec:     registry.CleanupPolicySpec{KeepLatest: 2},
			deployed: []string{"1.1.0"},
			want:     []string{digest(1), digest(3)},
		},
		{
			name:     "include deployed",
			spec:     registry.CleanupPolicySpec{KeepLatest: 1, IncludeDeployed: true},
			deployed: []string{"1.1.0"},
			want:     []string{digest(1), digest(2), digest(3), digest(4)},
		},
		{
			name: "everything kept",
			spec: registry.CleanupPolicySpec{KeepLatest: 10},
		},
		{
			name: "older than hours",
			spec: registry.CleanupPolicySpec{OlderThan: 100, OlderThanUnit: registry.AgeUnitHours},
			want: []string{digest(1), digest(2), digest(3)},
		},
		{
			name: "older than months",
			spec: registry.CleanupPolicySpec{OlderThan: 1, OlderThanUnit: registry.AgeUnitMonths, IncludeDeployed: true},
			want: []string{digest(1), digest(2)},
		},
		{
			name: "newest is always kept",
			spec: registry.CleanupPolicySpec{OlderThan: 1, IncludeDeployed: true},
			want: []string{digest(1), digest(2), digest(3), digest(4)},
		},
	}
}

func TestPlan(t *testing.T) {
	t.Parallel()

	for _, test := range planTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := digests(registry.Plan(test.spec, planVersions(), deployedTags(test.deployed...), now()))
			if !slices.Equal(got, test.want) {
				t.Fatalf("got %v, want %v", got, test.want)
			}
		})
	}
}

func deployedFiles() fstest.MapFS {
	return fstest.MapFS{
		"deploy/clusters/prd-cph02/platform/up.yml": {Data: []byte("chart:\n  name: up\n  tag: 1.2.0\n")},
		upValues: {Data: []byte(
			"image:\n  repository: \"ghcr.io/nicklasfrahm-dev/images/up\"\n  tag: \"0.118.0\"\n")},
		"deploy/services/up/10-env-prd.yml": {Data: []byte("image:\n  tag: 0.119.0\n")},
		"deploy/services/redis/00-base.yml": {Data: []byte("image:\n  repository: docker.io/redis\n  tag: 9.9.9\n")},
		"charts/kraut/Chart.yaml": {Data: []byte("name: kraut\nversion: 0.3.0\nappVersion: \"0.5.0\"\n" +
			"dependencies:\n  - name: common\n    version: 1.0.0\n    repository: oci://ghcr.io/nicklasfrahm-dev/charts\n")},
		"charts/kraut/values.yaml": {Data: []byte(
			"image:\n  repository: ghcr.io/nicklasfrahm-dev/images/kraut\n  tag: \"\"\n  other: 7.7.7\n")},
		"charts/kraut/templates/deployment.yaml": {Data: []byte("image: {{ .Values.image.tag }}\n  - : [\n")},
		"deploy/services/axon/10-env-prd.yml": {Data: []byte("image: ghcr.io/nicklasfrahm-dev/images/axon:v1.0.0\n" +
			"sidecar: ghcr.io/nicklasfrahm-dev/images/axon@" + digest(42) + "\n")},
		"docs/README.md": {Data: []byte("docker pull ghcr.io/nicklasfrahm-dev/images/axon:v0.8.0\n")},
	}
}

func TestDeployedReferences(t *testing.T) {
	t.Parallel()

	tests := []struct {
		artifact string
		version  registry.Version
		want     bool
	}{
		{artifact: "charts/up", version: version(1, 0, "1.2.0"), want: true},
		{artifact: "charts/up", version: version(1, 0, "1.1.0")},
		{artifact: upImage, version: version(1, 0, "0.118.0"), want: true},
		// The tag of another value file of the service.
		{artifact: upImage, version: version(1, 0, "0.119.0"), want: true},
		// The tag of an image of another registry.
		{artifact: upImage, version: version(1, 0, "9.9.9")},
		{artifact: "charts/kraut", version: version(1, 0, "0.3.0"), want: true},
		{artifact: "images/kraut", version: version(1, 0, "0.5.0"), want: true},
		{artifact: "charts/common", version: version(1, 0, "1.0.0"), want: true},
		{artifact: axonImage, version: version(1, 0, "v1.0.0"), want: true},
		{artifact: axonImage, version: version(42, 0, "v0.9.0"), want: true},
		{artifact: axonImage, version: version(1, 0, "v0.9.0")},
		// Only mentioned by a file that is not YAML.
		{artifact: axonImage, version: version(1, 0, "v0.8.0")},
	}

	for _, test := range tests {
		t.Run(test.artifact+"/"+test.version.Name, func(t *testing.T) {
			t.Parallel()

			inUse, err := registry.InUse(deployedFiles(), owner, test.artifact)
			if err != nil {
				t.Fatal(err)
			}

			if got := inUse(test.version); got != test.want {
				t.Fatalf("%s %v in use: got %t, want %t", test.artifact, test.version.Metadata.Container.Tags, got, test.want)
			}
		})
	}
}

// memoryPolicies keeps cleanup policies in memory.
type memoryPolicies struct {
	mu       sync.Mutex
	policies map[string]registry.CleanupPolicy
	// runs are the runs of every policy, newest first.
	runs map[string][]registry.CleanupRun
	err  error
}

var _ registry.CleanupStore = (*memoryPolicies)(nil)

func newMemoryPolicies(policies ...registry.CleanupPolicy) *memoryPolicies {
	store := &memoryPolicies{
		policies: make(map[string]registry.CleanupPolicy),
		runs:     make(map[string][]registry.CleanupRun),
	}
	for _, policy := range policies {
		store.policies[policy.Metadata.Name] = policy
	}

	return store
}

func policy(name string, spec registry.CleanupPolicySpec) registry.CleanupPolicy {
	return registry.CleanupPolicy{
		APIVersion: meta.APIVersion,
		Kind:       registry.KindCleanupPolicy,
		Metadata:   meta.Object(name, ""),
		Spec:       spec,
	}
}

func (s *memoryPolicies) ListPolicies(context.Context) ([]registry.CleanupPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	policies := make([]registry.CleanupPolicy, 0, len(s.policies))
	for _, policy := range s.policies {
		policies = append(policies, policy)
	}

	registry.SortPolicies(policies)

	return policies, s.err
}

func (s *memoryPolicies) GetPolicy(_ context.Context, name string) (registry.CleanupPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	policy, ok := s.policies[name]
	if !ok {
		return registry.CleanupPolicy{}, fmt.Errorf("%w: %s", registry.ErrPolicyNotFound, name)
	}

	return policy, nil
}

func (s *memoryPolicies) SetPolicy(
	_ context.Context,
	name string,
	spec registry.CleanupPolicySpec,
) (registry.CleanupPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.policies[name]
	if !ok {
		stored = policy(name, spec)
		stored.Status.CreatedAt = now()
	}

	stored.Spec = spec
	stored.Status.UpdatedAt = now()
	s.policies[name] = stored

	return stored, nil
}

func (s *memoryPolicies) DeletePolicy(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.policies[name]; !ok {
		return fmt.Errorf("%w: %s", registry.ErrPolicyNotFound, name)
	}

	delete(s.policies, name)

	return nil
}

func (s *memoryPolicies) RecordRuns(_ context.Context, runs map[string]registry.CleanupRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for name, run := range runs {
		if stored, ok := s.policies[name]; ok {
			stored.Status.LastRun = &run
			s.policies[name] = stored
			// A run replaces the one that started at the same time, like the
			// run in progress that finished.
			runs := slices.DeleteFunc(slices.Clone(s.runs[name]), func(other registry.CleanupRun) bool {
				return other.StartedAt.Equal(run.StartedAt)
			})
			runs = append([]registry.CleanupRun{run}, runs...)
			s.runs[name] = runs[:min(len(runs), registry.MaxCleanupRuns)]
		}
	}

	return nil
}

func (s *memoryPolicies) ListRuns(_ context.Context, name string) ([]registry.CleanupRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.runs[name]), nil
}

func (s *memoryPolicies) ListAllRuns(context.Context) ([]registry.CleanupRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var all []registry.CleanupRun

	for name, runs := range s.runs {
		for _, run := range runs {
			run.Policy = name
			all = append(all, run)
		}
	}

	slices.SortFunc(all, func(a, b registry.CleanupRun) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), strings.Compare(a.Policy, b.Policy))
	})

	return all, nil
}

// lastRun returns the last run of a policy.
func (s *memoryPolicies) lastRun(t *testing.T, name string) registry.CleanupRun {
	t.Helper()

	stored, err := s.GetPolicy(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}

	if stored.Status.LastRun == nil {
		t.Fatalf("policy %s has no last run", name)
	}

	return *stored.Status.LastRun
}
