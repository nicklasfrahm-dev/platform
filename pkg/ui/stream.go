package ui

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/a-h/templ"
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

// stream serves the event stream of a page. It sends all fragments on
// connect and again whenever a new configuration revision is loaded.
// Heartbeats keep the connection alive and drive the revalidation of the
// configuration, which in turn publishes new revisions.
func (r *Router) stream(render renderFunc) http.HandlerFunc {
	return r.events(render, false)
}

// poll serves the event stream of a page that also shows data changing
// outside of the configuration, such as pull requests. It sends all fragments
// on every heartbeat, too.
func (r *Router) poll(render renderFunc) http.HandlerFunc {
	return r.events(render, true)
}

func (r *Router) events(render renderFunc, poll bool) http.HandlerFunc {
	return func(response http.ResponseWriter, req *http.Request) {
		ctx := req.Context()

		// Subscribe before the first render to not miss a revision.
		revisions, unsubscribe := r.config.Subscribe()
		defer unsubscribe()

		writer, err := sse.NewWriter(response)
		if err != nil {
			r.logger.ErrorContext(ctx, "Failed to open event stream", slog.Any("error", err))

			return
		}

		heartbeat := time.NewTicker(r.heartbeat)
		defer heartbeat.Stop()

		for dirty := true; ; {
			if dirty {
				err := r.push(ctx, writer, req, render)
				if err != nil {
					// The client disconnected.
					return
				}
			}

			select {
			case <-ctx.Done():
				return
			case <-r.closed:
				return
			case <-revisions:
				dirty = true
			case <-heartbeat.C:
				dirty = poll

				// The result is irrelevant: a new revision arrives via the
				// subscription once it has been loaded.
				_, _ = r.config.Snapshot(ctx)

				err := writer.Comment("heartbeat")
				if err != nil {
					return
				}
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
