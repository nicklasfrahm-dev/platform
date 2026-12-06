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
}

// The tables of the cache, as created by the migrations.
//
//nolint:gochecknoglobals // The tables are fixed by the migrations.
var (
	Services  = Table{Name: "services"}
	Instances = Table{Name: "instances", Scope: "service"}
	Charts    = Table{Name: "charts"}
	Clusters  = Table{Name: "clusters"}
	Machines  = Table{Name: "machines"}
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
	// rows if they were built from a newer commit and returns the state that
	// is stored afterwards.
	Replace(ctx context.Context, table Table, state State, rows []Row) (State, error)
	// List returns the resources of a table in the order they were stored. In
	// scoped tables, only the resources of the given scope are returned.
	List(ctx context.Context, table Table, scope string) (State, []json.RawMessage, error)
	// Get returns a single resource. It returns the state and ErrNotFound if
	// the resource does not exist.
	Get(ctx context.Context, table Table, scope, name string) (State, json.RawMessage, error)
}
