package talosrelease_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/talosrelease"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// fakeStatuses reports fixed statuses of organizations.
type fakeStatuses struct {
	statuses map[string]talosrelease.Status
	listErr  error
}

func (s fakeStatuses) Organizations(context.Context) ([]string, error) {
	names := make([]string, 0, len(s.statuses)+1)
	for name := range s.statuses {
		names = append(names, name)
	}

	slices.Sort(names)

	// An organization whose status fails is skipped.
	return append(names, "broken"), s.listErr
}

func (s fakeStatuses) Status(_ context.Context, organization string) (talosrelease.Status, error) {
	status, ok := s.statuses[organization]
	if !ok {
		return talosrelease.Status{}, errBoom
	}

	return status, nil
}

// fakeCreator records the tasks it creates, failing with err.
type fakeCreator struct {
	mu      sync.Mutex
	created []string
	err     error
}

func (c *fakeCreator) CreateOnce(_ context.Context, name string, spec task.TaskSpec) (task.Task, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.created = append(c.created, name+" "+spec.Application)

	return task.Task{}, c.err
}

func TestSchedulerCheck(t *testing.T) {
	t.Parallel()

	statuses := fakeStatuses{statuses: map[string]talosrelease.Status{
		organization: {TalosVersion: currentTalos, LatestVersion: latestTalos},
		"current":    {TalosVersion: latestTalos, LatestVersion: latestTalos},
	}}

	for _, err := range []error{nil, task.ErrConflict, task.ErrDisabled, errBoom} {
		creator := &fakeCreator{err: err}

		talosrelease.NewScheduler(statuses, creator, slog.New(slog.DiscardHandler)).Check(t.Context())

		want := []string{talosrelease.ReleaseTaskID(organization, latestTalos) + " " + organization}
		if !slices.Equal(creator.created, want) {
			t.Fatalf("got created %v with error %v, want %v", creator.created, err, want)
		}
	}
}

func TestSchedulerCheckListFails(t *testing.T) {
	t.Parallel()

	creator := &fakeCreator{}

	talosrelease.NewScheduler(fakeStatuses{listErr: errBoom}, creator, slog.New(slog.DiscardHandler)).Check(t.Context())

	if len(creator.created) != 0 {
		t.Fatalf("got created %v, want none", creator.created)
	}
}

func TestReleaseTaskID(t *testing.T) {
	t.Parallel()

	taskID := talosrelease.ReleaseTaskID(organization, latestTalos)

	parsed, err := uuid.Parse(taskID)
	if err != nil || parsed.Version() != 7 || parsed.Variant() != uuid.RFC4122 || parsed.String() != taskID {
		t.Fatalf("got %s, %v, want a UUID v7", taskID, err)
	}

	if again := talosrelease.ReleaseTaskID(organization, latestTalos); again != taskID {
		t.Fatalf("got %s and %s for the same release, want the same ID", taskID, again)
	}

	others := []string{
		talosrelease.ReleaseTaskID(organization, "v1.15.1"), talosrelease.ReleaseTaskID("zeta", latestTalos),
	}
	if slices.Contains(others, taskID) {
		t.Fatalf("got %s for another release or organization, want different IDs", taskID)
	}
}

func TestSchedulerRunStops(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	creator := &fakeCreator{err: errBoom}

	statuses := fakeStatuses{statuses: map[string]talosrelease.Status{
		organization: {TalosVersion: currentTalos, LatestVersion: latestTalos},
	}}

	done := make(chan struct{})

	go func() {
		defer close(done)

		talosrelease.NewScheduler(statuses, creator, slog.New(slog.DiscardHandler)).Run(ctx, talosrelease.DefaultCheck)
	}()

	cancel()
	<-done
}
