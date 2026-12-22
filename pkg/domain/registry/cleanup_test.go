package registry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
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

// fakeVersions serves the versions of artifacts and deletes them like the
// workflow, recording the IDs of the deleted versions in order.
type fakeVersions struct {
	versions map[string][]registry.Version
	// err keeps every version, as if GitHub refused to delete them.
	err error

	mu         sync.Mutex
	deleted    []int64
	dispatched []string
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

// DeleteVersions deletes the versions in order, like the workflow.
func (f *fakeVersions) DeleteVersions(_ context.Context, cleanup, _ string, ids []int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.dispatched = append(f.dispatched, cleanup)

	if f.err == nil {
		f.deleted = append(f.deleted, ids...)
	}

	return nil
}

func (f *fakeVersions) AwaitDeletion(_ context.Context, _, name string) (string, error) {
	return "https://github.com/runs/" + name, nil
}

func (f *fakeVersions) VersionExists(_ context.Context, _, _ string, id int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return !slices.Contains(f.deleted, id), nil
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

// newCleanup creates the executor of cleanups, without an index of the
// artifacts.
func newCleanup(store registry.CleanupStore, versions registry.VersionStore, manifests registry.ManifestSource,
	source registry.ConfigurationSource,
) *registry.Cleanup {
	return registry.NewCleanup(store, versions, manifests, nil, source, nil, slog.New(slog.DiscardHandler))
}

// fakeIndex records the refreshes of the artifacts, and how many versions
// were deleted by then.
type fakeIndex struct {
	versions  *fakeVersions
	refreshed []int
}

func (i *fakeIndex) Refresh(context.Context, time.Time) (bool, error) {
	i.versions.mu.Lock()
	defer i.versions.mu.Unlock()

	i.refreshed = append(i.refreshed, len(i.versions.deleted))

	return true, nil
}

// cleanupTask is the ID of the task that the cleanups of the tests run in.
const cleanupTask = "cleanup-task"

// apply applies the policies called names, or all without names, in a task
// in memory.
func apply(ctx context.Context, cleanup *registry.Cleanup, names ...string) error {
	spec := registry.CleanupSpec(names...)

	return cleanup.Apply(ctx, cleanupTask, spec, &recordingProgress{}) //nolint:wrapcheck // The tests compare it.
}

// recordingProgress records the steps that a cleanup starts and calls
// onStart, if set, before recording them.
type recordingProgress struct {
	started []int
	onStart func(index int)
}

func (p *recordingProgress) Start(_ workflow.Context, index int) error {
	if p.onStart != nil {
		p.onStart(index)
	}

	p.started = append(p.started, index)

	return nil
}

func (*recordingProgress) Drift(workflow.Context, int) error {
	return nil
}

func TestCleanupApply(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}

	err := apply(t.Context(), newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()}))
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
	if images.Artifacts != 1 || images.Deleted != 2 || images.DryRun || len(images.Errors) > 0 ||
		images.FinishedAt == nil || images.Task != cleanupTask {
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

	err := apply(t.Context(), newCleanup(store, versions, manifests, fsSource{fsys: cleanupFiles()}))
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

	err := apply(t.Context(), newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()}))
	if err != nil {
		t.Fatal(err)
	}

	// Both versions still exist after the workflow ran, which is reported
	// once, with the run of the artifact.
	run := store.lastRun(t, imagesPolicy)
	want := registry.CleanupError{
		Artifact: upImage,
		Message:  "GitHub did not delete the version, see https://github.com/runs/" + upImage,
		Versions: 2,
	}

	if run.Deleted != 0 || len(run.Errors) != 1 || run.Errors[0] != want {
		t.Fatalf("got run %+v, want the error %+v", run, want)
	}

	// The workflow was started once for the artifact, by the task of the
	// cleanup.
	if !slices.Equal(versions.dispatched, []string{cleanupTask}) {
		t.Fatalf("dispatched %v, want once for %s", versions.dispatched, cleanupTask)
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
	err := apply(t.Context(), newCleanup(store, versions, cleanupManifests(), fsSource{err: errUnavailable}))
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

	err := apply(t.Context(), newCleanup(newMemoryPolicies(), versions, cleanupManifests(), fsSource{err: errUnavailable}))
	if err != nil || len(versions.deleted) > 0 {
		t.Fatalf("got %v and deleted %v without policies", err, versions.deleted)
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

	err := apply(t.Context(), cleanup, "charts")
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

	// A policy that was deleted meanwhile fails the task.
	err = apply(t.Context(), cleanup, missingPolicy)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("got %v applying a missing policy", err)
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

func TestCleanupRecordsRunsInProgress(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}

	// The runs are in progress once the first artifact is cleaned up.
	var running registry.CleanupRun

	progress := &recordingProgress{onStart: func(index int) {
		if index == 0 {
			running = store.lastRun(t, imagesPolicy)
		}
	}}

	index := &fakeIndex{versions: versions}
	cleanup := registry.NewCleanup(store, versions, cleanupManifests(), index, fsSource{fsys: cleanupFiles()}, nil,
		slog.New(slog.DiscardHandler))

	err := cleanup.Apply(t.Context(), cleanupTask, registry.CleanupSpec(), progress)
	if err != nil {
		t.Fatal(err)
	}

	if running.FinishedAt != nil || running.Task != cleanupTask || running.Deleted != 0 {
		t.Fatalf("got run %+v in progress", running)
	}

	// The images artifact is cleaned up, the runs are recorded and the
	// artifacts are indexed again once all versions were deleted.
	if !slices.Equal(progress.started, []int{0, 1, 2}) {
		t.Fatalf("started steps %v, want [0 1 2]", progress.started)
	}

	if !slices.Equal(index.refreshed, []int{6}) {
		t.Fatalf("refreshed after %v deletions, want once after 6", index.refreshed)
	}

	if runs, _ := store.ListRuns(t.Context(), imagesPolicy); len(runs) != 1 || runs[0].FinishedAt == nil {
		t.Fatalf("got runs %+v, want one finished run", runs)
	}
}

func TestCleanupPlanSteps(t *testing.T) {
	t.Parallel()

	store := newMemoryPolicies(cleanupPolicies()...)
	versions := &fakeVersions{versions: cleanupVersions()}

	plan, err := newCleanup(store, versions, cleanupManifests(), fsSource{fsys: cleanupFiles()}).
		Plan(t.Context(), registry.CleanupSpec())
	if err != nil {
		t.Fatal(err)
	}

	// The dry run of the charts deletes nothing, so it has no step.
	want := []task.TaskStep{
		{Name: "DeleteVersions", Target: upImage, Phase: task.TaskStepPhasePending},
		{Name: "RecordRuns", Target: registry.CleanupApplication, Phase: task.TaskStepPhasePending},
		{Name: "RefreshArtifacts", Target: registry.CleanupApplication, Phase: task.TaskStepPhasePending},
	}
	if !slices.Equal(plan.Steps, want) {
		t.Fatalf("got steps %+v, want %+v", plan.Steps, want)
	}

	if len(versions.deleted) > 0 {
		t.Fatalf("planning deleted %v", versions.deleted)
	}
}

// fakeTasks records the tasks that a scheduler creates.
type fakeTasks struct {
	mu    sync.Mutex
	specs []task.TaskSpec
	names []string
	err   error
}

func (f *fakeTasks) Create(_ context.Context, spec task.TaskSpec) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.specs = append(f.specs, spec)

	return task.Task{Spec: spec}, f.err
}

func (f *fakeTasks) CreateOnce(ctx context.Context, name string, spec task.TaskSpec) (task.Task, error) {
	f.mu.Lock()
	f.names = append(f.names, name)
	f.mu.Unlock()

	return f.Create(ctx, spec)
}

func TestCleanupSchedulerCreatesOncePerInterval(t *testing.T) {
	t.Parallel()

	tasks := &fakeTasks{}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	// Every check creates the cleanup of the interval under the same ID.
	registry.NewCleanupScheduler(tasks, slog.New(slog.DiscardHandler)).Run(ctx, 24*time.Hour, time.Millisecond)

	tasks.mu.Lock()
	defer tasks.mu.Unlock()

	if len(tasks.names) < 2 || slices.Compact(slices.Clone(tasks.names))[0] != tasks.names[len(tasks.names)-1] {
		t.Fatalf("created %v, want the same task every check", tasks.names)
	}

	if !reflect.DeepEqual(tasks.specs[0], registry.CleanupSpec()) {
		t.Fatalf("created %+v, want a cleanup of all policies", tasks.specs[0])
	}
}

func TestIntervalTaskID(t *testing.T) {
	t.Parallel()

	slot := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	parsed, err := uuid.Parse(registry.IntervalTaskID(slot))
	if err != nil {
		t.Fatal(err)
	}

	seconds, nanoseconds := parsed.Time().UnixTime()
	if parsed.Version() != 7 || parsed.Variant() != uuid.RFC4122 || !time.Unix(seconds, nanoseconds).Equal(slot) {
		t.Fatalf("got %s of version %d at %s", parsed, parsed.Version(), time.Unix(seconds, nanoseconds))
	}

	if registry.IntervalTaskID(slot) != parsed.String() ||
		registry.IntervalTaskID(slot.Add(time.Hour)) == parsed.String() {
		t.Fatal("IDs are not derived from the interval")
	}
}

func TestCleanupSchedulerSchedulesPolicy(t *testing.T) {
	t.Parallel()

	tasks := &fakeTasks{}
	scheduler := registry.NewCleanupScheduler(tasks, slog.New(slog.DiscardHandler))

	err := scheduler.Schedule(t.Context(), imagesPolicy)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(tasks.specs, []task.TaskSpec{registry.CleanupSpec(imagesPolicy)}) {
		t.Fatalf("created %+v, want a cleanup of %s", tasks.specs, imagesPolicy)
	}

	// Another queued cleanup rejects the run with a conflict.
	tasks.err = fmt.Errorf("%w: queued", task.ErrConflict)
	policies := registry.NewPolicies(newMemoryPolicies(cleanupPolicies()...), slog.New(slog.DiscardHandler),
		registry.WithCleanup(scheduler))
	mux := http.NewServeMux()
	registry.NewRouter(registry.Unconfigured{}, policies).Register(mux)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/cleanup-policies/"+imagesPolicy+"/runs", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "queued") {
		t.Fatalf("got %d %s, want a conflict", recorder.Code, recorder.Body.String())
	}
}
