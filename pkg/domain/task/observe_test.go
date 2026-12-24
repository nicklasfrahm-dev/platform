package task_test

import (
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// reportedID is the ID of the task that events report.
	reportedID = "019af5d2-3c4e-7a1b-9c2d-000000000001"
	// observedTitle is the title of the pull request that events report.
	observedTitle = "observed"
)

// reported returns the task with reportedID in phase, whose pull request is
// titled title.
func reported(phase task.TaskPhase, title string) task.Task {
	return reportedAt(phase, title, time.Now())
}

// reportedAt returns the task with reportedID in phase, whose pull request
// is titled title, updated at the given time.
func reportedAt(phase task.TaskPhase, title string, updatedAt time.Time) task.Task {
	return task.Task{
		APIVersion: meta.APIVersion,
		Kind:       task.KindTask,
		Metadata:   meta.ObjectMeta{Name: reportedID},
		Spec:       upgradeSpec(target),
		Status: task.TaskStatus{
			Phase:     phase,
			CreatedAt: updatedAt.Add(-time.Hour),
			UpdatedAt: updatedAt,
			PullRequest: &task.PullRequest{
				Number: 1,
				Title:  title,
				Branch: task.BranchPrefix + reportedID,
				State:  task.PullRequestStateOpen,
			},
		},
	}
}

// withAutoMerge returns reported with auto-merge enabled on its pull request.
func withAutoMerge(reported task.Task) task.Task {
	pull := *reported.Status.PullRequest
	pull.AutoMerge = true
	reported.Status.PullRequest = &pull

	return reported
}

type observeTest struct {
	name      string
	recorded  []task.Task
	observed  task.Task
	want      task.TaskPhase
	autoMerge bool
	notified  bool
}

func observeTests() []observeTest {
	now := time.Now()

	return []observeTest{
		{
			name:     "new task",
			observed: reportedAt(task.TaskPhaseRunning, observedTitle, now),
			want:     task.TaskPhaseRunning,
			notified: true,
		},
		{
			name:     "merged",
			recorded: []task.Task{reportedAt(task.TaskPhaseRunning, observedTitle, now.Add(-time.Minute))},
			observed: reportedAt(task.TaskPhaseCompleted, observedTitle, now),
			want:     task.TaskPhaseCompleted,
			notified: true,
		},
		{
			name:     "older event",
			recorded: []task.Task{reportedAt(task.TaskPhaseCompleted, observedTitle, now)},
			observed: reportedAt(task.TaskPhaseRunning, observedTitle, now.Add(-time.Minute)),
			want:     task.TaskPhaseCompleted,
			notified: false,
		},
		{
			name:      "auto-merge enabled since the pull request was updated",
			recorded:  []task.Task{reportedAt(task.TaskPhaseRunning, observedTitle, now)},
			observed:  withAutoMerge(reportedAt(task.TaskPhaseRunning, observedTitle, now.Add(-time.Second))),
			want:      task.TaskPhaseRunning,
			autoMerge: true,
			notified:  true,
		},
		{
			name:     "older rename",
			recorded: []task.Task{reportedAt(task.TaskPhaseRunning, observedTitle, now)},
			observed: withAutoMerge(reportedAt(task.TaskPhaseRunning, "renamed", now.Add(-time.Second))),
			want:     task.TaskPhaseRunning,
			notified: false,
		},
	}
}

func TestObserve(t *testing.T) {
	t.Parallel()

	for _, testCase := range observeTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			records := recordsOf(t, testCase.recorded...)
			service := newRecordingService(t, &fakeStore{}, records, fakeDriver{})

			changes, unsubscribe := service.Subscribe()
			t.Cleanup(unsubscribe)

			err := service.Observe(t.Context(), testCase.observed)
			if err != nil {
				t.Fatal(err)
			}

			if got := notified(changes); got != testCase.notified {
				t.Fatalf("got notified %t, want %t", got, testCase.notified)
			}

			got := onlyTask(t, service)
			if got.Status.Phase != testCase.want || got.Status.PullRequest.AutoMerge != testCase.autoMerge {
				t.Fatalf("got phase %s and auto-merge %t, want %s and %t",
					got.Status.Phase, got.Status.PullRequest.AutoMerge, testCase.want, testCase.autoMerge)
			}
		})
	}
}

// recordsOf returns records of the tasks.
func recordsOf(t *testing.T, tasks ...task.Task) *task.MemoryRecords {
	t.Helper()

	records := task.NewMemoryRecords()

	for _, recorded := range tasks {
		_, err := records.Put(t.Context(), recorded)
		if err != nil {
			t.Fatal(err)
		}
	}

	return records
}

// notified reports whether changes received a notification.
func notified(changes <-chan struct{}) bool {
	select {
	case <-changes:
		return true
	default:
		return false
	}
}

// onlyTask lists the tasks of service and returns the only one.
func onlyTask(t *testing.T, service *task.Service) task.Task {
	t.Helper()

	list, err := service.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(list.Items) != 1 {
		t.Fatalf("got %d tasks, want 1", len(list.Items))
	}

	return list.Items[0]
}

type syncTest struct {
	name      string
	recorded  []task.Task
	listed    task.Task
	want      task.TaskPhase
	autoMerge bool
	events    []string
}

func syncTests() []syncTest {
	now := time.Now()

	return []syncTest{
		{
			name:   "backfill",
			listed: reportedAt(task.TaskPhaseRunning, observedTitle, now),
			want:   task.TaskPhaseRunning,
		},
		{
			name:     "merged without an event",
			recorded: []task.Task{reportedAt(task.TaskPhaseRunning, observedTitle, now.Add(-time.Minute))},
			listed:   reportedAt(task.TaskPhaseCompleted, observedTitle, now),
			want:     task.TaskPhaseCompleted,
			events:   []string{task.EventCompleted + " " + reportedID + ":completed"},
		},
		{
			name:     "delayed list",
			recorded: []task.Task{reportedAt(task.TaskPhaseCompleted, observedTitle, now)},
			listed:   reportedAt(task.TaskPhaseRunning, observedTitle, now.Add(-time.Minute)),
			want:     task.TaskPhaseCompleted,
		},
		{
			name:      "auto-merge enabled since the pull request was updated",
			recorded:  []task.Task{reportedAt(task.TaskPhaseRunning, observedTitle, now)},
			listed:    withAutoMerge(reportedAt(task.TaskPhaseRunning, observedTitle, now.Add(-time.Second))),
			want:      task.TaskPhaseRunning,
			autoMerge: true,
			events: []string{
				task.EventUpdated + " " + reportedID + ":updated:reconciled:" + now.UTC().Format(time.RFC3339Nano),
			},
		},
	}
}

func TestSync(t *testing.T) {
	t.Parallel()

	for _, testCase := range syncTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			publisher := &fakePublisher{}
			store := &fakeStore{tasks: []task.Task{testCase.listed}}
			service := newRecordingService(t, store, recordsOf(t, testCase.recorded...), fakeDriver{},
				task.WithPublisher(publisher))

			err := service.Sync(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			got := onlyTask(t, service)
			if got.Status.Phase != testCase.want || got.Status.PullRequest.AutoMerge != testCase.autoMerge {
				t.Fatalf("got phase %s and auto-merge %t, want %s and %t",
					got.Status.Phase, got.Status.PullRequest.AutoMerge, testCase.want, testCase.autoMerge)
			}

			if events := publisher.published(); !slices.Equal(events, testCase.events) {
				t.Fatalf("got events %v, want %v", events, testCase.events)
			}
		})
	}
}

func TestSyncInterval(t *testing.T) {
	t.Parallel()

	now := time.Now()
	store := &fakeStore{tasks: []task.Task{reportedAt(task.TaskPhaseRunning, observedTitle, now)}}
	service := newService(t, store, fakeDriver{})
	service.SetClock(func() time.Time { return now })

	err := service.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	store.mu.Lock()
	store.tasks[0] = reportedAt(task.TaskPhaseCompleted, observedTitle, now.Add(time.Second))
	store.mu.Unlock()

	for _, elapsed := range []time.Duration{time.Second, time.Hour} {
		service.SetClock(func() time.Time { return now.Add(elapsed) })

		err = service.Sync(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		want := task.TaskPhaseCompleted
		if elapsed < time.Minute {
			want = task.TaskPhaseRunning
		}

		if got := onlyTask(t, service); got.Status.Phase != want {
			t.Fatalf("got phase %s %s after the first sync, want %s", got.Status.Phase, elapsed, want)
		}
	}
}

// TestSyncAutoMergeOfWorkflow checks that auto-merge enabled by hand on the
// pull request of a task whose workflow ended stays recorded, although the
// workflow reports the pull request as it opened it.
func TestSyncAutoMergeOfWorkflow(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	engine := workflow.NewMemory()

	service, err := task.NewService(store, task.NewMemoryRecords(), task.Drivers{task.ChartUpgrade: fakeDriver{}},
		engine, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	created, err := service.Create(t.Context(), upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	waitForWorkflow(t, engine, workflow.StateSucceeded)

	recorded, err := service.Get(t.Context(), created.Metadata.Name)
	if err != nil {
		t.Fatal(err)
	}

	listed := withAutoMerge(recorded)
	listed.Status.UpdatedAt = created.Status.CreatedAt

	store.mu.Lock()
	store.tasks = []task.Task{listed}
	store.mu.Unlock()

	for sync := range 2 {
		service.SetClock(func() time.Time { return time.Now().Add(time.Duration(sync) * time.Hour) })

		err = service.Sync(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if got := onlyTask(t, service); !got.Status.PullRequest.AutoMerge {
			t.Fatalf("got no auto-merge after sync %d, want it", sync+1)
		}
	}
}

func TestFromEvent(t *testing.T) {
	t.Parallel()

	want := reported(task.TaskPhaseRunning, observedTitle)

	evt, err := task.NewEvent(task.EventCreated, want, "")
	if err != nil {
		t.Fatal(err)
	}

	got, err := task.FromEvent(evt)
	if err != nil {
		t.Fatal(err)
	}

	if got.Metadata.Name != want.Metadata.Name || got.Status.Phase != want.Status.Phase ||
		got.Status.PullRequest.Title != want.Status.PullRequest.Title {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	invalid := event.New()
	invalid.SetID("invalid")

	err = invalid.SetData(event.ApplicationJSON, map[string]string{"kind": task.KindTask})
	if err != nil {
		t.Fatal(err)
	}

	_, err = task.FromEvent(invalid)
	if !errors.Is(err, task.ErrInvalid) {
		t.Fatalf("got error %v, want %v", err, task.ErrInvalid)
	}
}
