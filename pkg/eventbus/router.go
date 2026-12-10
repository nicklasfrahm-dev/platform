package eventbus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/problem"
	"github.com/nicklasfrahm-dev/platform/pkg/sse"
)

// DefaultHeartbeat is the default interval of stream heartbeats.
const DefaultHeartbeat = 15 * time.Second

// errInvalidCursor is returned if a client resumes from a malformed ID.
var errInvalidCursor = errors.New("invalid event ID")

// Log is a log of events that can be watched and replayed.
type Log interface {
	// Watch streams the events received from now on. The channel is closed
	// if the watcher falls behind or the log shuts down.
	Watch() (<-chan Envelope, func())
	// Since returns up to limit events stored after the given sequence.
	Since(ctx context.Context, sequence int64, limit int) ([]Envelope, error)
}

// Router serves the events of a log to API clients.
type Router struct {
	log       Log
	logger    *slog.Logger
	heartbeat time.Duration
}

// NewRouter creates a router that streams the events of log.
func NewRouter(log Log, logger *slog.Logger, heartbeat time.Duration) *Router {
	return &Router{log: log, logger: logger, heartbeat: heartbeat}
}

// Register registers the event stream on mux.
func (r *Router) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/events", r.stream)
}

// stream serves events as server-sent events. Every event is sent in the
// structured JSON format of CloudEvents, named after its type and identified
// by its sequence. Clients resume with the Last-Event-ID header or the after
// query parameter, which replays the stored events after that sequence. The
// type query parameter, which may be repeated, filters events by the prefix
// of their type.
func (r *Router) stream(response http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	query := req.URL.Query()
	prefixes := query["type"]

	after, resume, err := cursor(cmp.Or(req.Header.Get("Last-Event-ID"), query.Get("after")))
	if err != nil {
		problem.BadRequest(response, req, err)

		return
	}

	// Watch before replaying to not miss events stored in between.
	watch, stop := r.log.Watch()
	defer stop()

	writer, err := sse.NewWriter(response)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to open event stream", slog.Any("error", err))

		return
	}

	replayed := make(map[int64]bool)

	if resume {
		err := r.replay(ctx, writer, after, prefixes, replayed)
		if err != nil {
			return
		}
	}

	r.forward(ctx, writer, watch, prefixes, replayed)
}

// forward sends the watched events until the client disconnects or the
// watch ends. Events that were replayed already are skipped.
func (r *Router) forward(
	ctx context.Context,
	writer *sse.Writer,
	watch <-chan Envelope,
	prefixes []string,
	replayed map[int64]bool,
) {
	heartbeat := time.NewTicker(r.heartbeat)
	defer heartbeat.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case envelope, ok := <-watch:
			if !ok {
				// The client fell behind or the server shuts down. It
				// resumes from the last event it received.
				return
			}

			if replayed[envelope.Sequence] || !HasPrefix(envelope.Event, prefixes...) {
				continue
			}

			err := send(writer, envelope)
			if err != nil {
				return
			}
		case <-heartbeat.C:
			err := writer.Comment("heartbeat")
			if err != nil {
				return
			}
		}
	}
}

// replay sends the stored events after the given sequence and records them
// in replayed, so that they are not sent again when they are also watched.
func (r *Router) replay(
	ctx context.Context,
	writer *sse.Writer,
	after int64,
	prefixes []string,
	replayed map[int64]bool,
) error {
	for {
		envelopes, err := r.log.Since(ctx, after, batchSize)
		if err != nil {
			r.logger.WarnContext(ctx, "Failed to replay events", slog.Any("error", err))

			return fmt.Errorf("failed to replay events: %w", err)
		}

		for _, envelope := range envelopes {
			after = envelope.Sequence
			replayed[envelope.Sequence] = true

			if !HasPrefix(envelope.Event, prefixes...) {
				continue
			}

			err := send(writer, envelope)
			if err != nil {
				return err
			}
		}

		if len(envelopes) < batchSize {
			return nil
		}
	}
}

// send writes an event in the structured JSON format of CloudEvents.
func send(writer *sse.Writer, envelope Envelope) error {
	data, err := json.Marshal(envelope.Event)
	if err != nil {
		return fmt.Errorf("failed to encode event: %w", err)
	}

	err = writer.EventWithID(strconv.FormatInt(envelope.Sequence, 10), envelope.Event.Type(), data)
	if err != nil {
		return fmt.Errorf("failed to send event: %w", err)
	}

	return nil
}

// cursor parses the sequence a client resumes after. It reports false if the
// client does not resume.
func cursor(lastEventID string) (int64, bool, error) {
	if lastEventID == "" {
		return 0, false, nil
	}

	sequence, err := strconv.ParseInt(lastEventID, 10, 64)
	if err != nil || sequence < 0 {
		return 0, false, fmt.Errorf("%w: %q", errInvalidCursor, lastEventID)
	}

	return sequence, true, nil
}
