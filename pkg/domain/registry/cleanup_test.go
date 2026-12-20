package registry_test

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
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

func newCleanup(store registry.CleanupStore, versions registry.VersionStore, manifests registry.ManifestSource,
	source registry.ConfigurationSource,
) *registry.Cleanup {
	return registry.NewCleanup(store, versions, manifests, source, nil, slog.New(slog.DiscardHandler))
}

func TestCleanupApply(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}

	err := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()}).Apply(t.Context())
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

	err := newCleanup(store, versions, manifests, fsSource{fsys: cleanupFiles()}).Apply(t.Context())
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

	err := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()}).Apply(t.Context())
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

	err := newCleanup(store, versions, cleanupManifests(), fsSource{err: errUnavailable}).Apply(t.Context())
	if err == nil {
		t.Fatal("got no error without configuration")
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

	err := newCleanup(newMemoryPolicies(), versions, cleanupManifests(), fsSource{err: errUnavailable}).
		Apply(t.Context())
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

		newCleanup(newMemoryPolicies(), &fakeVersions{}, fakeManifests{}, fsSource{}).Run(ctx, time.Hour, time.Millisecond)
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

// recordingPublisher records the events it publishes.
type recordingPublisher struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *recordingPublisher) Publish(_ context.Context, events ...event.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.events = append(p.events, events...)

	return nil
}

func TestCleanupApplyPolicy(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}
	cleanup := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()})

	err := cleanup.ApplyPolicy(t.Context(), "charts")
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

	err = cleanup.ApplyPolicy(t.Context(), missingPolicy)
	if !errors.Is(err, registry.ErrPolicyNotFound) {
		t.Fatalf("got %v applying a missing policy", err)
	}

	store.busy = true

	err = cleanup.ApplyPolicy(t.Context(), "charts")
	if !errors.Is(err, registry.ErrCleanupBusy) {
		t.Fatalf("got %v while another replica cleans up", err)
	}
}

func TestCleanupHandleRequested(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}
	cleanup := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()})

	publisher := &recordingPublisher{}
	policies := registry.NewPolicies(store, slog.New(slog.DiscardHandler),
		registry.WithPolicyPublisher(publisher), registry.WithCleanup())

	err := policies.ScheduleRun(t.Context(), imagesPolicy)
	if err != nil {
		t.Fatal(err)
	}

	if len(publisher.events) != 1 || publisher.events[0].Type() != registry.EventCleanupRequested ||
		publisher.events[0].Subject() != imagesPolicy {
		t.Fatalf("got events %v", publisher.events)
	}

	err = cleanup.HandleRequested(t.Context(), publisher.events[0])
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(versions.deleted, []int64{1, 13, 11, 12, 2, 21}) {
		t.Fatalf("deleted %v", versions.deleted)
	}

	// A request for a policy that was deleted meanwhile is done.
	err = store.DeletePolicy(t.Context(), imagesPolicy)
	if err != nil {
		t.Fatal(err)
	}

	err = cleanup.HandleRequested(t.Context(), publisher.events[0])
	if err != nil {
		t.Fatalf("got %v for a deleted policy", err)
	}
}

func TestScheduleRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		opts   []registry.PolicyOption
		policy string
		status int
	}{
		{
			name:   "scheduled",
			opts:   []registry.PolicyOption{registry.WithPolicyPublisher(&recordingPublisher{}), registry.WithCleanup()},
			policy: imagesPolicy,
			status: http.StatusAccepted,
		},
		{
			name:   "without cleanup",
			opts:   []registry.PolicyOption{registry.WithPolicyPublisher(&recordingPublisher{})},
			policy: imagesPolicy,
			status: http.StatusServiceUnavailable,
		},
		{
			name:   "missing",
			opts:   []registry.PolicyOption{registry.WithPolicyPublisher(&recordingPublisher{}), registry.WithCleanup()},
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
