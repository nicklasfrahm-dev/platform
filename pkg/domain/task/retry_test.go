package task_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// The IDs of the tasks that the tests of Retry record.
const (
	retriedTask = "019af5d2-3c4e-7a1b-9c2d-000000000101"
	equalTask   = "019af5d2-3c4e-7a1b-9c2d-000000000102"
)

// retryRecord returns a recorded task with the ID, spec and phase.
func retryRecord(id string, spec task.TaskSpec, phase task.TaskPhase) task.Task {
	now := time.Now()

	return task.NewTask(id, spec, task.TaskStatus{Phase: phase, Message: "boom", CreatedAt: now, UpdatedAt: now})
}

type retryTest struct {
	name string
	// disabled creates the service without a store.
	disabled bool
	// recorded are the tasks in the records, of which retriedTask is
	// retried.
	recorded []task.Task
	err      error
}

func retryTests() []retryTest {
	return []retryTest{
		{name: "failed task", recorded: []task.Task{retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseFailed)}},
		{
			name: "failed executed task",
			recorded: []task.Task{
				retryRecord(retriedTask, talosSpec(), task.TaskPhaseFailed),
				// Tasks that ended do not conflict with the retry.
				retryRecord(equalTask, talosSpec(), task.TaskPhaseCompleted),
			},
		},
		{
			name:     "running task",
			recorded: []task.Task{retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseRunning)},
			err:      task.ErrInvalid,
		},
		{
			name:     "completed task",
			recorded: []task.Task{retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseCompleted)},
			err:      task.ErrInvalid,
		},
		{
			name:     "canceled task",
			recorded: []task.Task{retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseCanceled)},
			err:      task.ErrInvalid,
		},
		{
			name: "equal task running",
			recorded: []task.Task{
				retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseFailed),
				retryRecord(equalTask, upgradeSpec(target), task.TaskPhaseRunning),
			},
			err: task.ErrConflict,
		},
		{
			// Create queues an executed task behind an equal running one,
			// but a retry is rejected like any other.
			name: "equal executed task running",
			recorded: []task.Task{
				retryRecord(retriedTask, talosSpec(), task.TaskPhaseFailed),
				retryRecord(equalTask, talosSpec(), task.TaskPhaseRunning),
			},
			err: task.ErrConflict,
		},
		{
			name: "equal executed task queued",
			recorded: []task.Task{
				retryRecord(retriedTask, talosSpec(), task.TaskPhaseFailed),
				retryRecord(equalTask, talosSpec(), task.TaskPhaseOpen),
			},
			err: task.ErrConflict,
		},
		{name: "unknown task", err: task.ErrNotFound},
		{
			name:     "without GitHub App",
			disabled: true,
			recorded: []task.Task{retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseFailed)},
			err:      task.ErrDisabled,
		},
	}
}

// newRetryService creates a service whose records hold the recorded tasks
// of a test, without a store if it is disabled.
func newRetryService(t *testing.T, testCase retryTest) *task.Service {
	t.Helper()

	records := task.NewMemoryRecords()
	for _, recorded := range testCase.recorded {
		_, err := records.Put(t.Context(), recorded)
		if err != nil {
			t.Fatal(err)
		}
	}

	// A nil *fakeStore would be a store that is not nil.
	var store task.Store
	if !testCase.disabled {
		store = &fakeStore{}
	}

	return newRecordingService(t, store, records, fakeDriver{},
		task.WithExecutors(task.Executors{task.TalosRollout: &fakeExecutor{}}))
}

// sameSpec reports whether two specs are equal.
func sameSpec(a, b task.TaskSpec) bool {
	return a.Type == b.Type && a.Application == b.Application &&
		task.FormatTargets(a.Targets) == task.FormatTargets(b.Targets)
}

// TestRetry checks that a failed task is retried as a new task with its
// spec, and that other tasks are not.
func TestRetry(t *testing.T) {
	t.Parallel()

	for _, testCase := range retryTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			service := newRetryService(t, testCase)

			retried, err := service.Retry(t.Context(), retriedTask)
			if !errors.Is(err, testCase.err) {
				t.Fatalf("got %v, want %v", err, testCase.err)
			}

			if testCase.err != nil {
				list, err := service.List(t.Context())
				if err != nil || len(list.Items) != len(testCase.recorded) {
					t.Fatalf("got %d tasks, %v, want no new task", len(list.Items), err)
				}

				return
			}

			want := testCase.recorded[0].Spec
			if retried.Metadata.Name == retriedTask || retried.Status.Phase != task.TaskPhaseOpen ||
				!sameSpec(retried.Spec, want) {
				t.Fatalf("got %+v, want a new open task with the spec %+v", retried, want)
			}

			waitForTask(t, service, retried.Metadata.Name, func(got task.Task) bool {
				return opened(got) || got.Status.Phase == task.TaskPhaseCompleted
			})
		})
	}
}
