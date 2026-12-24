package task_test

import (
	"errors"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// deletedTask is the ID of the task that the tests of Delete delete.
const deletedTask = "019af5d2-3c4e-7a1b-9c2d-000000000201"

// TestDelete checks that only tasks that ended are deleted, and that a
// deleted task is no longer listed, even once its pull request is reconciled.
func TestDelete(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		phase task.TaskPhase
		err   error
	}{
		{phase: task.TaskPhaseCompleted},
		{phase: task.TaskPhaseFailed},
		{phase: task.TaskPhaseCanceled},
		{phase: task.TaskPhaseOpen, err: task.ErrInvalid},
		{phase: task.TaskPhaseRunning, err: task.ErrInvalid},
	}

	for _, testCase := range testCases {
		t.Run(string(testCase.phase), func(t *testing.T) {
			t.Parallel()

			recorded := retryRecord(deletedTask, upgradeSpec(target), testCase.phase)
			publisher := &fakePublisher{}
			service := newRecordingService(t, &fakeStore{tasks: []task.Task{recorded}}, recordsOf(t, recorded),
				fakeDriver{}, task.WithPublisher(publisher))

			err := service.Delete(t.Context(), deletedTask)
			if !errors.Is(err, testCase.err) {
				t.Fatalf("got %v, want %v", err, testCase.err)
			}

			// Reconciling lists the pull request of the task again.
			err = service.Sync(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			list, err := service.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if testCase.err != nil {
				if len(list.Items) != 1 {
					t.Fatalf("got %d tasks, want the task kept", len(list.Items))
				}

				return
			}

			if len(list.Items) != 0 {
				t.Fatalf("got %d tasks, want the deleted task not listed", len(list.Items))
			}

			_, err = service.Get(t.Context(), deletedTask)
			if !errors.Is(err, task.ErrNotFound) {
				t.Fatalf("got %v getting the deleted task, want %v", err, task.ErrNotFound)
			}

			if !publishedDeleted(publisher) {
				t.Fatalf("got events %v, want %s", publisher.events, task.EventDeleted)
			}
		})
	}
}

// TestDeleteUnknown checks that deleting an unknown task is not found.
func TestDeleteUnknown(t *testing.T) {
	t.Parallel()

	service := newRecordingService(t, &fakeStore{}, task.NewMemoryRecords(), fakeDriver{})

	err := service.Delete(t.Context(), deletedTask)
	if !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("got %v, want %v", err, task.ErrNotFound)
	}
}

// TestCreateOnceDeleted checks that a task that was deleted is not created
// again, such as by a schedule that derives its ID.
func TestCreateOnceDeleted(t *testing.T) {
	t.Parallel()

	recorded := retryRecord(deletedTask, upgradeSpec(target), task.TaskPhaseFailed)
	service := newRecordingService(t, &fakeStore{}, recordsOf(t, recorded), fakeDriver{})

	err := service.Delete(t.Context(), deletedTask)
	if err != nil {
		t.Fatal(err)
	}

	_, err = service.CreateOnce(t.Context(), deletedTask, upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	list, err := service.List(t.Context())
	if err != nil || len(list.Items) != 0 {
		t.Fatalf("got %d tasks, %v, want the deleted task not created again", len(list.Items), err)
	}
}

// publishedDeleted reports whether the publisher received the deletion of
// deletedTask.
func publishedDeleted(publisher *fakePublisher) bool {
	publisher.mu.Lock()
	defer publisher.mu.Unlock()

	for _, evt := range publisher.events {
		if evt.Type() == task.EventDeleted && evt.Subject() == deletedTask {
			return true
		}
	}

	return false
}
