package ui

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/a-h/templ"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/sse"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/atoms"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

// fragment is a rendered component sent as the named event. htmx swaps it
// into the elements whose sse-swap attribute matches the event name.
type fragment struct {
	event     string
	component templ.Component
}

// renderFunc renders the data fragments of a page.
type renderFunc func(ctx context.Context, req *http.Request) ([]fragment, error)

// subscribeFunc subscribes to changes of data that a page shows. The
// returned function cancels the subscription.
type subscribeFunc func() (<-chan struct{}, func())

// stream serves the event stream of a page. It sends all fragments on
// connect and again whenever a new configuration revision is served or one
// of sources announces a change of the data the page shows, which the
// replicas learn about through the event bus. Nothing is rendered without a
// change; heartbeats only keep the connection alive.
func (r *Router) stream(render renderFunc, sources ...subscribeFunc) http.HandlerFunc {
	return func(response http.ResponseWriter, req *http.Request) {
		// Subscribe before the first render to not miss a change.
		revisions, unsubscribe := r.config.Subscribe()
		defer unsubscribe()

		changes, unsubscribeChanges := subscribeAll(sources)
		defer unsubscribeChanges()

		writer, err := sse.NewWriter(response)
		if err != nil {
			r.logger.ErrorContext(req.Context(), "Failed to open event stream", slog.Any("error", err))

			return
		}

		r.serve(writer, req, render, revisions, changes)
	}
}

// subscribeAll subscribes to all sources and merges their changes into one
// channel, which, like each source, holds at most one pending change.
func subscribeAll(sources []subscribeFunc) (<-chan struct{}, func()) {
	merged := make(chan struct{}, 1)
	done := make(chan struct{})
	unsubscribes := make([]func(), 0, len(sources))

	var forwarders sync.WaitGroup

	for _, source := range sources {
		changes, unsubscribe := source()
		unsubscribes = append(unsubscribes, unsubscribe)

		forwarders.Go(func() { forward(changes, merged, done) })
	}

	return merged, func() {
		close(done)
		forwarders.Wait()

		for _, unsubscribe := range unsubscribes {
			unsubscribe()
		}
	}
}

// forward announces every change of changes on merged until done is closed.
func forward(changes <-chan struct{}, merged chan<- struct{}, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case _, ok := <-changes:
			if !ok {
				return
			}

			// A change that is already pending covers this one.
			select {
			case merged <- struct{}{}:
			default:
			}
		}
	}
}

// serve sends the fragments of a page whenever they may have changed, until
// the client disconnects or the router closes.
func (r *Router) serve(
	writer *sse.Writer,
	req *http.Request,
	render renderFunc,
	revisions <-chan configuration.Revision,
	changes <-chan struct{},
) {
	ctx := req.Context()

	heartbeat := time.NewTicker(r.heartbeat)
	defer heartbeat.Stop()

	for {
		err := r.push(ctx, writer, req, render)
		if err != nil {
			// The client disconnected.
			return
		}

		if !r.await(ctx, writer, heartbeat.C, revisions, changes) {
			return
		}
	}
}

// await waits for the next change of the page and reports whether it
// happened before the stream ended. It keeps the connection alive meanwhile.
func (r *Router) await(
	ctx context.Context,
	writer *sse.Writer,
	heartbeat <-chan time.Time,
	revisions <-chan configuration.Revision,
	changes <-chan struct{},
) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-r.closed:
			return false
		case <-revisions:
			return true
		case <-changes:
			return true
		case <-heartbeat:
			err := writer.Comment("heartbeat")
			if err != nil {
				return false
			}
		}
	}
}

// push renders and sends all fragments of a page. It only returns an error
// if the stream is broken; rendering errors are shown to the user.
func (r *Router) push(ctx context.Context, writer *sse.Writer, req *http.Request, render renderFunc) error {
	fragments, err := render(ctx, req)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to render fragments",
			slog.String("path", req.URL.Path),
			slog.Any("error", err),
		)

		fragments = []fragment{{event: "error", component: components.Alert(err.Error())}}
	} else {
		fragments = append(fragments, fragment{event: "error", component: templ.NopComponent})
	}

	fragments = append(fragments, r.revision(ctx))

	var buf bytes.Buffer

	for _, frag := range fragments {
		buf.Reset()

		err := frag.component.Render(ctx, &buf)
		if err != nil {
			return err //nolint:wrapcheck // Only used to end the stream.
		}

		err = writer.Event(frag.event, buf.Bytes())
		if err != nil {
			return err //nolint:wrapcheck // Only used to end the stream.
		}
	}

	return nil
}

// revision renders the revision shown in the header of every page.
func (r *Router) revision(ctx context.Context) fragment {
	snapshot, err := r.config.Snapshot(ctx)
	if err != nil {
		return fragment{event: "revision", component: atoms.Badge("unavailable", atoms.ToneWarning)}
	}

	return fragment{event: "revision", component: components.Revision(snapshot.Revision)}
}
