package cache

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// lockNamespace is the first key of the advisory locks that serialize
// refreshes of a table. The second key is the hash of the table name.
const lockNamespace = 0x7570

// stateQuery reads the state of the table given as the first argument.
const stateQuery = "SELECT revision, committed_at, refreshed_at, version FROM cache_state WHERE kind = $1"

// migrations are the goose migrations of the schema.
//
//go:embed migrations/*.sql
var migrations embed.FS

// Postgres stores cached resources in PostgreSQL.
type Postgres struct {
	pool *pgxpool.Pool
}

var _ Store = (*Postgres)(nil)

// OpenPostgres connects to the database at url and migrates its schema.
func OpenPostgres(ctx context.Context, url string) (*Postgres, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("failed to configure database: %w", err)
	}

	// Traces the queries of traced operations, such as requests.
	config.ConnConfig.Tracer = otelpgx.NewTracer()

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("failed to configure database: %w", err)
	}

	store := &Postgres{pool: pool}

	err = store.migrate(ctx)
	if err != nil {
		pool.Close()

		return nil, err
	}

	return store, nil
}

// Close closes all connections.
func (p *Postgres) Close() {
	p.pool.Close()
}

// Pool returns the connections to the database, whose schema the migrations
// of the cache create, such as for the tables of other domains.
func (p *Postgres) Pool() *pgxpool.Pool {
	return p.pool
}

// State returns the state of a table.
func (p *Postgres) State(ctx context.Context, table Table) (State, error) {
	return scanState(p.pool.QueryRow(ctx, stateQuery, table.Name))
}

// Replace atomically replaces all rows of a table. Refreshes of the same
// table are serialized, so that a refresh from an older commit or with an
// older version of the table cannot overwrite a newer one.
func (p *Postgres) Replace(ctx context.Context, table Table, state State, rows []Row) (State, error) {
	stored := state

	err := pgx.BeginFunc(ctx, p.pool, func(transaction pgx.Tx) error {
		_, err := transaction.Exec(ctx, "SELECT pg_advisory_xact_lock($1, hashtext($2))", lockNamespace, table.Name)
		if err != nil {
			return fmt.Errorf("failed to lock table: %w", err)
		}

		current, err := scanState(transaction.QueryRow(ctx, stateQuery, table.Name))
		if err != nil && !errors.Is(err, ErrNotCached) {
			return err
		}

		if err == nil && current.Supersedes(state) {
			stored = current

			return nil
		}

		return replaceRows(ctx, transaction, table, state, rows)
	})
	if err != nil {
		return State{}, err //nolint:wrapcheck // The errors are wrapped inside the transaction.
	}

	return stored, nil
}

// List returns the resources of a table, optionally limited to a scope.
func (p *Postgres) List(ctx context.Context, table Table, scope string) (State, []json.RawMessage, error) {
	join, args := "true", []any{table.Name}
	if table.Scope != "" {
		join, args = "t."+pgx.Identifier{table.Scope}.Sanitize()+" = $2", append(args, scope)
	}

	rows, err := p.pool.Query(ctx, selectJoined(table, join)+" ORDER BY t.ordinal", args...)
	if err != nil {
		return State{}, nil, fmt.Errorf("failed to query %s: %w", table.Name, err)
	}

	var state State

	found := false
	resources := []json.RawMessage{}

	for rows.Next() {
		var data []byte

		err := rows.Scan(&state.Revision.Commit, &state.Revision.CommittedAt, &state.RefreshedAt, &state.Version, &data)
		if err != nil {
			return State{}, nil, fmt.Errorf("failed to read %s: %w", table.Name, err)
		}

		found = true

		// A table without rows in the scope is joined to a single null row.
		if data != nil {
			resources = append(resources, data)
		}
	}

	err = rows.Err()
	if err != nil {
		return State{}, nil, fmt.Errorf("failed to read %s: %w", table.Name, err)
	}

	if !found {
		return State{}, nil, ErrNotCached
	}

	return state, resources, nil
}

// Get returns a single resource.
func (p *Postgres) Get(ctx context.Context, table Table, scope, name string) (State, json.RawMessage, error) {
	join, args := "t.name = $2", []any{table.Name, name}
	if table.Scope != "" {
		join, args = "t."+pgx.Identifier{table.Scope}.Sanitize()+" = $3 AND "+join, append(args, scope)
	}

	var state State

	var data []byte

	err := p.pool.QueryRow(ctx, selectJoined(table, join), args...).
		Scan(&state.Revision.Commit, &state.Revision.CommittedAt, &state.RefreshedAt, &state.Version, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return State{}, nil, ErrNotCached
	}

	if err != nil {
		return State{}, nil, fmt.Errorf("failed to read %s: %w", table.Name, err)
	}

	if data == nil {
		return state, nil, ErrNotFound
	}

	return state, data, nil
}

// migrate applies all pending migrations. A session lock makes replicas that
// start at the same time migrate one after the other.
func (p *Postgres) migrate(ctx context.Context) error {
	fsys, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return fmt.Errorf("failed to open migrations: %w", err)
	}

	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("failed to create migration lock: %w", err)
	}

	db := stdlib.OpenDBFromPool(p.pool)
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectPostgres, db, fsys, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("failed to prepare migrations: %w", err)
	}

	_, err = provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("failed to migrate database: %w", err)
	}

	return nil
}

// replaceRows replaces all rows of a table and records its state.
func replaceRows(ctx context.Context, transaction pgx.Tx, table Table, state State, rows []Row) error {
	identifier := pgx.Identifier{table.Name}

	_, err := transaction.Exec(ctx, "DELETE FROM "+identifier.Sanitize())
	if err != nil {
		return fmt.Errorf("failed to clear table: %w", err)
	}

	columns := []string{"name", "ordinal", "data"}
	if table.Scope != "" {
		columns = append([]string{table.Scope}, columns...)
	}

	_, err = transaction.CopyFrom(ctx, identifier, columns, pgx.CopyFromSlice(len(rows), func(i int) ([]any, error) {
		values := []any{rows[i].Name, i, string(rows[i].Data)}
		if table.Scope != "" {
			values = append([]any{rows[i].Scope}, values...)
		}

		return values, nil
	}))
	if err != nil {
		return fmt.Errorf("failed to insert rows: %w", err)
	}

	_, err = transaction.Exec(ctx, `
		INSERT INTO cache_state (kind, revision, committed_at, refreshed_at, version)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (kind) DO UPDATE SET
			revision = excluded.revision,
			committed_at = excluded.committed_at,
			refreshed_at = excluded.refreshed_at,
			version = excluded.version`,
		table.Name, state.Revision.Commit, state.Revision.CommittedAt, state.RefreshedAt, state.Version,
	)
	if err != nil {
		return fmt.Errorf("failed to update state: %w", err)
	}

	return nil
}

// selectJoined selects the state of a table joined with the rows matching
// join, so that both are read from the same snapshot.
func selectJoined(table Table, join string) string {
	return "SELECT s.revision, s.committed_at, s.refreshed_at, s.version, t.data FROM cache_state s " +
		"LEFT JOIN " + pgx.Identifier{table.Name}.Sanitize() + " t ON " + join + " WHERE s.kind = $1"
}

func scanState(row pgx.Row) (State, error) {
	var state State

	err := row.Scan(&state.Revision.Commit, &state.Revision.CommittedAt, &state.RefreshedAt, &state.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return State{}, ErrNotCached
	}

	if err != nil {
		return State{}, fmt.Errorf("failed to read cache state: %w", err)
	}

	return state, nil
}
