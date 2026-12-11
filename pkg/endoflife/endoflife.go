// Package endoflife reads product lifecycles from endoflife.date.
package endoflife

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// DefaultURL is the base URL of the public endoflife.date API.
	DefaultURL = "https://endoflife.date"
	// DefaultTTL is how long lifecycles are cached. They change rarely.
	DefaultTTL = 6 * time.Hour

	requestTimeout = 30 * time.Second
	dateLayout     = time.DateOnly
)

// ErrRequest is returned if endoflife.date answers with an unexpected status.
var ErrRequest = errors.New("endoflife.date request failed")

// Milestone is the end of a lifecycle phase. endoflife.date reports it either
// as a date or, if the date is unknown, as whether it has been reached.
type Milestone struct {
	// Date is the day the milestone is reached. It is zero if unknown.
	Date time.Time
	// Reached reports whether the milestone has been reached if Date is zero.
	Reached bool
}

// Passed reports whether the milestone has been reached at now.
func (m Milestone) Passed(now time.Time) bool {
	if m.Date.IsZero() {
		return m.Reached
	}

	return !now.Before(m.Date)
}

// UnmarshalJSON accepts a date in the form 2006-01-02 or a boolean.
func (m *Milestone) UnmarshalJSON(data []byte) error {
	if bytes.HasPrefix(data, []byte(`"`)) {
		var value string

		err := json.Unmarshal(data, &value)
		if err != nil {
			return fmt.Errorf("failed to decode milestone: %w", err)
		}

		m.Date, err = time.Parse(dateLayout, value)
		if err != nil {
			return fmt.Errorf("failed to parse milestone: %w", err)
		}

		return nil
	}

	err := json.Unmarshal(data, &m.Reached)
	if err != nil {
		return fmt.Errorf("failed to decode milestone: %w", err)
	}

	return nil
}

// Cycle is a release cycle of a product, such as Kubernetes 1.37.
type Cycle struct {
	// Cycle is the name of the release cycle, such as "1.37".
	Cycle string `json:"cycle"`
	// Support ends active support. Afterwards only critical fixes are made.
	Support Milestone `json:"support"`
	// EOL ends all support.
	EOL Milestone `json:"eol"`
	// Latest is the latest release of the cycle, such as "1.37.3".
	Latest string `json:"latest"`
}

type cacheEntry struct {
	cycles    []Cycle
	fetchedAt time.Time
}

// Client reads lifecycles from endoflife.date and caches them.
type Client struct {
	baseURL string
	ttl     time.Duration
	client  *http.Client
	now     func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
}

// NewClient creates a client for the endoflife.date API at baseURL.
func NewClient(baseURL string, ttl time.Duration) *Client {
	return &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		ttl:     ttl,
		client:  telemetry.NewHTTPClient(requestTimeout),
		now:     time.Now,
		cache:   make(map[string]cacheEntry),
	}
}

// Cycles returns the release cycles of a product, newest first. If a refresh
// fails, the previously fetched cycles are returned instead of the error.
func (c *Client) Cycles(ctx context.Context, product string) ([]Cycle, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, cached := c.cache[product]
	if cached && c.now().Sub(entry.fetchedAt) < c.ttl {
		return entry.cycles, nil
	}

	cycles, err := c.fetch(ctx, product)
	if err != nil {
		if cached {
			return entry.cycles, nil
		}

		return nil, err
	}

	c.cache[product] = cacheEntry{cycles: cycles, fetchedAt: c.now()}

	return cycles, nil
}

func (c *Client) fetch(ctx context.Context, product string) ([]Cycle, error) {
	endpoint := c.baseURL + "/api/" + url.PathEscape(product) + ".json"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to request lifecycle of %s: %w", product, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: unexpected status %s", ErrRequest, resp.Status)
	}

	var cycles []Cycle

	err = json.NewDecoder(resp.Body).Decode(&cycles)
	if err != nil {
		return nil, fmt.Errorf("failed to decode lifecycle of %s: %w", product, err)
	}

	return cycles, nil
}
