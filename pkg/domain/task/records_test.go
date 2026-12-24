package task_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// envTestDatabaseURL names a throwaway database for the tests of the
// records in PostgreSQL.
const envTestDatabaseURL = "UP_TEST_DATABASE_URL"

// recordedTask returns a new task in phase, created and updated at the
// given times.
func recordedTask(t *testing.T, phase task.TaskPhase, createdAt, updatedAt time.Time) task.Task {
	t.Helper()

	taskID, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}

	return task.Task{
		APIVersion: meta.APIVersion,
		Kind:       task.KindTask,
		Metadata:   meta.ObjectMeta{Name: taskID.String()},
		Spec:       upgradeSpec(target),
		Status:     task.TaskStatus{Phase: phase, CreatedAt: createdAt, UpdatedAt: updatedAt},
	}
}

// testRecords checks the contract of Records, which may hold the records of
// other tests.
func testRecords(t *testing.T, records task.Records) {
	t.Helper()

	now := time.Now().UTC().Truncate(time.Microsecond)
	older := recordedTask(t, task.TaskPhaseRunning, now.Add(-time.Hour), now)
	newer := recordedTask(t, task.TaskPhaseOpen, now, now)

	for _, recorded := range []task.Task{older, newer} {
		stored, err := records.Put(t.Context(), recorded)
		if err != nil || !stored {
			t.Fatalf("got %t, %v, want the new task stored", stored, err)
		}
	}

	checkUpdates(t, records, older, now)

	_, err := records.Get(t.Context(), uuid.NewString())
	if !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("got %v for an unknown task, want %v", err, task.ErrNotFound)
	}

	checkNewestFirst(t, records, newer.Metadata.Name, older.Metadata.Name)
	checkDeleted(t, records, older, now)
}

// checkDeleted checks that a deleted task is neither listed nor stored again
// by a later update, and that it cannot be deleted twice.
func checkDeleted(t *testing.T, records task.Records, recorded task.Task, now time.Time) {
	t.Helper()

	err := records.Delete(t.Context(), recorded.Metadata.Name)
	if err != nil {
		t.Fatal(err)
	}

	_, err = records.Get(t.Context(), recorded.Metadata.Name)
	if !errors.Is(err, task.ErrDeleted) || !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("got %v for a deleted task, want %v", err, task.ErrDeleted)
	}

	later := recorded
	later.Status.UpdatedAt = now.Add(time.Hour)

	stored, err := records.Put(t.Context(), later)
	if err != nil || stored {
		t.Fatalf("got %t, %v, want an update of a deleted task ignored", stored, err)
	}

	checkNotListed(t, records, recorded.Metadata.Name)

	err = records.Delete(t.Context(), recorded.Metadata.Name)
	if !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("got %v deleting a task twice, want %v", err, task.ErrNotFound)
	}

	err = records.Delete(t.Context(), uuid.NewString())
	if !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("got %v deleting an unknown task, want %v", err, task.ErrNotFound)
	}
}

// checkNotListed checks that the records do not list the task with the ID.
func checkNotListed(t *testing.T, records task.Records, taskID string) {
	t.Helper()

	list, err := records.List(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}

	for _, listed := range list {
		if listed.Metadata.Name == taskID {
			t.Fatalf("got deleted task %s listed", taskID)
		}
	}
}

// checkUpdates checks that the records ignore an older update of a task and
// store a later one.
func checkUpdates(t *testing.T, records task.Records, recorded task.Task, now time.Time) {
	t.Helper()

	stale := recorded
	stale.Status.Phase = task.TaskPhaseFailed
	stale.Status.UpdatedAt = now.Add(-time.Minute)

	stored, err := records.Put(t.Context(), stale)
	if err != nil || stored {
		t.Fatalf("got %t, %v, want an older update ignored", stored, err)
	}

	merged := recorded
	merged.Status.Phase = task.TaskPhaseCompleted
	merged.Status.UpdatedAt = now.Add(time.Minute)

	stored, err = records.Put(t.Context(), merged)
	if err != nil || !stored {
		t.Fatalf("got %t, %v, want a later update stored", stored, err)
	}

	got, err := records.Get(t.Context(), recorded.Metadata.Name)
	if err != nil || got.Status.Phase != task.TaskPhaseCompleted || !got.Status.UpdatedAt.Equal(merged.Status.UpdatedAt) {
		t.Fatalf("got %+v, %v, want the merged task", got.Status, err)
	}
}

// checkNewestFirst checks that the records list the tasks with the IDs in
// the given order.
func checkNewestFirst(t *testing.T, records task.Records, ids ...string) {
	t.Helper()

	list, err := records.List(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}

	position := make(map[string]int, len(list))
	for i, listed := range list {
		position[listed.Metadata.Name] = i
	}

	for i := 1; i < len(ids); i++ {
		before, ok := position[ids[i-1]]
		after, ok2 := position[ids[i]]

		if !ok || !ok2 || before > after {
			t.Fatalf("got positions %v, want %v newest first", position, ids)
		}
	}
}

func TestMemoryRecords(t *testing.T) {
	t.Parallel()

	testRecords(t, task.NewMemoryRecords())
}

func TestPostgresRecords(t *testing.T) {
	t.Parallel()

	url := os.Getenv(envTestDatabaseURL)
	if url == "" {
		t.Skipf("%s is not set", envTestDatabaseURL)
	}

	store, err := cache.OpenPostgres(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(store.Close)

	testRecords(t, task.NewPostgresRecords(store.Pool()))
}
