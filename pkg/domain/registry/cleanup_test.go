package registry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// fsSource serves a configuration with the files of fsys.
type fsSource struct {
	fsys fs.FS
	err  error
}

func (s fsSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{
		FS:       s.fsys,
		Revision: configuration.Revision{Repository: gitURL, Commit: revision},
	}, s.err
}

// fakeVersions serves the versions of artifacts and records the IDs of the
// deleted versions in order.
type fakeVersions struct {
	versions map[string][]registry.Version
	// err fails every deletion.
	err error

	mu      sync.Mutex
	deleted []int64
}

func (f *fakeVersions) Load(context.Context) (*registry.State, error) {
	state := &registry.State{Owner: owner}

	for name := range f.versions {
		state.Packages = append(state.Packages, registry.Package{Name: name})
	}

	slices.SortFunc(state.Packages, func(a, b registry.Package) int { return strings.Compare(a.Name, b.Name) })

	return state, nil
}

func (f *fakeVersions) Versions(_ context.Context, name string) (*registry.VersionState, error) {
	return &registry.VersionState{Owner: owner, Versions: f.versions[name]}, nil
}

func (f *fakeVersions) DeleteVersion(_ context.Context, _, name string, versionID int64) error {
	if f.err != nil {
		return fmt.Errorf("failed to delete version %d of %s: %w", versionID, name, f.err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleted = append(f.deleted, versionID)

	return nil
}

// fakeManifests knows the manifests that artifacts reference by digest.
type fakeManifests map[string][]string

func (f fakeManifests) Children(_ context.Context, _, digest string) ([]string, error) {
	children, ok := f[digest]
	if !ok {
		return nil, errUnavailable
	}

	return children, nil
}

// cleanupVersions are the versions of images/up: two old multi-platform
// images, of which the second shares a platform with the newest one, a
// signature of the first, an old version that is deployed and the newest
// version. The untagged platforms are listed, too, like GitHub does.
//
// charts/dex has an old and a new version.
func cleanupVersions() map[string][]registry.Version {
	return map[string][]registry.Version{
		upImage: {
			version(4, 1*day, "0.4.0"),
			version(3, 20*day, "0.3.0"),
			version(2, 30*day, "0.2.0"),
			version(1, 40*day, "0.1.0"),
			version(11, 40*day),
			version(12, 40*day),
			version(21, 30*day),
			version(41, 1*day),
			version(99, 1*day),
			version(13, 40*day, referrer(digest(1))),
		},
		dexChart: {
			version(51, 1*day, "1.1.0"),
			version(50, 10*day, "1.0.0"),
		},
		axon: {
			version(60, 100*day, "v0.1.0"),
			version(61, 1*day, "v0.2.0"),
		},
	}
}

func cleanupManifests() fakeManifests {
	return fakeManifests{
		digest(1): {digest(11), digest(12)},
		digest(2): {digest(21), digest(99)},
		digest(3): {},
		digest(4): {digest(41), digest(99)},
	}
}

func cleanupFiles() fstest.MapFS {
	return fstest.MapFS{
		upValues: {Data: []byte(
			"image:\n  repository: ghcr.io/nicklasfrahm-dev/images/up\n  tag: 0.3.0\n")},
	}
}

func cleanupPolicies() []registry.CleanupPolicy {
	return []registry.CleanupPolicy{
		policy(imagesPolicy, registry.CleanupPolicySpec{Pattern: imagesPattern, OlderThan: 14}),
		policy("charts", registry.CleanupPolicySpec{Pattern: "charts/.*", KeepLatest: 1, DryRun: true}),
	}
}

// newCleanup creates a cleanup whose workflow runs in memory.
func newCleanup(store registry.CleanupStore, versions registry.VersionStore, manifests registry.ManifestSource,
	source registry.ConfigurationSource,
) *registry.Cleanup {
	cleanup := registry.NewCleanup(store, versions, manifests, source, nil, slog.New(slog.DiscardHandler))

	err := cleanup.Register(workflow.NewMemory())
	if err != nil {
		panic(err)
	}

	return cleanup
}

func TestCleanupApply(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}

	_, err := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()}).Apply(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	// Every deleted version is followed by its signature and the platforms
	// that no kept version references. 0.3.0 is deployed and 0.4.0 is new.
	want := []int64{1, 13, 11, 12, 2, 21}
	if !slices.Equal(versions.deleted, want) {
		t.Fatalf("deleted %v, want %v", versions.deleted, want)
	}

	checkCleanupRuns(t, store)
}

// checkCleanupRuns checks the runs of the policies of TestCleanupApply.
func checkCleanupRuns(t *testing.T, store *memoryPolicies) {
	t.Helper()

	images := store.lastRun(t, imagesPolicy)
	if images.Artifacts != 1 || images.Deleted != 2 || images.DryRun || len(images.Errors) > 0 {
		t.Fatalf("got run %+v of images", images)
	}

	var tags []string
	for _, version := range images.Versions {
		tags = append(tags, version.Tags...)
	}

	if !slices.Equal(tags, []string{"0.1.0", "0.2.0"}) {
		t.Fatalf("got versions %+v of images", images.Versions)
	}

	checkDryRun(t, store)
}

// checkDryRun checks the run of the charts policy of TestCleanupApply, which
// is a dry run.
func checkDryRun(t *testing.T, store *memoryPolicies) {
	t.Helper()

	charts := store.lastRun(t, "charts")
	if charts.Artifacts != 1 || charts.Deleted != 1 || !charts.DryRun || charts.Versions[0].Digest != digest(50) {
		t.Fatalf("got run %+v of charts", charts)
	}
}

func TestCleanupKeepsSharedManifestsIfUnknown(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}

	// The manifests of the newest version are unknown, so they may be
	// shared with the deleted ones.
	manifests := cleanupManifests()
	delete(manifests, digest(4))

	_, err := newCleanup(store, versions, manifests, fsSource{fsys: cleanupFiles()}).Apply(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	want := []int64{1, 13, 2}
	if !slices.Equal(versions.deleted, want) {
		t.Fatalf("deleted %v, want %v", versions.deleted, want)
	}
}

func TestCleanupGroupsFailures(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions(), err: errUnavailable}

	_, err := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()}).Apply(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	// Both versions fail for the same reason, which is reported once.
	run := store.lastRun(t, imagesPolicy)
	want := registry.CleanupError{Artifact: upImage, Message: errUnavailable.Error(), Versions: 2}

	if run.Deleted != 0 || len(run.Errors) != 1 || run.Errors[0] != want {
		t.Fatalf("got run %+v, want the error %+v", run, want)
	}
}

func TestCleanupErrorDecodesText(t *testing.T) {
	t.Parallel()

	var run registry.CleanupRun

	data := `{"errors":["images/up: failed",{"artifact":"charts/dex","message":"denied","versions":3}]}`

	err := json.Unmarshal([]byte(data), &run)
	if err != nil {
		t.Fatal(err)
	}

	want := []registry.CleanupError{
		{Message: "images/up: failed"},
		{Artifact: "charts/dex", Message: "denied", Versions: 3},
	}
	if !slices.Equal(run.Errors, want) {
		t.Fatalf("got errors %+v, want %+v", run.Errors, want)
	}
}

func TestCleanupWithoutConfiguration(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}

	// The runs report why nothing was deleted.
	_, err := newCleanup(store, versions, cleanupManifests(), fsSource{err: errUnavailable}).Apply(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	if len(versions.deleted) > 0 {
		t.Fatalf("deleted %v without knowing the deployed versions", versions.deleted)
	}

	if run := store.lastRun(t, imagesPolicy); len(run.Errors) == 0 || run.Deleted > 0 {
		t.Fatalf("got run %+v of images", run)
	}
}

func TestCleanupWithoutPolicies(t *testing.T) {
	t.Parallel()

	versions := &fakeVersions{versions: cleanupVersions()}

	_, err := newCleanup(newMemoryPolicies(), versions, cleanupManifests(), fsSource{err: errUnavailable}).
		Apply(t.Context(), "")
	if err != nil || len(versions.deleted) > 0 {
		t.Fatalf("got %v and deleted %v without policies", err, versions.deleted)
	}
}

func TestCleanupRunStopsWithContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		//nolint:contextcheck // Registering the workflows does not run them.
		cleanup := newCleanup(newMemoryPolicies(), &fakeVersions{}, fakeManifests{}, fsSource{})
		cleanup.Run(ctx, time.Hour, time.Millisecond)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cleanup did not stop")
	}
}

type policyRouterTest struct {
	name   string
	method string
	path   string
	body   string
	status int
	want   string
}

func policyRouterTests() []policyRouterTest {
	const (
		charts         = "/api/v1/cleanup-policies/charts"
		notFoundPolicy = "cleanup policy not found"
	)

	return []policyRouterTest{
		{
			name:   "set",
			method: http.MethodPut,
			path:   "/api/v1/cleanup-policies/images",
			body:   `{"spec":{"pattern":"images/.+","olderThan":2,"olderThanUnit":"Months","keepLatest":5}}`,
			status: http.StatusOK,
			want:   `"keepLatest":5`,
		},
		{
			name:   "set invalid",
			method: http.MethodPut,
			path:   "/api/v1/cleanup-policies/images",
			body:   `{"spec":{"pattern":"images/.+"}}`,
			status: http.StatusBadRequest,
			want:   "at least one of olderThan and keepLatest",
		},
		{name: "list", method: http.MethodGet, path: "/api/v1/cleanup-policies", status: http.StatusOK, want: `"charts"`},
		{name: "get", method: http.MethodGet, path: charts, status: http.StatusOK, want: `"dryRun":true`},
		{
			name:   "get missing",
			method: http.MethodGet,
			path:   "/api/v1/cleanup-policies/nope",
			status: http.StatusNotFound,
			want:   notFoundPolicy,
		},
		{name: "delete", method: http.MethodDelete, path: charts, status: http.StatusNoContent},
		{name: "runs", method: http.MethodGet, path: charts + "/runs", status: http.StatusOK, want: `"items":[]`},
		{
			name:   "runs of missing",
			method: http.MethodGet,
			path:   "/api/v1/cleanup-policies/nope/runs",
			status: http.StatusNotFound,
			want:   notFoundPolicy,
		},
		{
			name:   "delete missing",
			method: http.MethodDelete,
			path:   "/api/v1/cleanup-policies/nope",
			status: http.StatusNotFound,
			want:   notFoundPolicy,
		},
	}
}

func TestPolicyRouter(t *testing.T) {
	t.Parallel()

	for _, test := range policyRouterTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			policies := registry.NewPolicies(newMemoryPolicies(cleanupPolicies()...), slog.New(slog.DiscardHandler))
			mux := http.NewServeMux()
			registry.NewRouter(registry.Unconfigured{}, policies).Register(mux)

			req := httptest.NewRequestWithContext(t.Context(), test.method, test.path, strings.NewReader(test.body))
			req.Header.Set("Content-Type", "application/json")

			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, req)

			if recorder.Code != test.status || !strings.Contains(recorder.Body.String(), test.want) {
				t.Fatalf("got %d %s, want %d containing %q", recorder.Code, recorder.Body.String(), test.status, test.want)
			}
		})
	}
}

func TestPoliciesNotifySubscribers(t *testing.T) {
	t.Parallel()

	policies := registry.NewPolicies(newMemoryPolicies(), slog.New(slog.DiscardHandler))

	changes, unsubscribe := policies.Subscribe()
	defer unsubscribe()

	_, err := policies.Set(t.Context(), imagesPolicy, registry.CleanupPolicySpec{Pattern: imagesPattern, KeepLatest: 5})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-changes:
	case <-time.After(time.Second):
		t.Fatal("subscriber was not notified")
	}
}

// missingPolicy is the name of a policy that does not exist.
const missingPolicy = "nope"

func TestCleanupApplyPolicy(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}
	cleanup := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()})

	_, err := cleanup.Apply(t.Context(), "charts")
	if err != nil {
		t.Fatal(err)
	}

	// Only the charts policy ran, which is a dry run.
	if run := store.lastRun(t, "charts"); run.Deleted != 1 || len(versions.deleted) > 0 {
		t.Fatalf("got run %+v and deleted %v", run, versions.deleted)
	}

	if images, _ := store.GetPolicy(t.Context(), imagesPolicy); images.Status.LastRun != nil {
		t.Fatalf("images policy ran: %+v", images.Status.LastRun)
	}

	// A policy that was deleted meanwhile runs nothing.
	summary, err := cleanup.Apply(t.Context(), missingPolicy)
	if err != nil || summary.Deleted != 0 {
		t.Fatalf("got %+v and %v applying a missing policy", summary, err)
	}
}

// awaitDeleted waits until versions deleted the versions with the IDs.
func awaitDeleted(t *testing.T, versions *fakeVersions, want []int64) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		versions.mu.Lock()
		deleted := slices.Clone(versions.deleted)
		versions.mu.Unlock()

		if slices.Equal(deleted, want) {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("deleted %v, want %v", deleted, want)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestScheduleRunStartsCleanup(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}
	cleanup := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()})
	policies := registry.NewPolicies(store, slog.New(slog.DiscardHandler), registry.WithCleanup(cleanup))

	err := policies.ScheduleRun(t.Context(), imagesPolicy)
	if err != nil {
		t.Fatal(err)
	}

	awaitDeleted(t, versions, []int64{1, 13, 11, 12, 2, 21})
}

func TestCleanupRunsOncePerInterval(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}
	cleanup := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()})

	// Every check starts the cleanup of the interval, which only runs once.
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	cleanup.Run(ctx, 24*time.Hour, time.Millisecond)

	awaitDeleted(t, versions, []int64{1, 13, 11, 12, 2, 21})

	runs, err := store.ListRuns(t.Context(), imagesPolicy)
	if err != nil || len(runs) != 1 {
		t.Fatalf("got %d runs and %v, want one", len(runs), err)
	}
}

// schedulerFunc schedules runs of policies with a function.
type schedulerFunc func(ctx context.Context, name string) error

func (f schedulerFunc) Schedule(ctx context.Context, name string) error {
	return f(ctx, name)
}

func TestScheduleRun(t *testing.T) {
	t.Parallel()

	scheduled := registry.WithCleanup(schedulerFunc(func(context.Context, string) error { return nil }))

	tests := []struct {
		name   string
		opts   []registry.PolicyOption
		policy string
		status int
	}{
		{
			name:   "scheduled",
			opts:   []registry.PolicyOption{scheduled},
			policy: imagesPolicy,
			status: http.StatusAccepted,
		},
		{
			name:   "without cleanup",
			opts:   nil,
			policy: imagesPolicy,
			status: http.StatusServiceUnavailable,
		},
		{
			name:   "missing",
			opts:   []registry.PolicyOption{scheduled},
			policy: missingPolicy,
			status: http.StatusNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			policies := registry.NewPolicies(newMemoryPolicies(cleanupPolicies()...), slog.New(slog.DiscardHandler),
				test.opts...)
			mux := http.NewServeMux()
			registry.NewRouter(registry.Unconfigured{}, policies).Register(mux)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/v1/cleanup-policies/"+test.policy+"/runs", nil)
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, req)

			if recorder.Code != test.status {
				t.Fatalf("got %d %s, want %d", recorder.Code, recorder.Body.String(), test.status)
			}
		})
	}
}
