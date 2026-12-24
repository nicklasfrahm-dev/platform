package task_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	target = "cert-manager"
	// baseCommit is the commit changes are based on.
	baseCommit = "abc"
	// newCommit is the commit that changes are committed as.
	newCommit = "commit1"
	// dexChart is a second chart that tasks change.
	dexChart = "dex"
	// imageTag is a key of the release files of instances.
	imageTag = "image.tag"
	// pinnedVersion is a version that a release pins.
	pinnedVersion = "1.0.0"
	// organization is the organization under patches/ of TalosRelease tasks.
	organization = "nicklasfrahm-dev"
)

var errBoom = errors.New("boom")

// fakeStore keeps opened pull requests in memory.
type fakeStore struct {
	mu        sync.Mutex
	tasks     []task.Task
	changes   []task.Change
	openErr   error
	rebaseErr error
	// rebased are the changes tasks were rebased onto, by task ID.
	rebased map[string]task.Change
	// canceled are the reasons tasks were canceled for, by task ID.
	canceled map[string]string
	// deleted are the IDs of the tasks whose branches were deleted.
	deleted []string
	// outdated are the pull requests that cannot be brought up to date.
	outdated []task.PullRequest
	// autoMerged are the numbers of the pull requests auto-merge was enabled
	// on, unless autoMergeErr fails it.
	autoMerged   []int
	autoMergeErr error
}

func (s *fakeStore) UpdatePullRequests(ctx context.Context) ([]task.PullRequest, error) {
	return s.Outdated(ctx)
}

func (s *fakeStore) UpdatePullRequest(_ context.Context, number int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return !slices.ContainsFunc(s.outdated, func(p task.PullRequest) bool { return p.Number == number }), nil
}

func (s *fakeStore) Outdated(context.Context) ([]task.PullRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]task.PullRequest(nil), s.outdated...), nil
}

func (s *fakeStore) Rebase(_ context.Context, rebased task.Task, change task.Change) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.rebaseErr != nil {
		return false, s.rebaseErr
	}

	if s.rebased == nil {
		s.rebased = make(map[string]task.Change)
	}

	s.rebased[rebased.Metadata.Name] = change

	return true, nil
}

func (s *fakeStore) Cancel(_ context.Context, canceled task.Task, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.canceled == nil {
		s.canceled = make(map[string]string)
	}

	s.canceled[canceled.Metadata.Name] = reason

	for i, t := range s.tasks {
		if t.Metadata.Name == canceled.Metadata.Name {
			pull := *t.Status.PullRequest
			pull.State = task.PullRequestStateClosed
			s.tasks[i].Status.PullRequest = &pull
			s.tasks[i].Status.Phase = task.TaskPhaseCanceled
		}
	}

	return nil
}

func (s *fakeStore) List(context.Context) ([]task.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]task.Task(nil), s.tasks...), nil
}

func (s *fakeStore) Get(_ context.Context, id string) (task.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, t := range s.tasks {
		if t.Metadata.Name == id {
			return t, nil
		}
	}

	return task.Task{}, task.ErrNotFound
}

func (s *fakeStore) Commit(context.Context, task.Change) (string, error) {
	return newCommit, nil
}

func (s *fakeStore) Branch(context.Context, task.Task, string) error {
	return nil
}

func (s *fakeStore) OpenPullRequest(_ context.Context, opened task.Task, change task.Change) (task.PullRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.openErr != nil {
		return task.PullRequest{}, s.openErr
	}

	pullRequest := task.PullRequest{
		Number: len(s.tasks) + 1,
		Branch: task.BranchPrefix + opened.Metadata.Name,
		State:  task.PullRequestStateOpen,
	}
	opened.Status.PullRequest = &pullRequest
	s.tasks = append(s.tasks, opened)
	s.changes = append(s.changes, change)

	return pullRequest, nil
}

func (s *fakeStore) Label(context.Context, task.PullRequest) error {
	return nil
}

func (s *fakeStore) EnableAutoMerge(_ context.Context, pullRequest task.PullRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.autoMergeErr != nil {
		return s.autoMergeErr
	}

	s.autoMerged = append(s.autoMerged, pullRequest.Number)

	return nil
}

func (s *fakeStore) DeleteBranch(_ context.Context, deleted task.Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.deleted = append(s.deleted, deleted.Metadata.Name)

	return nil
}

// fakeDriver plans a fixed change or fails.
type fakeDriver struct {
	err error
	// autoMerge asks for auto-merge on the pull request.
	autoMerge bool
}

func (d fakeDriver) Plan(_ context.Context, spec task.TaskSpec) (task.Change, error) {
	if d.err != nil {
		return task.Change{}, d.err
	}

	return task.Change{
		Title:     "upgrade " + spec.Application,
		Base:      baseCommit,
		Files:     map[string][]byte{"a": []byte("b")},
		AutoMerge: d.autoMerge,
	}, nil
}

func newService(t *testing.T, store task.Store, driver task.Driver, opts ...task.Option) *task.Service {
	t.Helper()

	return newRecordingService(t, store, task.NewMemoryRecords(), driver, opts...)
}

// newRecordingService creates a service that lists the tasks from records.
func newRecordingService(
	t *testing.T,
	store task.Store,
	records task.Records,
	driver task.Driver,
	opts ...task.Option,
) *task.Service {
	t.Helper()

	drivers := task.Drivers{task.ChartUpgrade: driver, task.ChartRelease: driver}

	service, err := task.NewService(store, records, drivers, workflow.NewMemory(), slog.New(slog.DiscardHandler),
		opts...)
	if err != nil {
		t.Fatal(err)
	}

	return service
}

// hookDriver plans like its driver after calling hook.
type hookDriver struct {
	task.Driver

	hook func()
}

func (d hookDriver) Plan(ctx context.Context, spec task.TaskSpec) (task.Change, error) {
	d.hook()

	return d.Driver.Plan(ctx, spec) //nolint:wrapcheck // The test compares the error of the driver.
}

// waitTimeout bounds how long the tests wait for a task.
const waitTimeout = 10 * time.Second

// waitForTask waits until done reports true for the task with the ID and
// returns the task.
func waitForTask(t *testing.T, service *task.Service, taskID string, done func(task.Task) bool) task.Task {
	t.Helper()

	deadline := time.Now().Add(waitTimeout)

	for {
		got, err := service.Get(t.Context(), taskID)
		if err == nil && done(got) {
			return got
		}

		if time.Now().After(deadline) {
			t.Fatalf("got %+v, %v, want the task to progress", got.Status, err)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// opened reports whether a task opened its pull request.
func opened(got task.Task) bool {
	return got.Status.Phase == task.TaskPhaseRunning && got.Status.PullRequest != nil
}

// failed reports whether a task failed.
func failed(got task.Task) bool {
	return got.Status.Phase == task.TaskPhaseFailed
}

func TestCreate(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	service := newService(t, store, fakeDriver{})

	created, err := service.Create(t.Context(), upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	if created.Status.Phase != task.TaskPhaseOpen || created.Status.PullRequest != nil {
		t.Fatalf("got %+v, want an open task without a pull request", created.Status)
	}

	if created.Kind != task.KindTask {
		t.Fatalf("got kind %s, want %s", created.Kind, task.KindTask)
	}

	waitForTask(t, service, created.Metadata.Name, opened)

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.changes) != 1 || store.changes[0].Title != "upgrade "+target {
		t.Fatalf("got changes %+v, want one upgrade", store.changes)
	}
}

func TestCreateAutoMerge(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		autoMerge bool
		err       error
		want      []int
		wantFlag  bool
	}{
		{name: "not asked for"},
		{name: "asked for", autoMerge: true, want: []int{1}, wantFlag: true},
		// The pull request is open either way, so the task goes on.
		{name: "failed", autoMerge: true, err: errBoom},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store := &fakeStore{autoMergeErr: testCase.err}
			service := newService(t, store, fakeDriver{autoMerge: testCase.autoMerge})

			created, err := service.Create(t.Context(), upgradeSpec(target))
			if err != nil {
				t.Fatal(err)
			}

			got := waitForTask(t, service, created.Metadata.Name, opened)

			store.mu.Lock()
			defer store.mu.Unlock()

			if !slices.Equal(store.autoMerged, testCase.want) {
				t.Errorf("got auto-merge enabled on %v, want %v", store.autoMerged, testCase.want)
			}

			if got.Status.PullRequest.AutoMerge != testCase.wantFlag {
				t.Errorf("got auto-merge %t on the pull request, want %t", got.Status.PullRequest.AutoMerge, testCase.wantFlag)
			}
		})
	}
}

func TestCreateID(t *testing.T) {
	t.Parallel()

	created, err := newService(t, &fakeStore{}, fakeDriver{}).Create(t.Context(),
		upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	id, err := uuid.Parse(created.Metadata.Name)
	if err != nil || id.Version() != 7 || id.String() != created.Metadata.Name {
		t.Fatalf("got ID %q, want a UUID v7", created.Metadata.Name)
	}
}

func TestCreateConflict(t *testing.T) {
	t.Parallel()

	service := newService(t, &fakeStore{}, fakeDriver{})
	spec := upgradeSpec(target)

	_, err := service.Create(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}

	_, err = service.Create(t.Context(), spec)
	if !errors.Is(err, task.ErrConflict) {
		t.Fatalf("got %v for a duplicate, want %v", err, task.ErrConflict)
	}

	list, err := service.List(t.Context())
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("got %d tasks, %v, want 1", len(list.Items), err)
	}
}

type createErrorTest struct {
	name  string
	store task.Store
	spec  task.TaskSpec
	err   error
}

//nolint:funlen // A table of test cases.
func createErrorTests() []createErrorTest {
	return []createErrorTest{
		{name: "disabled", spec: upgradeSpec(target), err: task.ErrDisabled},
		{
			name:  "unsupported type",
			store: &fakeStore{},
			spec:  task.TaskSpec{Type: "Unknown", Targets: []task.TaskTarget{{Service: target}}},
			err:   task.ErrInvalid,
		},
		{
			name:  "missing application",
			store: &fakeStore{},
			spec:  task.TaskSpec{Type: task.ChartUpgrade},
			err:   task.ErrInvalid,
		},
		{
			name:  "upgrade with key",
			store: &fakeStore{},
			spec: task.TaskSpec{
				Type: task.ChartUpgrade, Application: target, Targets: []task.TaskTarget{{Service: target, Key: imageTag}},
			},
			err: task.ErrInvalid,
		},
		{
			name:  "release without application",
			store: &fakeStore{},
			spec:  task.TaskSpec{Type: task.ChartRelease},
			err:   task.ErrInvalid,
		},
		{name: "duplicate target", store: &fakeStore{}, spec: upgradeSpec(target, dexChart, dexChart), err: task.ErrInvalid},
		{
			name:  "upgrade with version",
			store: &fakeStore{},
			spec:  task.TaskSpec{Type: task.ChartUpgrade, Application: target, Version: pinnedVersion},
			err:   task.ErrInvalid,
		},
		{
			name:  "cluster upgrade with targets",
			store: &fakeStore{},
			spec: task.TaskSpec{
				Type: task.KubernetesUpgrade, Application: clusterName, Targets: []task.TaskTarget{{Service: target}},
			},
			err: task.ErrInvalid,
		},
		{
			name:  "cluster upgrade with version",
			store: &fakeStore{},
			spec:  task.TaskSpec{Type: task.TalosUpgrade, Application: clusterName, Version: pinnedVersion},
			err:   task.ErrInvalid,
		},
		{
			name:  "patch upgrade with targets",
			store: &fakeStore{},
			spec: task.TaskSpec{
				Type: task.TalosRelease, Application: organization, Targets: []task.TaskTarget{{Service: target}},
			},
			err: task.ErrInvalid,
		},
		{
			name:  "patch upgrade with version",
			store: &fakeStore{},
			spec:  task.TaskSpec{Type: task.TalosRelease, Application: organization, Version: pinnedVersion},
			err:   task.ErrInvalid,
		},
	}
}

// TestCreateErrors checks the tasks that are rejected before they start.
func TestCreateErrors(t *testing.T) {
	t.Parallel()

	for _, testCase := range createErrorTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			service := newService(t, testCase.store, fakeDriver{})

			_, err := service.Create(t.Context(), testCase.spec)
			if !errors.Is(err, testCase.err) {
				t.Fatalf("got %v, want %v", err, testCase.err)
			}

			list, err := service.List(t.Context())
			if err != nil || len(list.Items) != 0 {
				t.Fatalf("got %d tasks, %v, want none", len(list.Items), err)
			}
		})
	}
}

type createFailureTest struct {
	name   string
	store  *fakeStore
	driver task.Driver
	// opened is a task bound to the same type and application whose record
	// appears while the task plans, after it passed the check of Create, so
	// that only its workflow finds it.
	opened *task.Task
	// message is part of the message of the failed task.
	message string
}

func createFailureTests() []createFailureTest {
	return []createFailureTest{
		{
			name:    "invalid target",
			store:   &fakeStore{},
			driver:  fakeDriver{err: fmt.Errorf("%w: up to date", task.ErrInvalid)},
			message: "up to date",
		},
		{name: "failed plan", store: &fakeStore{}, driver: fakeDriver{err: errBoom}, message: errBoom.Error()},
		{name: "failed pull request", store: &fakeStore{openErr: errBoom}, driver: fakeDriver{}, message: errBoom.Error()},
		{
			name:    "equal task opened",
			store:   &fakeStore{},
			driver:  fakeDriver{},
			opened:  storedOpenTask("019af5d2-3c4e-7a1b-9c2d-000000000001"),
			message: task.ErrConflict.Error(),
		},
	}
}

// storedOpenTask returns a task of the target chart with an open pull
// request.
func storedOpenTask(id string) *task.Task {
	return &task.Task{
		Metadata: meta.ObjectMeta{Name: id},
		Spec:     upgradeSpec(target),
		Status: task.TaskStatus{
			Phase:       task.TaskPhaseRunning,
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
			PullRequest: &task.PullRequest{Number: 1, State: task.PullRequestStateOpen},
		},
	}
}

// TestCreateIgnoresEndedTask checks that a task is created although the
// record of another task of the same binding still shows it running, if its
// pull request was merged, which no event reported.
func TestCreateIgnoresEndedTask(t *testing.T) {
	t.Parallel()

	merged := storedOpenTask("019af5d2-3c4e-7a1b-9c2d-000000000002")
	ended := *merged
	ended.Status.Phase = task.TaskPhaseCompleted

	records := task.NewMemoryRecords()
	store := &fakeStore{tasks: []task.Task{ended}}
	driver := hookDriver{Driver: fakeDriver{}, hook: func() { _, _ = records.Put(t.Context(), *merged) }}
	service := newRecordingService(t, store, records, driver)

	created, err := service.Create(t.Context(), upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	waitForTask(t, service, created.Metadata.Name, opened)

	got, err := service.Get(t.Context(), merged.Metadata.Name)
	if err != nil || got.Status.Phase != task.TaskPhaseCompleted {
		t.Fatalf("got %+v, %v, want the merged task recorded as completed", got.Status, err)
	}
}

// TestCreateFailures checks the tasks that start but fail, which are listed
// as failed with the reason.
func TestCreateFailures(t *testing.T) {
	t.Parallel()

	for _, testCase := range createFailureTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			records := task.NewMemoryRecords()
			driver := hookDriver{Driver: testCase.driver, hook: func() {
				if testCase.opened != nil {
					_, _ = records.Put(t.Context(), *testCase.opened)
				}
			}}
			service := newRecordingService(t, testCase.store, records, driver)

			created, err := service.Create(t.Context(), upgradeSpec(target))
			if err != nil {
				t.Fatal(err)
			}

			got := waitForTask(t, service, created.Metadata.Name, failed)
			if !strings.Contains(got.Status.Message, testCase.message) {
				t.Fatalf("got message %q, want it to contain %q", got.Status.Message, testCase.message)
			}
		})
	}
}

func TestGetNotFound(t *testing.T) {
	t.Parallel()

	service := newService(t, &fakeStore{}, fakeDriver{})

	for _, name := range []string{
		// An unknown UUID v7.
		"019af5d2-3c4e-7a1b-9c2d-000000000000",
		// Not the canonical form of a UUID v7.
		"019AF5D2-3C4E-7A1B-9C2D-000000000000",
		// A UUID v4.
		"5f0b7c1e-2d3a-4b5c-8d6e-7f8091a2b3c4",
		"3f9a1c2b",
		"not-an-id",
	} {
		_, err := service.Get(t.Context(), name)
		if !errors.Is(err, task.ErrNotFound) {
			t.Fatalf("got %v for %s, want %v", err, name, task.ErrNotFound)
		}
	}
}

func TestActive(t *testing.T) {
	t.Parallel()

	spec := upgradeSpec(target)

	tests := []struct {
		phase task.TaskPhase
		want  bool
	}{
		{phase: task.TaskPhaseOpen, want: true},
		{phase: task.TaskPhaseRunning, want: true},
		{phase: task.TaskPhaseCompleted, want: false},
		{phase: task.TaskPhaseFailed, want: false},
	}

	for _, testCase := range tests {
		tasks := []task.Task{{Spec: spec, Status: task.TaskStatus{Phase: testCase.phase}}}
		if _, ok := task.Active(tasks, spec); ok != testCase.want {
			t.Errorf("got %v for %s, want %v", ok, testCase.phase, testCase.want)
		}
	}
}

func TestInProgress(t *testing.T) {
	t.Parallel()

	spec := upgradeSpec(target)
	other := upgradeSpec(dexChart)
	newTask := func(name string, spec task.TaskSpec, phase task.TaskPhase) task.Task {
		return task.Task{Metadata: meta.ObjectMeta{Name: name}, Spec: spec, Status: task.TaskStatus{Phase: phase}}
	}

	tasks := []task.Task{
		newTask("running", spec, task.TaskPhaseRunning),
		newTask("completed", spec, task.TaskPhaseCompleted),
		newTask("other", other, task.TaskPhaseRunning),
		newTask("open", spec, task.TaskPhaseOpen),
		newTask("failed", spec, task.TaskPhaseFailed),
	}

	inProgress := task.InProgress(tasks, spec)

	names := make([]string, 0, len(inProgress))
	for _, found := range inProgress {
		names = append(names, found.Metadata.Name)
	}

	if strings.Join(names, ",") != "running,open" {
		t.Fatalf("got %v, want [running open]", names)
	}
}

// blockingDriver plans like fakeDriver once it is released.
type blockingDriver struct {
	planning chan struct{}
	release  chan struct{}
}

func (d blockingDriver) Plan(ctx context.Context, spec task.TaskSpec) (task.Change, error) {
	d.planning <- struct{}{}

	<-d.release

	return fakeDriver{}.Plan(ctx, spec)
}

func TestCreateListsRunningTask(t *testing.T) {
	t.Parallel()

	driver := blockingDriver{planning: make(chan struct{}), release: make(chan struct{})}
	service := newService(t, &fakeStore{}, driver)
	spec := upgradeSpec(target)

	created, err := service.Create(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}

	<-driver.planning

	got, err := service.Get(t.Context(), created.Metadata.Name)
	if err != nil || got.Status.Phase != task.TaskPhaseRunning || got.Status.PullRequest != nil {
		t.Fatalf("got %+v, %v, want the task running without a pull request", got.Status, err)
	}

	_, err = service.Create(t.Context(), spec)
	if !errors.Is(err, task.ErrConflict) {
		t.Fatalf("got %v while an equal task is running, want %v", err, task.ErrConflict)
	}

	close(driver.release)

	waitForTask(t, service, created.Metadata.Name, opened)
}

func TestCreateDeletesBranchOnFailure(t *testing.T) {
	t.Parallel()

	store := &fakeStore{openErr: errBoom}
	service := newService(t, store, fakeDriver{})

	created, err := service.Create(t.Context(), upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	waitForTask(t, service, created.Metadata.Name, failed)

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.deleted) != 1 || store.deleted[0] != created.Metadata.Name {
		t.Fatalf("got deleted branches %v, want the branch of %s", store.deleted, created.Metadata.Name)
	}
}
