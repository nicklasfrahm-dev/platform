package task_test

import (
	"errors"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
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
	now := time.Now()

	return task.Task{
		APIVersion: meta.APIVersion,
		Kind:       task.KindTask,
		Metadata:   meta.ObjectMeta{Name: reportedID},
		Spec:       task.TaskSpec{Type: task.ChartUpgrade, Target: target},
		Status: task.TaskStatus{
			Phase:     phase,
			CreatedAt: now,
			UpdatedAt: now,
			PullRequest: &task.PullRequest{
				Number: 1,
				Title:  title,
				Branch: task.BranchPrefix + reportedID,
				State:  task.PullRequestStateOpen,
			},
		},
	}
}

type observeTest struct {
	name     string
	stored   []task.Task
	observed task.Task
	// elapsed is the time that passed since the event was observed.
	elapsed   time.Duration
	wantPhase task.TaskPhase
	wantTitle string
}

func observeTests() []observeTest {
	return []observeTest{
		{
			name:      "store does not list the task yet",
			observed:  reported(task.TaskPhaseRunning, observedTitle),
			wantPhase: task.TaskPhaseRunning,
			wantTitle: observedTitle,
		},
		{
			name:      "store does not list the merge yet",
			stored:    []task.Task{reported(task.TaskPhaseRunning, observedTitle)},
			observed:  reported(task.TaskPhaseCompleted, observedTitle),
			wantPhase: task.TaskPhaseCompleted,
			wantTitle: observedTitle,
		},
		{
			name:      "store does not list the rebase yet",
			stored:    []task.Task{reported(task.TaskPhaseRunning, "stored")},
			observed:  reported(task.TaskPhaseRunning, observedTitle),
			wantPhase: task.TaskPhaseRunning,
			wantTitle: observedTitle,
		},
		{
			name:      "store does not list the reopening yet",
			stored:    []task.Task{reported(task.TaskPhaseFailed, observedTitle)},
			observed:  reported(task.TaskPhaseRunning, observedTitle),
			wantPhase: task.TaskPhaseRunning,
			wantTitle: observedTitle,
		},
		{
			name:      "event expired",
			stored:    []task.Task{reported(task.TaskPhaseRunning, "stored")},
			observed:  reported(task.TaskPhaseRunning, observedTitle),
			elapsed:   time.Hour,
			wantPhase: task.TaskPhaseRunning,
			wantTitle: "stored",
		},
	}
}

func TestObserve(t *testing.T) {
	t.Parallel()

	for _, testCase := range observeTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			service := newService(t, &fakeStore{tasks: testCase.stored}, fakeDriver{})
			changes, unsubscribe := service.Subscribe()
			t.Cleanup(unsubscribe)

			service.Observe(testCase.observed)

			select {
			case <-changes:
			default:
				t.Fatal("got no change, want the subscribers notified")
			}

			service.SetClock(func() time.Time { return time.Now().Add(testCase.elapsed) })

			got := onlyTask(t, service)
			if got.Status.Phase != testCase.wantPhase || got.Status.PullRequest.Title != testCase.wantTitle {
				t.Fatalf("got %s task titled %q, want %s task titled %q",
					got.Status.Phase, got.Status.PullRequest.Title, testCase.wantPhase, testCase.wantTitle)
			}
		})
	}
}

func TestObserveUntilStoreCaughtUp(t *testing.T) {
	t.Parallel()

	store := &fakeStore{tasks: []task.Task{reported(task.TaskPhaseRunning, observedTitle)}}
	service := newService(t, store, fakeDriver{})

	service.Observe(reported(task.TaskPhaseRunning, observedTitle))
	onlyTask(t, service)

	// The store listed the task as reported, so later changes of the store
	// show up right away, such as an edited title.
	store.mu.Lock()
	store.tasks[0].Status.PullRequest = &task.PullRequest{Number: 1, Title: "edited"}
	store.mu.Unlock()
	service.Invalidate()

	if got := onlyTask(t, service); got.Status.PullRequest.Title != "edited" {
		t.Fatalf("got task titled %q, want %q", got.Status.PullRequest.Title, "edited")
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
	name string
	// change changes the store after the first sync.
	change func(store *fakeStore)
	want   bool
}

func syncTests() []syncTest {
	return []syncTest{
		{
			name:   "unchanged",
			change: func(*fakeStore) {},
			want:   false,
		},
		{
			name: "merged without an event",
			change: func(store *fakeStore) {
				store.tasks[0].Status.Phase = task.TaskPhaseCompleted
			},
			want: true,
		},
	}
}

func TestSyncNotifiesChanges(t *testing.T) {
	t.Parallel()

	for _, testCase := range syncTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store := &fakeStore{tasks: []task.Task{reported(task.TaskPhaseRunning, "stored")}}
			service := newService(t, store, fakeDriver{})

			err := service.Sync(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			store.mu.Lock()
			testCase.change(store)
			store.mu.Unlock()

			changes, unsubscribe := service.Subscribe()
			t.Cleanup(unsubscribe)

			// Expire the cached tasks, which notifies the subscribers, too.
			service.Invalidate()
			<-changes

			err = service.Sync(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			var got bool

			select {
			case <-changes:
				got = true
			default:
			}

			if got != testCase.want {
				t.Fatalf("got notified %t, want %t", got, testCase.want)
			}
		})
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
