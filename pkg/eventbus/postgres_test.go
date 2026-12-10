package eventbus_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

const (
	// envTestDatabaseURL selects the database the PostgreSQL tests run
	// against. Every test only touches the events of its own source and
	// type, which it deletes afterwards, so that the database can be shared
	// and the tests can run in parallel.
	envTestDatabaseURL = "UP_TEST_DATABASE_URL"
	// waitTimeout bounds how long a test waits for events to be delivered.
	waitTimeout = 10 * time.Second
	// subscriptionName is the name of the subscriptions of the tests.
	subscriptionName = "record"
)

var errFirstAttempt = errors.New("first attempt fails")

// scope isolates a test: its events have their own source and type.
type scope struct {
	url, source, eventType string
}

func newScope(t *testing.T) scope {
	t.Helper()

	url := os.Getenv(envTestDatabaseURL)
	if url == "" {
		t.Skipf("%s is not set", envTestDatabaseURL)
	}

	id := uuid.NewString()
	env := scope{url: url, source: "/test/" + id, eventType: eventbus.TypePrefix + "test." + id + ".v1"}

	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())

		conn, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Error(err)

			return
		}

		defer func() { _ = conn.Close(ctx) }()

		_, err = conn.Exec(ctx, "DELETE FROM events WHERE source = $1", env.source)
		if err != nil {
			t.Error(err)
		}
	})

	return env
}

func (env scope) event(t *testing.T, id string) event.Event {
	t.Helper()

	evt, err := eventbus.New(env.eventType, env.source, id, "", time.Now(), map[string]string{"id": id})
	if err != nil {
		t.Fatal(err)
	}

	return evt
}

// open opens a bus, which also migrates the database again, as every
// replica does on startup.
func (env scope) open(t *testing.T, replica string) *eventbus.Postgres {
	t.Helper()

	bus, err := eventbus.OpenPostgres(t.Context(), env.url, eventbus.Options{
		Replica:       replica,
		Lease:         2 * time.Second,
		SweepInterval: 100 * time.Millisecond,
		Logger:        slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	return bus
}

// subscribe subscribes handler to the events of the scope.
func (env scope) subscribe(t *testing.T, bus *eventbus.Postgres, delivery eventbus.Delivery, handler eventbus.Handler) {
	t.Helper()

	err := bus.Subscribe(eventbus.Subscription{
		Name: subscriptionName, Types: []string{env.eventType}, Delivery: delivery, Handler: handler,
	})
	if err != nil {
		t.Fatal(err)
	}
}

// publish publishes events with the given IDs.
func (env scope) publish(t *testing.T, bus *eventbus.Postgres, ids ...string) {
	t.Helper()

	for _, id := range ids {
		err := bus.Publish(t.Context(), env.event(t, id))
		if err != nil {
			t.Fatal(err)
		}
	}
}

// run runs a bus until the test ends and waits until it listens.
func run(t *testing.T, bus *eventbus.Postgres) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = bus.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
		bus.Close()
	})

	select {
	case <-bus.Ready():
	case <-time.After(waitTimeout):
		t.Fatal("bus did not start listening")
	}
}

// recorder records the IDs of handled events.
type recorder struct {
	mu  sync.Mutex
	ids []string
}

func (rec *recorder) handle(_ context.Context, evt event.Event) error {
	rec.mu.Lock()
	defer rec.mu.Unlock()

	rec.ids = append(rec.ids, evt.ID())

	return nil
}

func (rec *recorder) handled() []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()

	return slices.Clone(rec.ids)
}

// waitFor waits until condition holds.
func waitFor(t *testing.T, condition func() bool) {
	t.Helper()

	deadline := time.Now().Add(waitTimeout)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func TestPostgresBroadcast(t *testing.T) {
	t.Parallel()

	env := newScope(t)
	recorders := []*recorder{{}, {}}

	for index, replica := range []string{"a", "b"} {
		bus := env.open(t, replica)
		env.subscribe(t, bus, eventbus.Broadcast, recorders[index].handle)
		run(t, bus)
	}

	publisher := env.open(t, "publisher")
	t.Cleanup(publisher.Close)

	// The same fact is published twice, as by a webhook and a poll.
	env.publish(t, publisher, "1", "1", "2")

	for index, rec := range recorders {
		waitFor(t, func() bool { return len(rec.handled()) >= 2 })

		// Give a duplicate the chance to arrive.
		time.Sleep(200 * time.Millisecond)

		if got := rec.handled(); !slices.Equal(got, []string{"1", "2"}) {
			t.Errorf("replica %d handled %v, want every event once", index, got)
		}
	}
}

func TestPostgresExclusive(t *testing.T) {
	t.Parallel()

	env := newScope(t)
	rec := &recorder{}
	buses := make([]*eventbus.Postgres, 0, 2)

	for _, replica := range []string{"a", "b"} {
		bus := env.open(t, replica)
		env.subscribe(t, bus, eventbus.Exclusive, rec.handle)
		run(t, bus)

		buses = append(buses, bus)
	}

	want := []string{"1", "2", "3", "4", "5"}
	env.publish(t, buses[0], want...)

	waitFor(t, func() bool { return len(rec.handled()) >= len(want) })
	// Give a second delivery, including by a sweep, the chance to happen.
	time.Sleep(500 * time.Millisecond)

	got := rec.handled()
	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Fatalf("handled %v, want every event once across replicas", got)
	}
}

func TestPostgresExclusiveRetries(t *testing.T) {
	t.Parallel()

	env := newScope(t)
	bus := env.open(t, "a")

	var (
		attemptsMu sync.Mutex
		attempts   int
	)

	countAttempts := func() int {
		attemptsMu.Lock()
		defer attemptsMu.Unlock()

		return attempts
	}

	env.subscribe(t, bus, eventbus.Exclusive, func(context.Context, event.Event) error {
		attemptsMu.Lock()
		defer attemptsMu.Unlock()

		attempts++
		if attempts == 1 {
			return errFirstAttempt
		}

		return nil
	})
	run(t, bus)

	env.publish(t, bus, "1")

	waitFor(t, func() bool { return countAttempts() >= 2 })
	time.Sleep(500 * time.Millisecond)

	if got := countAttempts(); got != 2 {
		t.Fatalf("got %d attempts, want a single retry after the failure", got)
	}
}

func TestPostgresExclusiveBacklog(t *testing.T) {
	t.Parallel()

	env := newScope(t)

	// The event is published while no replica runs, such as during a rollout.
	publisher := env.open(t, "publisher")
	t.Cleanup(publisher.Close)
	env.publish(t, publisher, "1")

	rec := &recorder{}
	bus := env.open(t, "a")
	env.subscribe(t, bus, eventbus.Exclusive, rec.handle)
	run(t, bus)

	waitFor(t, func() bool { return len(rec.handled()) == 1 })
}

func TestPostgresCatchesUpAfterReconnect(t *testing.T) {
	t.Parallel()

	env := newScope(t)
	rec := &recorder{}
	bus := env.open(t, "a")
	env.subscribe(t, bus, eventbus.Broadcast, rec.handle)
	run(t, bus)

	conn, err := pgx.Connect(t.Context(), env.url)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(t.Context())) })

	// Drop the connections buses listen on, so that the event is published
	// while this one reconnects. The buses of other tests reconnect, too.
	_, err = conn.Exec(t.Context(),
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query = 'LISTEN up_events'")
	if err != nil {
		t.Fatal(err)
	}

	env.publish(t, bus, "1")

	waitFor(t, func() bool { return len(rec.handled()) >= 1 })
	time.Sleep(300 * time.Millisecond)

	if got := rec.handled(); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("handled %v, want the event once after reconnecting", got)
	}
}

func TestPostgresSince(t *testing.T) {
	t.Parallel()

	env := newScope(t)
	bus := env.open(t, "a")
	t.Cleanup(bus.Close)

	// Other tests publish concurrently, so only the events of this test are
	// looked at.
	before, err := bus.Since(t.Context(), 0, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	var after int64
	if len(before) > 0 {
		after = before[len(before)-1].Sequence
	}

	env.publish(t, bus, "1", "2")

	envelopes, err := bus.Since(t.Context(), after, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	var ids []string

	for _, envelope := range envelopes {
		if envelope.Event.Source() == env.source {
			ids = append(ids, envelope.Event.ID())
		}
	}

	if !slices.Equal(ids, []string{"1", "2"}) {
		t.Fatalf("got events %v, want the published events in order", ids)
	}
}

func TestPostgresSubscribeErrors(t *testing.T) {
	t.Parallel()

	env := newScope(t)
	bus := env.open(t, "a")
	t.Cleanup(bus.Close)

	handler := func(context.Context, event.Event) error { return nil }

	err := bus.Subscribe(eventbus.Subscription{Name: "", Handler: handler})
	if !errors.Is(err, eventbus.ErrInvalidSubscription) {
		t.Fatalf("got %v for a subscription without name, want %v", err, eventbus.ErrInvalidSubscription)
	}

	env.subscribe(t, bus, eventbus.Broadcast, handler)

	err = bus.Subscribe(eventbus.Subscription{Name: subscriptionName, Handler: handler})
	if !errors.Is(err, eventbus.ErrInvalidSubscription) {
		t.Fatalf("got %v for a duplicate subscription, want %v", err, eventbus.ErrInvalidSubscription)
	}
}
