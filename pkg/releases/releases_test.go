package releases_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/releases"
)

const talos = "https://github.com/siderolabs/talos"

var errRemote = errors.New("remote unavailable")

func TestTagsCaching(t *testing.T) {
	t.Parallel()

	var (
		calls atomic.Int32
		fail  atomic.Bool
	)

	tags := releases.NewTagsWithLister(func(_ context.Context, repository string) ([]string, error) {
		calls.Add(1)

		if fail.Load() {
			return nil, errRemote
		}

		if repository != talos {
			t.Errorf("unexpected repository %s", repository)
		}

		return []string{"v1.14.7", "v1.15.0"}, nil
	}, 0)

	got, err := tags.Versions(t.Context(), talos)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v and error %v", got, err)
	}

	// With a TTL of zero every call refreshes, and a failed refresh keeps
	// serving the previous tags.
	fail.Store(true)

	got, err = tags.Versions(t.Context(), talos)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v and error %v, want stale tags", got, err)
	}

	if calls.Load() != 2 {
		t.Fatalf("got %d calls, want 2", calls.Load())
	}
}

func TestTagsError(t *testing.T) {
	t.Parallel()

	tags := releases.NewTagsWithLister(func(context.Context, string) ([]string, error) {
		return nil, errRemote
	}, time.Hour)

	_, err := tags.Versions(t.Context(), talos)
	if !errors.Is(err, errRemote) {
		t.Fatalf("got error %v, want %v", err, errRemote)
	}
}
