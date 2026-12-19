package task_test

import (
	"slices"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// outdatedPull is a pull request with auto-merge that is not up to date.
func outdatedPull() task.PullRequest {
	return task.PullRequest{
		Number:    9,
		Url:       "https://github.com/pr/9",
		Title:     "feat(up): add x",
		Branch:    "feature",
		State:     task.PullRequestStateOpen,
		AutoMerge: true,
	}
}

func TestRebaseUpdatesPullRequests(t *testing.T) {
	t.Parallel()

	store := &fakeStore{outdated: []task.PullRequest{outdatedPull()}}
	service := newService(t, store, fakeDriver{})

	changes, cancel := service.Subscribe()
	t.Cleanup(cancel)

	for run, wantNotified := range []bool{true, false} {
		err := service.Rebase(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if got := service.Outdated(); !slices.Equal(got, store.outdated) {
			t.Fatalf("got outdated %+v, want %+v", got, store.outdated)
		}

		if got := notified(changes); got != wantNotified {
			t.Fatalf("rebase %d: got notified %v, want %v", run+1, got, wantNotified)
		}
	}
}

func TestSyncListsOutdated(t *testing.T) {
	t.Parallel()

	store := &fakeStore{outdated: []task.PullRequest{outdatedPull()}}
	service := newService(t, store, fakeDriver{})

	err := service.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if got := service.Outdated(); !slices.Equal(got, store.outdated) {
		t.Fatalf("got outdated %+v, want %+v", got, store.outdated)
	}
}

func TestUpdatePullRequest(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	service := newService(t, store, fakeDriver{})

	changes, cancel := service.Subscribe()
	t.Cleanup(cancel)

	for _, wantOutdated := range [][]task.PullRequest{{outdatedPull()}, nil} {
		store.mu.Lock()
		store.outdated = wantOutdated
		store.mu.Unlock()

		err := service.UpdatePullRequest(t.Context(), outdatedPull())
		if err != nil {
			t.Fatal(err)
		}

		if got := service.Outdated(); !slices.Equal(got, wantOutdated) {
			t.Fatalf("got outdated %+v, want %+v", got, wantOutdated)
		}

		if !notified(changes) {
			t.Fatal("got no notification, want one")
		}
	}
}
