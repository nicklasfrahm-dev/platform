// Package cache caches the resources of up in a store shared by all
// replicas. Every kind of resource lives in its own table and is refreshed
// as a whole: a refresh atomically replaces all rows of a table, so readers
// always see a complete set of resources built from a single revision.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	// ErrNotCached is returned if a table has never been filled.
	ErrNotCached = errors.New("not cached")
	// ErrNotFound is returned if a resource does not exist.
	ErrNotFound = errors.New("not found")
)

// Table is a table holding all resources of one kind.
type Table struct {
	// Name is the name of the table, which also identifies the kind.
	Name string
	// Scope is the column that groups resources within the table, such as the
	// service of an instance. Resources of an unscoped table are only
	// identified by their name.
	Scope string
	// Version is the version of the JSON of the resources. Bump it when rows
	// written before a change cannot be read correctly after it, such as when
	// a field is renamed, so that the table is refreshed as soon as the change
	// is deployed instead of serving the old rows until they expire.
	Version int
}

// The tables of the cache, as created by the migrations.
//
//nolint:gochecknoglobals // The tables are fixed by the migrations.
var (
	Services  = Table{Name: "services"}
	Instances = Table{Name: "instances", Scope: "service", Version: 1}
	Charts    = Table{Name: "charts"}
	Clusters  = Table{Name: "clusters", Version: 1}
	Machines  = Table{Name: "machines"}
	Artifacts = Table{Name: "artifacts"}
)

// Revision identifies the configuration commit resources were built from.
type Revision struct {
	Commit      string
	CommittedAt time.Time
}

// State describes the cached resources of a kind.
type State struct {
	Revision    Revision
	RefreshedAt time.Time
	// Version is the version of the table the rows were written with.
	Version int
}

// Supersedes reports whether the stored rows of state s are kept instead of
// being replaced by rows of state next. Rows written with a newer version of
// the table, or from a newer commit with the same version, are kept, so that
// replicas running older code or serving an older commit cannot overwrite
// them.
func (s State) Supersedes(next State) bool {
	if s.Version != next.Version {
		return s.Version > next.Version
	}

	return s.Revision.CommittedAt.After(next.Revision.CommittedAt)
}

// Row is a cached resource.
type Row struct {
	// Scope groups the resource within a scoped table. It is empty in
	// unscoped tables.
	Scope string
	Name  string
	Data  json.RawMessage
}

// Store persists cached resources. Reads return the state of the table
// together with its resources, read consistently, and fail with ErrNotCached
// if the table has never been filled.
type Store interface {
	// State returns the state of a table.
	State(ctx context.Context, table Table) (State, error)
	// Replace atomically replaces all rows of a table. It keeps the stored
	// rows if their state supersedes the given one, see State.Supersedes, and
	// returns the state that is stored afterwards.
	Replace(ctx context.Context, table Table, state State, rows []Row) (State, error)
	// List returns the resources of a table in the order they were stored. In
	// scoped tables, only the resources of the given scope are returned.
	List(ctx context.Context, table Table, scope string) (State, []json.RawMessage, error)
	// Get returns a single resource. It returns the state and ErrNotFound if
	// the resource does not exist.
	Get(ctx context.Context, table Table, scope, name string) (State, json.RawMessage, error)
}
