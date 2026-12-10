// Package webhook receives webhooks and publishes them as CloudEvents.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

const (
	// GitHubPath is the path GitHub delivers webhooks to.
	GitHubPath = "/api/v1/webhooks/github"

	// maxPayload is the largest payload GitHub delivers.
	maxPayload = 25 << 20
	// signaturePrefix prefixes the HMAC in the signature header.
	signaturePrefix = "sha256="
)

// ErrInvalidSignature is returned if a delivery is not signed with the secret.
var ErrInvalidSignature = errors.New("invalid signature")

// Delivery is a verified webhook delivery of GitHub.
type Delivery struct {
	// ID is the GUID of the delivery, which GitHub keeps on redelivery.
	ID string
	// Event is the name of the event, such as push or pull_request.
	Event string
	// Payload is the JSON body of the delivery.
	Payload []byte
	// ReceivedAt is when the delivery was received.
	ReceivedAt time.Time
}

// Converter converts a delivery into events. It returns no events for
// deliveries it ignores, such as pushes to other branches.
type Converter func(ctx context.Context, delivery Delivery) ([]event.Event, error)

// GitHub receives the webhooks of a GitHub App, verifies their signature
// and publishes the events that the converters registered for their event
// name create.
type GitHub struct {
	secret     []byte
	publisher  eventbus.Publisher
	converters map[string][]Converter
	logger     *slog.Logger
	now        func() time.Time
}

// NewGitHub creates a receiver of the webhooks signed with secret.
func NewGitHub(secret []byte, publisher eventbus.Publisher, logger *slog.Logger) *GitHub {
	return &GitHub{
		secret:     secret,
		publisher:  publisher,
		converters: make(map[string][]Converter),
		logger:     logger,
		now:        time.Now,
	}
}

// Handle registers a converter for the deliveries of a GitHub event. It must
// be called before the receiver serves requests.
func (g *GitHub) Handle(name string, converter Converter) {
	g.converters[name] = append(g.converters[name], converter)
}

// Register registers the receiver on mux. The route must be public, as
// GitHub authenticates with the signature instead of a token.
func (g *GitHub) Register(mux *http.ServeMux) {
	mux.Handle("POST "+GitHubPath, g)
}

// ServeHTTP implements http.Handler.
func (g *GitHub) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(writer, req.Body, maxPayload))
	if err != nil {
		problem.Write(writer, http.StatusRequestEntityTooLarge, "The payload could not be read.")

		return
	}

	err = g.verify(req.Header.Get("X-Hub-Signature-256"), payload)
	if err != nil {
		problem.Write(writer, http.StatusUnauthorized, err.Error())

		return
	}

	delivery := Delivery{
		ID:         req.Header.Get("X-Github-Delivery"),
		Event:      req.Header.Get("X-Github-Event"),
		Payload:    payload,
		ReceivedAt: g.now(),
	}

	events, err := g.convert(req.Context(), delivery)
	if err != nil {
		problem.BadRequest(writer, req, err)

		return
	}

	if len(events) > 0 {
		err = g.publisher.Publish(req.Context(), events...)
		if err != nil {
			problem.InternalError(writer, req, err)

			return
		}
	}

	g.logger.DebugContext(req.Context(), "Received webhook",
		slog.String("event", delivery.Event),
		slog.String("delivery", delivery.ID),
		slog.Int("events", len(events)),
	)

	writer.WriteHeader(http.StatusAccepted)
}

// convert runs all converters of the delivery's event.
func (g *GitHub) convert(ctx context.Context, delivery Delivery) ([]event.Event, error) {
	var events []event.Event

	for _, converter := range g.converters[delivery.Event] {
		converted, err := converter(ctx, delivery)
		if err != nil {
			return nil, fmt.Errorf("failed to convert %s delivery %s: %w", delivery.Event, delivery.ID, err)
		}

		events = append(events, converted...)
	}

	return events, nil
}

// verify checks the HMAC-SHA256 of the payload, which GitHub computes with
// the webhook secret.
func (g *GitHub) verify(signature string, payload []byte) error {
	encoded, ok := strings.CutPrefix(signature, signaturePrefix)
	if !ok {
		return fmt.Errorf("%w: missing %s signature", ErrInvalidSignature, strings.TrimSuffix(signaturePrefix, "="))
	}

	got, err := hex.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("%w: malformed signature", ErrInvalidSignature)
	}

	mac := hmac.New(sha256.New, g.secret)
	mac.Write(payload)

	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrInvalidSignature
	}

	return nil
}

// Sign returns the signature header GitHub sends for payload, for tests and
// local deliveries.
func Sign(secret, payload []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)

	return signaturePrefix + hex.EncodeToString(mac.Sum(nil))
}
