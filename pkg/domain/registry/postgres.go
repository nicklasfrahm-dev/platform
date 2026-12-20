package registry

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"
)

const (
	// versionTable records the migrations of the registry, separately from
	// those of the cache and the event bus that share the database.
	versionTable = "registry_db_version"
	// migrationLockID is the advisory lock that serializes migrations of the
	// registry.
	migrationLockID = 0x75707267
	// cleanupLockID is the advisory lock held by the replica that cleans up.
	cleanupLockID = 0x7570636c
	// MaxCleanupRuns is the number of runs kept per policy.
	MaxCleanupRuns = 5

	// policyColumns are the columns policies are read from, see scanPolicy.
	policyColumns = "name, display_name, pattern, priority, older_than, older_than_unit, keep_latest, " +
		"include_deployed, dry_run, last_run, created_at, updated_at"
)

// migrations are the goose migrations of the schema.
//
//go:embed migrations/*.sql
var migrations embed.FS

// PolicyStore persists cleanup policies.
type PolicyStore interface {
	// ListPolicies returns all policies in the order they are evaluated.
	ListPolicies(ctx context.Context) ([]CleanupPolicy, error)
	// GetPolicy returns a policy or ErrPolicyNotFound.
	GetPolicy(ctx context.Context, name string) (CleanupPolicy, error)
	// SetPolicy creates or updates a policy.
	SetPolicy(ctx context.Context, name string, spec CleanupPolicySpec) (CleanupPolicy, error)
	// DeletePolicy deletes a policy or returns ErrPolicyNotFound.
	DeletePolicy(ctx context.Context, name string) error
	// ListRuns returns the last runs of a policy, newest first.
	ListRuns(ctx context.Context, name string) ([]CleanupRun, error)
}

// CleanupStore persists cleanup policies and coordinates the replicas that
// apply them.
type CleanupStore interface {
	PolicyStore
	// RecordRuns stores the last run of policies by name. Policies that were
	// deleted meanwhile are skipped.
	RecordRuns(ctx context.Context, runs map[string]CleanupRun) error
	// Exclusive runs fn unless another replica is running it or it last
	// started less than interval ago. It reports whether fn ran.
	Exclusive(ctx context.Context, interval time.Duration, fn func(context.Context) error) (bool, error)
	// Locked runs fn unless another replica is running a cleanup, without
	// delaying the next one that Exclusive runs. It reports whether fn ran.
	Locked(ctx context.Context, fn func(context.Context) error) (bool, error)
}

// Postgres stores cleanup policies in PostgreSQL.
type Postgres struct {
	pool *pgxpool.Pool
}

var _ CleanupStore = (*Postgres)(nil)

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

// ListPolicies implements PolicyStore.
func (p *Postgres) ListPolicies(ctx context.Context) ([]CleanupPolicy, error) {
	rows, err := p.pool.Query(ctx, "SELECT "+policyColumns+" FROM cleanup_policies ORDER BY priority, name")
	if err != nil {
		return nil, fmt.Errorf("failed to query cleanup policies: %w", err)
	}

	policies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CleanupPolicy, error) {
		return scanPolicy(row)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read cleanup policies: %w", err)
	}

	return policies, nil
}

// GetPolicy implements PolicyStore.
func (p *Postgres) GetPolicy(ctx context.Context, name string) (CleanupPolicy, error) {
	policy, err := scanPolicy(p.pool.QueryRow(ctx,
		"SELECT "+policyColumns+" FROM cleanup_policies WHERE name = $1", name))
	if errors.Is(err, pgx.ErrNoRows) {
		return CleanupPolicy{}, fmt.Errorf("%w: %s", ErrPolicyNotFound, name)
	}

	if err != nil {
		return CleanupPolicy{}, fmt.Errorf("failed to read cleanup policy %s: %w", name, err)
	}

	return policy, nil
}

// SetPolicy implements PolicyStore. The last run is kept.
func (p *Postgres) SetPolicy(ctx context.Context, name string, spec CleanupPolicySpec) (CleanupPolicy, error) {
	policy, err := scanPolicy(p.pool.QueryRow(ctx, `
		INSERT INTO cleanup_policies
			(name, display_name, pattern, priority, older_than, older_than_unit, keep_latest, include_deployed,
			dry_run)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (name) DO UPDATE SET
			display_name = excluded.display_name,
			pattern = excluded.pattern,
			priority = excluded.priority,
			older_than = excluded.older_than,
			older_than_unit = excluded.older_than_unit,
			keep_latest = excluded.keep_latest,
			include_deployed = excluded.include_deployed,
			dry_run = excluded.dry_run,
			updated_at = now()
		RETURNING `+policyColumns,
		name, spec.DisplayName, spec.Pattern, spec.Priority, spec.OlderThan, ageUnit(spec.OlderThanUnit),
		spec.KeepLatest, spec.IncludeDeployed, spec.DryRun,
	))
	if err != nil {
		return CleanupPolicy{}, fmt.Errorf("failed to store cleanup policy %s: %w", name, err)
	}

	return policy, nil
}

// DeletePolicy implements PolicyStore.
func (p *Postgres) DeletePolicy(ctx context.Context, name string) error {
	tag, err := p.pool.Exec(ctx, "DELETE FROM cleanup_policies WHERE name = $1", name)
	if err != nil {
		return fmt.Errorf("failed to delete cleanup policy %s: %w", name, err)
	}

	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ErrPolicyNotFound, name)
	}

	return nil
}

// RecordRuns implements CleanupStore.
// The last MaxCleanupRuns runs of every policy are kept.
func (p *Postgres) RecordRuns(ctx context.Context, runs map[string]CleanupRun) error {
	batch := &pgx.Batch{}

	for name, run := range runs {
		data, err := json.Marshal(run)
		if err != nil {
			return fmt.Errorf("failed to encode run of cleanup policy %s: %w", name, err)
		}

		batch.Queue("UPDATE cleanup_policies SET last_run = $2 WHERE name = $1", name, data)
		batch.Queue(`
			INSERT INTO cleanup_runs (policy, started_at, run)
			SELECT name, $2, $3 FROM cleanup_policies WHERE name = $1
			ON CONFLICT (policy, started_at) DO UPDATE SET run = excluded.run`, name, run.StartedAt, data)
		batch.Queue(`
			DELETE FROM cleanup_runs WHERE policy = $1 AND started_at < (
				SELECT started_at FROM cleanup_runs WHERE policy = $1
				ORDER BY started_at DESC OFFSET $2 - 1 LIMIT 1
			)`, name, MaxCleanupRuns)
	}

	err := pgx.BeginFunc(ctx, p.pool, func(transaction pgx.Tx) error {
		return transaction.SendBatch(ctx, batch).Close()
	})
	if err != nil {
		return fmt.Errorf("failed to record cleanup runs: %w", err)
	}

	return nil
}

// ListRuns implements PolicyStore.
func (p *Postgres) ListRuns(ctx context.Context, name string) ([]CleanupRun, error) {
	rows, err := p.pool.Query(ctx,
		"SELECT run FROM cleanup_runs WHERE policy = $1 ORDER BY started_at DESC LIMIT $2", name, MaxCleanupRuns)
	if err != nil {
		return nil, fmt.Errorf("failed to query runs of cleanup policy %s: %w", name, err)
	}

	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CleanupRun, error) {
		var run CleanupRun

		err := row.Scan(&run)

		return run, err //nolint:wrapcheck // Wrapped below.
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read runs of cleanup policy %s: %w", name, err)
	}

	return runs, nil
}

// Exclusive implements CleanupStore. The session lock is released when the
// connection closes, so that a replica that dies while cleaning up does not
// block the others.
func (p *Postgres) Exclusive(
	ctx context.Context,
	interval time.Duration,
	cleanup func(context.Context) error,
) (bool, error) {
	return p.withLock(ctx, func(conn *pgxpool.Conn) (bool, error) {
		// The clock of the database is shared by all replicas.
		var started bool

		err := conn.QueryRow(ctx, `
			INSERT INTO cleanup_state AS s (started_at) VALUES (now())
			ON CONFLICT (id) DO UPDATE SET started_at = now(), finished_at = NULL, error = NULL
			WHERE s.started_at <= now() - make_interval(secs => $1)
			RETURNING true`, interval.Seconds()).Scan(&started)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("failed to start cleanup: %w", err)
		}

		runErr := cleanup(ctx)

		var message *string

		if runErr != nil {
			text := runErr.Error()
			message = &text
		}

		_, err = conn.Exec(context.WithoutCancel(ctx),
			"UPDATE cleanup_state SET finished_at = now(), error = $1", message)
		if err != nil {
			return true, errors.Join(runErr, fmt.Errorf("failed to finish cleanup: %w", err))
		}

		return true, runErr
	})
}

// Locked implements CleanupStore.
func (p *Postgres) Locked(ctx context.Context, cleanup func(context.Context) error) (bool, error) {
	return p.withLock(ctx, func(*pgxpool.Conn) (bool, error) {
		return true, cleanup(ctx)
	})
}

// withLock runs locked while holding the cleanup lock on a connection of its own,
// or reports that it did not run if another replica holds it.
func (p *Postgres) withLock(ctx context.Context, locked func(*pgxpool.Conn) (bool, error)) (bool, error) {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to acquire connection: %w", err)
	}
	defer conn.Release()

	var acquired bool

	err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", cleanupLockID).Scan(&acquired)
	if err != nil {
		return false, fmt.Errorf("failed to lock cleanup: %w", err)
	}

	if !acquired {
		return false, nil
	}

	defer unlock(ctx, conn)

	return locked(conn)
}

// unlock releases the cleanup lock. If that fails, the connection is closed,
// which releases it, too, instead of returning it to the pool with the lock.
func unlock(ctx context.Context, conn *pgxpool.Conn) {
	ctx = context.WithoutCancel(ctx)

	_, err := conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", cleanupLockID)
	if err != nil {
		_ = conn.Conn().Close(ctx)
	}
}

// migrate applies the migrations of the registry.
func (p *Postgres) migrate(ctx context.Context) error {
	fsys, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return fmt.Errorf("failed to open migrations: %w", err)
	}

	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(migrationLockID))
	if err != nil {
		return fmt.Errorf("failed to create migration lock: %w", err)
	}

	store, err := database.NewStore(database.DialectPostgres, versionTable)
	if err != nil {
		return fmt.Errorf("failed to create migration store: %w", err)
	}

	db := stdlib.OpenDBFromPool(p.pool)
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectCustom, db, fsys,
		goose.WithStore(store),
		goose.WithSessionLocker(locker),
	)
	if err != nil {
		return fmt.Errorf("failed to prepare migrations: %w", err)
	}

	_, err = provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("failed to migrate database: %w", err)
	}

	return nil
}

// scanPolicy reads a policy from the columns in policyColumns.
func scanPolicy(row pgx.Row) (CleanupPolicy, error) {
	var (
		name    string
		spec    CleanupPolicySpec
		status  CleanupPolicyStatus
		lastRun []byte
	)

	err := row.Scan(&name, &spec.DisplayName, &spec.Pattern, &spec.Priority, &spec.OlderThan, &spec.OlderThanUnit,
		&spec.KeepLatest, &spec.IncludeDeployed, &spec.DryRun, &lastRun, &status.CreatedAt, &status.UpdatedAt)
	if err != nil {
		return CleanupPolicy{}, err //nolint:wrapcheck // Wrapped by the callers.
	}

	if lastRun != nil {
		status.LastRun = &CleanupRun{}

		err = json.Unmarshal(lastRun, status.LastRun)
		if err != nil {
			return CleanupPolicy{}, fmt.Errorf("failed to decode last run of %s: %w", name, err)
		}
	}

	return newPolicy(name, spec, status), nil
}

// ageUnit returns the unit of an age, which is days by default.
func ageUnit(unit AgeUnit) AgeUnit {
	if unit == "" {
		return AgeUnitDays
	}

	return unit
}

func newPolicy(name string, spec CleanupPolicySpec, status CleanupPolicyStatus) CleanupPolicy {
	return CleanupPolicy{
		APIVersion: meta.APIVersion,
		Kind:       KindCleanupPolicy,
		Metadata:   meta.Object(name, ""),
		Spec:       spec,
		Status:     status,
	}
}
