package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"golang.org/x/sync/singleflight"
)

const (
	// DefaultTTL is the age after which cached resources are revalidated.
	DefaultTTL = 5 * time.Minute

	// refreshTimeout bounds a single refresh.
	refreshTimeout = 2 * time.Minute
	// loadAttempts is how often a refresh is attempted if the configuration
	// changes while resources are built.
	loadAttempts = 2
	// refreshKey is the singleflight key of refreshes, of which there is one
	// per collection.
	refreshKey = "refresh"
)

var errRevisionChanged = errors.New("configuration changed during refresh")

// RevisionFunc returns the revision of the configuration that this replica
// serves.
type RevisionFunc func(ctx context.Context) (Revision, error)

// LoadFunc builds all resources of a kind and returns the commit they were
// built from.
type LoadFunc[T any] func(ctx context.Context) ([]T, string, error)

// KeyFunc returns the scope and the name of a resource.
type KeyFunc[T any] func(resource T) (string, string)

// Options configure collections.
type Options struct {
	Store    Store
	Revision RevisionFunc
	// TTL is the age after which resources are revalidated.
	TTL    time.Duration
	Logger *slog.Logger
	// Publisher, if set, announces every refresh, so that all replicas
	// show the refreshed resources.
	Publisher eventbus.Publisher
}

// Collection caches all resources of one kind with stale-while-revalidate
// semantics:
//
//   - Resources younger than the TTL are served as they are.
//   - Older resources are still served while they are refreshed in the
//     background.
//   - Resources built from an older commit than the configuration this
//     replica serves, or written with an older version of the table, are
//     refreshed before they are served, so that new commits and changes of
//     the resources show up without waiting for the TTL.
//   - Only the very first read of an empty table has to wait for a refresh.
//
// Concurrent refreshes within a replica are deduplicated.
type Collection[T any] struct {
	opts  Options
	table Table
	load  LoadFunc[T]
	key   KeyFunc[T]
	now   func() time.Time
	group singleflight.Group
}

// NewCollection creates a collection that caches the resources built by load
// in table.
func NewCollection[T any](opts Options, table Table, load LoadFunc[T], key KeyFunc[T]) *Collection[T] {
	return &Collection[T]{opts: opts, table: table, load: load, key: key, now: time.Now}
}

// Warm fills the table if it is empty or outdated and revalidates it in the
// background if it is stale. It is called on startup so that the first
// request does not have to wait for a refresh.
func (c *Collection[T]) Warm(ctx context.Context) error {
	return c.read(ctx, func(ctx context.Context) (State, error) {
		return c.opts.Store.State(ctx, c.table)
	})
}

// Refresh rebuilds the table, regardless of its age, unless it was refreshed
// after since by any replica. It is called when the resources changed outside
// of the repository, such as when a package was published, at the time of
// the change. A refresh in flight on this replica is not joined, as it may
// have started before the change. It reports whether it refreshed the table.
func (c *Collection[T]) Refresh(ctx context.Context, since time.Time) (bool, error) {
	fresh, err := c.RefreshedSince(ctx, since)
	if err != nil || fresh {
		return false, err
	}

	c.group.Forget(refreshKey)

	_, err = c.refresh(ctx)
	if err != nil {
		return false, err
	}

	return true, nil
}

// RefreshedSince reports whether the table was refreshed after since.
func (c *Collection[T]) RefreshedSince(ctx context.Context, since time.Time) (bool, error) {
	state, err := c.opts.Store.State(ctx, c.table)
	if errors.Is(err, ErrNotCached) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("failed to read state of %s: %w", c.table.Name, err)
	}

	return state.RefreshedAt.After(since), nil
}

// List returns all resources of a scope, or of the whole table if it is
// unscoped, together with the state they were read at.
func (c *Collection[T]) List(ctx context.Context, scope string) ([]T, State, error) {
	return c.list(ctx, c.table, scope)
}

// ListAll returns the resources of all scopes in the order they were stored,
// together with the state they were read at.
func (c *Collection[T]) ListAll(ctx context.Context) ([]T, State, error) {
	// Without a scope, the store reads the table as a whole.
	return c.list(ctx, Table{Name: c.table.Name, Version: c.table.Version}, "")
}

func (c *Collection[T]) list(ctx context.Context, table Table, scope string) ([]T, State, error) {
	var raw []json.RawMessage

	var state State

	err := c.read(ctx, func(ctx context.Context) (State, error) {
		var err error

		state, raw, err = c.opts.Store.List(ctx, table, scope)

		return state, err //nolint:wrapcheck // read wraps unexpected errors.
	})
	if err != nil {
		return nil, State{}, err
	}

	resources := make([]T, 0, len(raw))

	for _, data := range raw {
		var resource T

		err := json.Unmarshal(data, &resource)
		if err != nil {
			return nil, State{}, fmt.Errorf("failed to decode %s: %w", c.table.Name, err)
		}

		resources = append(resources, resource)
	}

	return resources, state, nil
}

// Get returns a single resource together with the state it was read at. It
// returns ErrNotFound if the resource does not exist.
//
//nolint:ireturn // The resource is of the type the collection caches.
func (c *Collection[T]) Get(ctx context.Context, scope, name string) (T, State, error) {
	var resource T

	var raw json.RawMessage

	var state State

	err := c.read(ctx, func(ctx context.Context) (State, error) {
		var err error

		state, raw, err = c.opts.Store.Get(ctx, c.table, scope, name)

		return state, err //nolint:wrapcheck // read wraps unexpected errors.
	})
	if err != nil {
		return resource, state, err
	}

	err = json.Unmarshal(raw, &resource)
	if err != nil {
		return resource, State{}, fmt.Errorf("failed to decode %s: %w", c.table.Name, err)
	}

	return resource, state, nil
}

// read runs fetch against the store, refreshing the table first if it is
// empty and again before serving it if it is outdated. ErrNotFound is passed
// through after the freshness of the table has been checked.
func (c *Collection[T]) read(ctx context.Context, fetch func(ctx context.Context) (State, error)) error {
	state, err := fetch(ctx)
	if errors.Is(err, ErrNotCached) {
		_, err = c.refresh(ctx)
		if err != nil {
			return err
		}

		_, err = fetch(ctx)

		return err
	}

	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("failed to read %s: %w", c.table.Name, err)
	}

	if c.outdated(ctx, state) {
		// Serve the outdated resources if they cannot be refreshed.
		_, refreshErr := c.refresh(ctx)
		if refreshErr == nil {
			_, err = fetch(ctx)
		}

		return err
	}

	if c.now().Sub(state.RefreshedAt) >= c.opts.TTL {
		c.start(ctx)
	}

	return err
}

// outdated reports whether the resources were written with an older version
// of the table or built from an older commit than the configuration this
// replica serves. Resources built from a newer commit by another replica are
// not outdated.
func (c *Collection[T]) outdated(ctx context.Context, state State) bool {
	if state.Version < c.table.Version {
		return true
	}

	current, err := c.opts.Revision(ctx)
	if err != nil {
		return false
	}

	return current.Commit != state.Revision.Commit && !state.Revision.CommittedAt.After(current.CommittedAt)
}

// refresh refreshes the table and waits for the result. The refresh itself
// continues if ctx is cancelled, as other callers may be waiting for it.
func (c *Collection[T]) refresh(ctx context.Context) (State, error) {
	select {
	case <-ctx.Done():
		return State{}, fmt.Errorf("failed to refresh %s: %w", c.table.Name, ctx.Err())
	case result := <-c.start(ctx):
		if result.Err != nil {
			return State{}, result.Err
		}

		state, _ := result.Val.(State)

		return state, nil
	}
}

// start starts a refresh of the table unless one is already in flight.
func (c *Collection[T]) start(ctx context.Context) <-chan singleflight.Result {
	return c.group.DoChan(refreshKey, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()

		state, err := c.replace(ctx)
		if err != nil {
			c.opts.Logger.WarnContext(ctx, "Failed to refresh cache",
				slog.String("table", c.table.Name),
				slog.Any("error", err),
			)

			return nil, err
		}

		c.publishRefreshed(ctx, state)

		return state, nil
	})
}

// replace builds all resources and atomically replaces the table with them.
func (c *Collection[T]) replace(ctx context.Context) (State, error) {
	for range loadAttempts {
		// The resources are as fresh as the start of the load, which
		// Refresh compares with the time of changes outside the repository.
		startedAt := c.now()

		resources, commit, err := c.load(ctx)
		if err != nil {
			return State{}, fmt.Errorf("failed to load %s: %w", c.table.Name, err)
		}

		revision, err := c.opts.Revision(ctx)
		if err != nil {
			return State{}, fmt.Errorf("failed to get revision: %w", err)
		}

		// The configuration may have moved on while the resources were built,
		// in which case the commit time would not match the resources.
		if revision.Commit != commit {
			continue
		}

		rows, err := c.rows(resources)
		if err != nil {
			return State{}, err
		}

		state, err := c.opts.Store.Replace(ctx, c.table,
			State{Revision: revision, RefreshedAt: startedAt, Version: c.table.Version}, rows)
		if err != nil {
			return State{}, fmt.Errorf("failed to replace %s: %w", c.table.Name, err)
		}

		return state, nil
	}

	return State{}, fmt.Errorf("failed to refresh %s: %w", c.table.Name, errRevisionChanged)
}

func (c *Collection[T]) rows(resources []T) ([]Row, error) {
	rows := make([]Row, 0, len(resources))

	for _, resource := range resources {
		data, err := json.Marshal(resource)
		if err != nil {
			return nil, fmt.Errorf("failed to encode %s: %w", c.table.Name, err)
		}

		scope, name := c.key(resource)
		rows = append(rows, Row{Scope: scope, Name: name, Data: data})
	}

	return rows, nil
}
