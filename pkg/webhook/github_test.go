package webhook_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

const (
	testSecret = "secret"
	// eventPush is a registered event.
	eventPush = "push"
	// eventBroken is a registered event whose deliveries cannot be converted.
	eventBroken = "broken"
	// payload is the payload of all deliveries.
	payload = `{"zen":"Keep it logically awesome."}`
)

var errConvert = errors.New("malformed payload")

// fakePublisher records published events.
type fakePublisher struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *fakePublisher) Publish(_ context.Context, events ...event.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.events = append(p.events, events...)

	return nil
}

// echo converts every delivery into an event identified by the delivery.
func echo(_ context.Context, delivery webhook.Delivery) ([]event.Event, error) {
	if delivery.Event == eventBroken {
		return nil, errConvert
	}

	evt, err := eventbus.New(eventbus.TypePrefix+"echo.v1", "/test", delivery.ID, "", delivery.ReceivedAt, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create event: %w", err)
	}

	return []event.Event{evt}, nil
}

func deliver(t *testing.T, receiver *webhook.GitHub, name, signature string) int {
	t.Helper()

	mux := http.NewServeMux()
	receiver.Register(mux)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, webhook.GitHubPath, strings.NewReader(payload))
	req.Header.Set("X-Github-Event", name)
	req.Header.Set("X-Github-Delivery", "delivery-1")

	if signature != "" {
		req.Header.Set("X-Hub-Signature-256", signature)
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)

	return recorder.Code
}

// gitHubTest is a delivery and how the receiver must answer it.
type gitHubTest struct {
	name       string
	event      string
	signature  string
	wantStatus int
	wantEvents int
}

func gitHubTests() []gitHubTest {
	signed := webhook.Sign([]byte(testSecret), []byte(payload))

	return []gitHubTest{
		{
			name: "converts registered events", event: eventPush, signature: signed,
			wantStatus: http.StatusAccepted, wantEvents: 1,
		},
		{name: "accepts unregistered events", event: "ping", signature: signed, wantStatus: http.StatusAccepted},
		{name: "rejects missing signatures", event: eventPush, wantStatus: http.StatusUnauthorized},
		{
			name: "rejects malformed signatures", event: eventPush, signature: "sha256=zz",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "rejects other secrets", event: eventPush, signature: webhook.Sign([]byte("other"), []byte(payload)),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "rejects payloads that cannot be converted", event: eventBroken, signature: signed,
			wantStatus: http.StatusBadRequest,
		},
	}
}

func TestGitHub(t *testing.T) {
	t.Parallel()

	for _, testCase := range gitHubTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			publisher := &fakePublisher{}
			receiver := webhook.NewGitHub([]byte(testSecret), publisher, slog.New(slog.DiscardHandler))
			receiver.Handle(eventPush, echo)
			receiver.Handle(eventBroken, echo)

			if got := deliver(t, receiver, testCase.event, testCase.signature); got != testCase.wantStatus {
				t.Fatalf("got status %d, want %d", got, testCase.wantStatus)
			}

			if len(publisher.events) != testCase.wantEvents {
				t.Fatalf("got %d events, want %d", len(publisher.events), testCase.wantEvents)
			}

			if testCase.wantEvents > 0 && publisher.events[0].ID() != "delivery-1" {
				t.Fatalf("got event %s, want the event of the delivery", publisher.events[0].ID())
			}
		})
	}
}

func TestSign(t *testing.T) {
	t.Parallel()

	// The example of GitHub's documentation on validating deliveries.
	got := webhook.Sign([]byte("It's a Secret to Everybody"), []byte("Hello, World!"))
	want := "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"

	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
