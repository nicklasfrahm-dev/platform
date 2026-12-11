package secret_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
)

// prdScope is the folder of up in prd.
func prdScope() secret.Scope {
	return secret.Scope{Environment: prd, Path: upPath}
}

type syncTest struct {
	name string
	// change changes the provider directly, as in its own interface.
	change func(ctx context.Context, provider *memoryProvider) error
	// elapsed is the time that passes between the reads.
	elapsed time.Duration
	// want are the types, keys and versions of the announced changes.
	want []string
}

func syncTests() []syncTest {
	return []syncTest{
		{
			name:    "unchanged",
			change:  func(context.Context, *memoryProvider) error { return nil },
			elapsed: time.Minute,
		},
		{
			name: "created",
			change: func(ctx context.Context, provider *memoryProvider) error {
				return errOf(provider.Set(ctx, prdScope(), "API_TOKEN", "token"))
			},
			elapsed: time.Minute,
			want:    []string{secret.EventSet + " API_TOKEN 1"},
		},
		{
			name: "updated",
			change: func(ctx context.Context, provider *memoryProvider) error {
				return errOf(provider.Set(ctx, prdScope(), dbKey, "postgres://other"))
			},
			elapsed: time.Minute,
			want:    []string{secret.EventSet + " " + dbKey + " 2"},
		},
		{
			name: "deleted",
			change: func(ctx context.Context, provider *memoryProvider) error {
				return errOf(provider.Delete(ctx, prdScope(), dbKey))
			},
			elapsed: time.Minute,
			want:    []string{secret.EventDeleted + " " + dbKey + " 1"},
		},
		{
			name: "folder of no service",
			change: func(ctx context.Context, provider *memoryProvider) error {
				return errOf(provider.Set(ctx, secret.Scope{Environment: prd, Path: "/platform/other"}, dbKey, dbURL))
			},
			elapsed: time.Minute,
		},
		{
			name: "read recently",
			change: func(ctx context.Context, provider *memoryProvider) error {
				return errOf(provider.Set(ctx, prdScope(), dbKey, "postgres://other"))
			},
			elapsed: time.Second,
		},
	}
}

func TestSyncAnnouncesProviderChanges(t *testing.T) {
	t.Parallel()

	for _, testCase := range syncTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			provider := newMemoryProvider()
			publisher := &recordingPublisher{}
			service, advance := newSyncingService(t, provider, publisher)

			err := errOf(provider.Set(t.Context(), prdScope(), dbKey, dbURL))
			if err != nil {
				t.Fatal(err)
			}

			// The first read only records the secrets.
			mustSync(t, service)

			err = testCase.change(t.Context(), provider)
			if err != nil {
				t.Fatal(err)
			}

			advance(testCase.elapsed)
			mustSync(t, service)

			if got := describe(t, publisher); !slices.Equal(got, testCase.want) {
				t.Fatalf("got events %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestSyncRepeatsEventsOfChangesThroughUp(t *testing.T) {
	t.Parallel()

	publisher := &recordingPublisher{}
	service, advance := newSyncingService(t, newMemoryProvider(), publisher)

	mustSync(t, service)

	_, err := service.Set(t.Context(), upName, prd, dbKey, dbURL)
	if err != nil {
		t.Fatal(err)
	}

	advance(time.Minute)
	mustSync(t, service)

	// The replica that notices the change publishes the event up already
	// published, which the bus only delivers once.
	publisher.mu.Lock()
	defer publisher.mu.Unlock()

	if len(publisher.events) != 2 || publisher.events[0].ID() != publisher.events[1].ID() {
		t.Fatalf("got events %v, want the same event twice", publisher.events)
	}
}

// newSyncingService creates a service with a clock that advance moves.
func newSyncingService(
	t *testing.T,
	provider secret.Provider,
	publisher *recordingPublisher,
) (*secret.Service, func(time.Duration)) {
	t.Helper()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	service := newTestService(provider, publisher)
	service.SetClock(func() time.Time { return now })

	return service, func(elapsed time.Duration) { now = now.Add(elapsed) }
}

func mustSync(t *testing.T, service *secret.Service) {
	t.Helper()

	err := service.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
}

// describe returns the types, keys and versions of the published events and
// checks that they carry no actor.
func describe(t *testing.T, publisher *recordingPublisher) []string {
	t.Helper()

	publisher.mu.Lock()
	defer publisher.mu.Unlock()

	described := make([]string, 0, len(publisher.events))

	for _, evt := range publisher.events {
		var data secret.EventData

		err := evt.DataAs(&data)
		if err != nil {
			t.Fatal(err)
		}

		if data.Actor != "" {
			t.Fatalf("got actor %q for a change in the provider", data.Actor)
		}

		described = append(described, evt.Type()+" "+data.Key+" "+strconv.Itoa(data.Version))
	}

	return described
}
