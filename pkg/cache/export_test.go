package cache

import (
	"context"
	"time"

	"golang.org/x/sync/singleflight"
)

// SetClock replaces the clock of the collection.
func (c *Collection[T]) SetClock(now func() time.Time) {
	c.now = now
}

// StartRefresh starts a refresh unless one is in flight.
func (c *Collection[T]) StartRefresh(ctx context.Context) <-chan singleflight.Result {
	return c.start(ctx)
}
