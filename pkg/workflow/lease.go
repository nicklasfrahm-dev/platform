package workflow

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"
)

const (
	// DefaultLeaseTTL is how long the lease of an executor lasts without
	// being renewed. Once it expired, the other executors take over the
	// workflows of the executor.
	DefaultLeaseTTL = 30 * time.Second
	// renewalsPerTTL is how often an executor renews its lease per TTL.
	renewalsPerTTL = 6
	// reapsPerTTL is how often an executor looks for stale executors per
	// TTL. It also bounds a renewal and a reap to a share of the TTL.
	reapsPerTTL = 3
	// fenceShare is the share of the TTL after which an executor that could
	// not renew its lease stops its workflows, and how long it waits for them
	// to stop. Both together end before the lease expires, so that the
	// workflows have stopped when other executors take them over.
	fenceShare = 3
	// leaseVersionTable records the migrations of the leases.
	leaseVersionTable = "workflow_db_version"
	// leaseMigrationLockID is the advisory lock that serializes the
	// migrations of the leases.
	leaseMigrationLockID = 0x75707766
)

// leaseMigrations are the goose migrations of the leases.
//
//go:embed migrations/*.sql
var leaseMigrations embed.FS

// ErrFenced is the cause passed to DBOSConfig.OnFenced if the engine could
// not renew its lease in time and stopped its workflows, which other
// executors take over.
var ErrFenced = errors.New("workflow lease lost")

// errNoRecovery is returned if DBOS cannot recover the workflows of other
// executors.
var errNoRecovery = errors.New("workflow engine cannot recover workflows of other executors")

// recoverer recovers the pending workflows of other executors by enqueuing
// them again, so that any executor runs them. DBOS implements it for its
// commercial Conductor in dbos/enterprise.go, which is MIT licensed like the
// rest of DBOS Transact. It is not part of the documented API, so a test
// pins it.
type recoverer interface {
	RecoverPendingWorkflows(executorIDs []string) ([]dbos.WorkflowHandle[any], error)
}

// leases stores the leases of the executors in the database of the
// workflows. Leases expire by the clock of the database, which all executors
// share.
type leases struct {
	pool *pgxpool.Pool
}

// openLeases connects to the database at url and migrates the leases.
func openLeases(ctx context.Context, url string) (*leases, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to workflow leases: %w", err)
	}

	store := &leases{pool: pool}

	err = store.migrate(ctx)
	if err != nil {
		pool.Close()

		return nil, err
	}

	return store, nil
}

// migrate applies the migrations of the leases.
func (l *leases) migrate(ctx context.Context) error {
	fsys, err := fs.Sub(leaseMigrations, "migrations")
	if err != nil {
		return fmt.Errorf("failed to open lease migrations: %w", err)
	}

	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(leaseMigrationLockID))
	if err != nil {
		return fmt.Errorf("failed to create lease migration lock: %w", err)
	}

	store, err := database.NewStore(database.DialectPostgres, leaseVersionTable)
	if err != nil {
		return fmt.Errorf("failed to create lease migration store: %w", err)
	}

	db := stdlib.OpenDBFromPool(l.pool)
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectCustom, db, fsys,
		goose.WithStore(store),
		goose.WithSessionLocker(locker),
	)
	if err != nil {
		return fmt.Errorf("failed to prepare lease migrations: %w", err)
	}

	_, err = provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("failed to migrate workflow leases: %w", err)
	}

	return nil
}

// renew acquires or renews the lease of executor.
func (l *leases) renew(ctx context.Context, executor, version string) error {
	_, err := l.pool.Exec(ctx, `
		INSERT INTO workflow_executors (executor_id, application_version, renewed_at)
		VALUES ($1, $2, now())
		ON CONFLICT (executor_id) DO UPDATE
		SET application_version = excluded.application_version, renewed_at = excluded.renewed_at`,
		executor, version)
	if err != nil {
		return fmt.Errorf("failed to renew lease of executor %s: %w", executor, err)
	}

	return nil
}

// release releases the lease of executor, so that the other executors take
// over its workflows right away.
func (l *leases) release(ctx context.Context, executor string) error {
	_, err := l.pool.Exec(ctx, `DELETE FROM workflow_executors WHERE executor_id = $1`, executor)
	if err != nil {
		return fmt.Errorf("failed to release lease of executor %s: %w", executor, err)
	}

	return nil
}

// live deletes the leases that expired after ttl and returns the executors
// whose lease lasts.
func (l *leases) live(ctx context.Context, ttl time.Duration) ([]string, error) {
	_, err := l.pool.Exec(ctx, `
		DELETE FROM workflow_executors WHERE renewed_at < now() - $1 * interval '1 second'`,
		ttl.Seconds())
	if err != nil {
		return nil, fmt.Errorf("failed to delete expired leases: %w", err)
	}

	rows, err := l.pool.Query(ctx, `SELECT executor_id FROM workflow_executors`)
	if err != nil {
		return nil, fmt.Errorf("failed to list leases: %w", err)
	}

	executors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("failed to list leases: %w", err)
	}

	return executors, nil
}

// close closes the connections of the leases.
func (l *leases) close() {
	l.pool.Close()
}

// staleExecutors returns the executors of pending workflows that have no
// lease, other than self, which runs.
func staleExecutors(pending []dbos.WorkflowStatus, live []string, self string) []string {
	var stale []string

	for _, workflow := range pending {
		executor := workflow.ExecutorID
		if executor == self || slices.Contains(live, executor) || slices.Contains(stale, executor) {
			continue
		}

		stale = append(stale, executor)
	}

	return stale
}

// loop is a goroutine that runs until it is stopped or returns.
type loop struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// startLoop runs run in a goroutine with a context that stop cancels.
func startLoop(ctx context.Context, run func(ctx context.Context)) *loop {
	ctx, cancel := context.WithCancel(ctx)
	running := &loop{cancel: cancel, done: make(chan struct{})}

	go func() {
		defer close(running.done)

		run(ctx)
	}()

	return running
}

// stop stops the loop and waits until it returned.
func (l *loop) stop() {
	if l == nil {
		return
	}

	l.cancel()
	<-l.done
}

// renew renews the lease of the engine, bounded to the interval of the
// renewals.
func (d *DBOS) renew(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, d.ttl/renewalsPerTTL)
	defer cancel()

	return d.leases.renew(ctx, d.executorID, d.version)
}

// keepLease renews the lease of the engine, last renewed at renewed. If it
// was not renewed for a share of the TTL, the engine stops its workflows
// before the lease expires and other executors take them over. As every
// renewal is bounded to its interval, that is noticed at most half of the
// TTL after the last renewal.
func (d *DBOS) keepLease(ctx context.Context, renewed time.Time) {
	ticker := time.NewTicker(d.ttl / renewalsPerTTL)
	defer ticker.Stop()

	var err error

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		if time.Since(renewed) > d.ttl/fenceShare {
			cause := fmt.Errorf("%w: not renewed since %s", ErrFenced, renewed.Format(time.RFC3339))
			if err != nil {
				cause = fmt.Errorf("%w: %w", cause, err)
			}

			go d.fence(cause) //nolint:contextcheck // The engine shuts down beyond the loop that ends here.

			return
		}

		// The lease lasts from before the renewal was sent.
		sent := time.Now()

		err = d.renew(ctx)
		if err == nil {
			renewed = sent

			continue
		}

		if ctx.Err() != nil {
			return
		}

		d.logger.WarnContext(ctx, "Failed to renew workflow lease", slog.Any("error", err))
	}
}

// shutdown shuts down the engine, see Shutdown.
func (d *DBOS) shutdown(timeout time.Duration) error {
	d.mu.Lock()
	renewing, reaping := d.renewing, d.reaping
	d.mu.Unlock()

	// The workflows of others are no longer taken over, but the lease is
	// renewed while the workflows of the engine stop.
	reaping.stop()

	err := dbos.Shutdown(d.ctx, timeout)

	renewing.stop()

	defer d.leases.close()

	if err != nil {
		return fmt.Errorf("failed to shut down workflow engine: %w", err)
	}

	ctx, cancel := context.WithTimeout(d.base, timeout)
	defer cancel()

	err = d.leases.release(ctx, d.executorID)
	if err != nil {
		d.logger.WarnContext(ctx, "Failed to release workflow lease", slog.Any("error", err))
	}

	return nil
}

// fence stops the workflows of the engine, as its lease is about to expire,
// and reports it.
func (d *DBOS) fence(cause error) {
	d.logger.Error("Stopping workflows, as their lease was lost", slog.Any("error", cause))

	err := d.Shutdown(d.ttl / fenceShare)
	if err != nil {
		d.logger.Error("Failed to stop workflows", slog.Any("error", err))
	}

	if d.onFenced != nil {
		d.onFenced(cause)
	}
}

// reapEvery takes over the workflows of stale executors right away and then
// periodically.
func (d *DBOS) reapEvery(ctx context.Context) {
	ticker := time.NewTicker(d.ttl / reapsPerTTL)
	defer ticker.Stop()

	for {
		err := d.reap(ctx)
		if err != nil && ctx.Err() == nil {
			d.logger.WarnContext(ctx, "Failed to take over workflows of stale executors", slog.Any("error", err))
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// reap enqueues the pending workflows of the executors without a lease
// again, so that the executors that run take them over. Executors that reap
// at once do not take over a workflow twice, as only pending workflows are
// enqueued again.
func (d *DBOS) reap(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, d.ttl/reapsPerTTL)
	defer cancel()

	pending, err := dbos.ListWorkflows(dbos.From(d.ctx, ctx),
		dbos.WithFilterStatus(dbos.WorkflowStatusPending),
		dbos.WithFilterAppVersion(d.version),
		dbos.WithFilterLoadInput(false),
		dbos.WithFilterLoadOutput(false),
	)
	if err != nil {
		return fmt.Errorf("failed to list pending workflows: %w", err)
	}

	live, err := d.leases.live(ctx, d.ttl)
	if err != nil {
		return err
	}

	stale := staleExecutors(pending, live, d.executorID)
	if len(stale) == 0 {
		return nil
	}

	recovery, ok := d.ctx.(recoverer)
	if !ok {
		return errNoRecovery
	}

	recovered, err := recovery.RecoverPendingWorkflows(stale)
	if err != nil {
		return fmt.Errorf("failed to recover workflows of executors %v: %w", stale, err)
	}

	d.logger.InfoContext(ctx, "Took over workflows of stale executors",
		slog.Any("executors", stale),
		slog.Int("workflows", len(recovered)),
	)

	return nil
}
