package cache_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/cache"
)

// recorder records published events.
type recorder struct {
	mu     sync.Mutex
	events []event.Event
}

func (r *recorder) Publish(_ context.Context, events ...event.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.events = append(r.events, events...)

	return nil
}

func (r *recorder) published() []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]event.Event(nil), r.events...)
}

type announceTest struct {
	name string
	// stored is the state of the table before the refresh, if any.
	stored *cache.State
	// wantAt is the time of the refresh that the event announces.
	wantAt time.Time
}

func announceTests() []announceTest {
	return []announceTest{
		{
			name:   "refreshed",
			wantAt: epoch(),
		},
		{
			// Rows of a newer commit are kept, so the refresh yields the
			// event of the refresh that wrote them.
			name:   "superseded",
			stored: &cache.State{Revision: newerRevision(), RefreshedAt: epoch().Add(-time.Minute)},
			wantAt: epoch().Add(-time.Minute),
		},
	}
}

// newPublishingCollection creates a collection of items that publishes its
// refreshes to publisher.
func newPublishingCollection(store cache.Store, publisher *recorder) *cache.Collection[item] {
	src := &source{revision: currentRevision()}
	collection := cache.NewCollection(
		cache.Options{
			Store:     store,
			Revision:  src.Revision,
			TTL:       cache.DefaultTTL,
			Logger:    slog.New(slog.DiscardHandler),
			Publisher: publisher,
		},
		itemTable(),
		src.load,
		func(resource item) (string, string) { return resource.Group, resource.Name },
	)
	collection.SetClock(epoch)

	return collection
}

func TestRefreshAnnouncesState(t *testing.T) {
	t.Parallel()

	for _, testCase := range announceTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store := newMemoryStore()
			if testCase.stored != nil {
				fillState(t, store, *testCase.stored)
			}

			publisher := &recorder{}

			result := <-newPublishingCollection(store, publisher).StartRefresh(t.Context())
			if result.Err != nil {
				t.Fatal(result.Err)
			}

			want, err := cache.NewRefreshedEvent(itemTable().Name, cache.State{RefreshedAt: testCase.wantAt})
			if err != nil {
				t.Fatal(err)
			}

			got := publisher.published()
			if len(got) != 1 {
				t.Fatalf("got %d events, want 1", len(got))
			}

			if got[0].Type() != cache.EventRefreshed || got[0].Subject() != itemTable().Name ||
				got[0].ID() != want.ID() {
				t.Fatalf("got %s %s of %s, want %s %s of %s",
					got[0].Type(), got[0].ID(), got[0].Subject(), cache.EventRefreshed, want.ID(), itemTable().Name)
			}
		})
	}
}
