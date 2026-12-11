package cache

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

const (
	// EventRefreshed is published once a replica refreshed a table, which
	// all replicas share, so that they show the refreshed resources. Its
	// subject is the name of the table.
	EventRefreshed = eventbus.TypePrefix + "cache.refreshed.v1"

	// EventSource is the source of all cache events.
	EventSource = "/cache"
)

// EventTypes are the types of all cache events.
//
//nolint:gochecknoglobals // A fixed list, like the constants it holds.
var EventTypes = []string{EventRefreshed}

// refreshedData is the data of EventRefreshed.
type refreshedData struct {
	// Table is the name of the refreshed table.
	Table string `json:"table"`
	// Commit is the commit the resources were built from.
	Commit string `json:"commit"`
	// RefreshedAt is when the refresh started.
	RefreshedAt time.Time `json:"refreshedAt"`
}

// NewRefreshedEvent creates the event of a refresh of table that resulted in
// state. Its ID is derived from both, so that a refresh whose rows were
// superseded, and that therefore results in the previous state, yields the
// event of the previous refresh, which is only delivered once.
func NewRefreshedEvent(table string, state State) (event.Event, error) {
	refreshedAt := state.RefreshedAt.UTC()
	id := table + ":" + refreshedAt.Format(time.RFC3339Nano)

	evt, err := eventbus.New(EventRefreshed, EventSource, id, table, refreshedAt, refreshedData{
		Table:       table,
		Commit:      state.Revision.Commit,
		RefreshedAt: refreshedAt,
	})
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create cache event: %w", err)
	}

	return evt, nil
}

// publishRefreshed announces a refresh on a best-effort basis: a lost event
// only delays other replicas showing the refreshed resources until they are
// read again.
func (c *Collection[T]) publishRefreshed(ctx context.Context, state State) {
	if c.opts.Publisher == nil {
		return
	}

	evt, err := NewRefreshedEvent(c.table.Name, state)
	if err == nil {
		err = c.opts.Publisher.Publish(ctx, evt)
	}

	if err != nil {
		c.opts.Logger.WarnContext(ctx, "Failed to announce refresh",
			slog.String("table", c.table.Name),
			slog.Any("error", err),
		)
	}
}
