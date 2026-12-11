package selfupdate

import (
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// DefaultCacheTTL is how long a Cache keeps the releases. The GitHub API
// allows 60 anonymous requests per hour.
const DefaultCacheTTL = 10 * time.Minute

// Cache caches the stable releases of a client, such as for every view of
// the release notes.
type Cache struct {
	client *Client
	ttl    time.Duration
	now    func() time.Time
	group  singleflight.Group

	mu        sync.Mutex
	releases  []Release
	fetchedAt time.Time
}

// NewCache creates a cache of the stable releases of client.
func NewCache(client *Client, ttl time.Duration) *Cache {
	return &Cache{client: client, ttl: ttl, now: time.Now}
}

// Stable returns the stable releases like Client.Stable. If a refresh
// fails, the previously listed releases are returned instead of the error.
func (c *Cache) Stable(ctx context.Context) ([]Release, error) {
	c.mu.Lock()
	releases, fetchedAt := c.releases, c.fetchedAt
	c.mu.Unlock()

	cached := !fetchedAt.IsZero()
	if cached && c.now().Sub(fetchedAt) < c.ttl {
		return releases, nil
	}

	// The refresh is shared, so it must not end with the request that
	// started it; the HTTP client bounds it.
	value, err, _ := c.group.Do("stable", func() (any, error) {
		return c.client.Stable(context.WithoutCancel(ctx))
	})
	if err != nil {
		if cached {
			return releases, nil
		}

		return nil, err //nolint:wrapcheck // The client describes the failure.
	}

	releases, _ = value.([]Release)

	c.mu.Lock()
	c.releases, c.fetchedAt = releases, c.now()
	c.mu.Unlock()

	return releases, nil
}
