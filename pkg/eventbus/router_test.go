package eventbus_test

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

// fakeLog keeps events in memory.
type fakeLog struct {
	mu       sync.Mutex
	stored   []eventbus.Envelope
	watchers []chan eventbus.Envelope
	// watching receives a value whenever a watch starts.
	watching chan struct{}
}

func newFakeLog(stored ...eventbus.Envelope) *fakeLog {
	return &fakeLog{stored: stored, watching: make(chan struct{}, 1)}
}

func (l *fakeLog) Watch() (<-chan eventbus.Envelope, func()) {
	watcher := make(chan eventbus.Envelope, 16)

	l.mu.Lock()
	l.watchers = append(l.watchers, watcher)
	l.mu.Unlock()

	l.watching <- struct{}{}

	return watcher, func() {}
}

func (l *fakeLog) Since(_ context.Context, sequence int64, limit int) ([]eventbus.Envelope, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	var envelopes []eventbus.Envelope

	for _, envelope := range l.stored {
		if envelope.Sequence > sequence && len(envelopes) < limit {
			envelopes = append(envelopes, envelope)
		}
	}

	return envelopes, nil
}

// deliver sends an envelope to all watchers without storing it.
func (l *fakeLog) deliver(envelope eventbus.Envelope) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for _, watcher := range l.watchers {
		watcher <- envelope
	}
}

// end closes all watches.
func (l *fakeLog) end() {
	l.mu.Lock()
	defer l.mu.Unlock()

	for _, watcher := range l.watchers {
		close(watcher)
	}

	l.watchers = nil
}

func newEvent(t *testing.T, eventType, id string) event.Event {
	t.Helper()

	evt, err := eventbus.New(eventType, testSource, id, "", time.Now(), map[string]string{"id": id})
	if err != nil {
		t.Fatal(err)
	}

	return evt
}

func envelope(t *testing.T, sequence int64, eventType string) eventbus.Envelope {
	t.Helper()

	return eventbus.Envelope{Sequence: sequence, Event: newEvent(t, eventType, strconv.FormatInt(sequence, 10))}
}

// received is a server-sent event.
type received struct {
	id, name string
	event    event.Event
}

type stream struct {
	scanner *bufio.Scanner
}

// openEvents opens the event stream and returns it with its status.
func openEvents(t *testing.T, log eventbus.Log, query string, header http.Header) (*stream, int) {
	t.Helper()

	mux := http.NewServeMux()
	eventbus.NewRouter(log, slog.New(slog.DiscardHandler), time.Hour).Register(mux)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/events"+query, nil)
	if err != nil {
		t.Fatal(err)
	}

	maps.Copy(req.Header, header)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = resp.Body.Close() })

	return &stream{scanner: bufio.NewScanner(resp.Body)}, resp.StatusCode
}

// next reads the next event, skipping comments.
func (s *stream) next(t *testing.T) received {
	t.Helper()

	var got received

	for s.scanner.Scan() {
		line := s.scanner.Text()

		switch {
		case strings.HasPrefix(line, "id: "):
			got.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			got.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &got.event)
			if err != nil {
				t.Fatal(err)
			}
		case line == "" && got.name != "":
			return got
		}
	}

	t.Fatalf("stream ended: %v", s.scanner.Err())

	return received{}
}

func TestStreamLive(t *testing.T) {
	t.Parallel()

	log := newFakeLog(envelope(t, 1, typeA))
	stream, _ := openEvents(t, log, "", nil)

	<-log.watching
	log.deliver(envelope(t, 2, typeA))

	// Without a cursor, stored events are not replayed.
	got := stream.next(t)
	if got.id != "2" || got.name != typeA || got.event.ID() != "2" || got.event.Type() != typeA {
		t.Fatalf("got event %+v, want the live event 2", got)
	}
}

func TestStreamResumes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		query  string
		header http.Header
	}{
		{name: "header", header: http.Header{"Last-Event-ID": {"1"}}},
		{name: "query", query: "?after=1"},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			log := newFakeLog(envelope(t, 1, typeA), envelope(t, 2, typeB))
			stream, _ := openEvents(t, log, testCase.query, testCase.header)

			if got := stream.next(t); got.id != "2" {
				t.Fatalf("got event %s, want the replayed event 2", got.id)
			}

			<-log.watching
			// The replayed event is also watched, as it was stored while the
			// stream started, and must not be sent twice.
			log.deliver(envelope(t, 2, typeB))
			log.deliver(envelope(t, 3, typeA))

			if got := stream.next(t); got.id != "3" {
				t.Fatalf("got event %s, want the live event 3", got.id)
			}
		})
	}
}

func TestStreamFiltersTypes(t *testing.T) {
	t.Parallel()

	log := newFakeLog(envelope(t, 1, typeA), envelope(t, 2, typeB))
	stream, _ := openEvents(t, log, "?after=0&type="+eventbus.TypePrefix+"b.", nil)

	if got := stream.next(t); got.id != "2" {
		t.Fatalf("got event %s, want only the event of type b", got.id)
	}

	<-log.watching
	log.deliver(envelope(t, 3, typeA))
	log.deliver(envelope(t, 4, typeB))

	if got := stream.next(t); got.id != "4" {
		t.Fatalf("got event %s, want only the event of type b", got.id)
	}
}

func TestStreamRejectsInvalidCursor(t *testing.T) {
	t.Parallel()

	for _, id := range []string{"abc", "-1"} {
		_, status := openEvents(t, newFakeLog(), "", http.Header{"Last-Event-ID": {id}})
		if status != http.StatusBadRequest {
			t.Errorf("got status %d for ID %q, want %d", status, id, http.StatusBadRequest)
		}
	}
}

func TestStreamEndsWithWatch(t *testing.T) {
	t.Parallel()

	log := newFakeLog()
	stream, _ := openEvents(t, log, "", nil)

	<-log.watching
	log.end()

	for stream.scanner.Scan() {
	}

	err := stream.scanner.Err()
	if err != nil {
		t.Fatalf("got error %v, want the stream to end", err)
	}
}
