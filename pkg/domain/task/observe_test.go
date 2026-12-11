package task_test

import (
	"errors"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// reportedID is the ID of the task that events report.
const reportedID = "019af5d2-3c4e-7a1b-9c2d-000000000001"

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
	name      string
	stored    []task.Task
	observed  task.Task
	wantPhase task.TaskPhase
	wantTitle string
}

func observeTests() []observeTest {
	return []observeTest{
		{
			name:      "store does not list the task yet",
			observed:  reported(task.TaskPhaseRunning, "observed"),
			wantPhase: task.TaskPhaseRunning,
			wantTitle: "observed",
		},
		{
			name:      "store lists the task less far along",
			stored:    []task.Task{reported(task.TaskPhaseRunning, "stored")},
			observed:  reported(task.TaskPhaseCompleted, "observed"),
			wantPhase: task.TaskPhaseCompleted,
			wantTitle: "observed",
		},
		{
			name:      "store caught up",
			stored:    []task.Task{reported(task.TaskPhaseRunning, "stored")},
			observed:  reported(task.TaskPhaseRunning, "observed"),
			wantPhase: task.TaskPhaseRunning,
			wantTitle: "stored",
		},
		{
			name:      "store lists the task further along",
			stored:    []task.Task{reported(task.TaskPhaseCompleted, "stored")},
			observed:  reported(task.TaskPhaseRunning, "observed"),
			wantPhase: task.TaskPhaseCompleted,
			wantTitle: "stored",
		},
	}
}

func TestObserve(t *testing.T) {
	t.Parallel()

	for _, testCase := range observeTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			service := newService(&fakeStore{tasks: testCase.stored}, fakeDriver{})
			changes, unsubscribe := service.Subscribe()
			t.Cleanup(unsubscribe)

			service.Observe(testCase.observed)

			select {
			case <-changes:
			default:
				t.Fatal("got no change, want the subscribers notified")
			}

			list, err := service.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(list.Items) != 1 {
				t.Fatalf("got %d tasks, want 1", len(list.Items))
			}

			got := list.Items[0]
			if got.Status.Phase != testCase.wantPhase || got.Status.PullRequest.Title != testCase.wantTitle {
				t.Fatalf("got %s task titled %q, want %s task titled %q",
					got.Status.Phase, got.Status.PullRequest.Title, testCase.wantPhase, testCase.wantTitle)
			}
		})
	}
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
			service := newService(store, fakeDriver{})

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

	want := reported(task.TaskPhaseRunning, "observed")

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
