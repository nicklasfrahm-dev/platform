package registry_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
			spec:   registry.CleanupPolicySpec{Pattern: imagesPattern, OlderThanDays: 14},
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
			spec:   registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: -1, OlderThanDays: 1},
		},
		{name: "invalid name", policy: "Images", spec: registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: 5}},
		{name: "empty name", policy: "", spec: registry.CleanupPolicySpec{Pattern: ".*", KeepLatest: 5}},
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
			spec: registry.CleanupPolicySpec{OlderThanDays: 14},
			want: []string{digest(1), digest(2), digest(3)},
		},
		{
			name: "both",
			spec: registry.CleanupPolicySpec{OlderThanDays: 25, KeepLatest: 1},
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
			name: "newest is always kept",
			spec: registry.CleanupPolicySpec{OlderThanDays: 1, IncludeDeployed: true},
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
		"docs/README.md": {Data: []byte("docker pull ghcr.io/nicklasfrahm-dev/images/axon:v1.0.0\n" +
			"ghcr.io/nicklasfrahm-dev/images/axon@" + digest(42) + "\n")},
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
	err      error
}

var _ registry.CleanupStore = (*memoryPolicies)(nil)

func newMemoryPolicies(policies ...registry.CleanupPolicy) *memoryPolicies {
	store := &memoryPolicies{policies: make(map[string]registry.CleanupPolicy)}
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
		}
	}

	return nil
}

func (s *memoryPolicies) Exclusive(
	ctx context.Context,
	_ time.Duration,
	fn func(context.Context) error,
) (bool, error) {
	return true, fn(ctx)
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
