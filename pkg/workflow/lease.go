package workflow

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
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
// not renew its lease in time and could not stop its workflows either.
var ErrFenced = errors.New("workflow lease lost")

// ErrUnavailable is returned while the engine stopped its workflows, as it
// lost its lease, until it renewed the lease and launched them again.
var ErrUnavailable = errors.New("workflow engine unavailable")

// errClosing is returned if the engine shuts down while it launches its
// workflows again.
var errClosing = errors.New("workflow engine is shutting down")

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
// TTL after the last renewal. The engine keeps renewing the lease and
// launches the workflows again once it did, so that a database that is
// unavailable for a while degrades the engine instead of stopping it.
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

		if !d.fenceOverdue(renewed, err) {
			return
		}

		// The lease lasts from before the renewal was sent.
		sent := time.Now()

		err = d.renew(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}

			d.logger.WarnContext(ctx, "Failed to renew workflow lease", slog.Any("error", err))

			continue
		}

		renewed = sent

		if !d.relaunchFenced(ctx) {
			return
		}
	}
}

// fenceOverdue stops the workflows if the lease was not renewed for a share
// of the TTL since renewed, where err is why the last renewal failed. It
// reports whether the engine keeps renewing the lease.
func (d *DBOS) fenceOverdue(renewed time.Time, err error) bool {
	if d.isFenced() || time.Since(renewed) <= d.ttl/fenceShare {
		return true
	}

	cause := fmt.Errorf("%w: not renewed since %s", ErrFenced, renewed.Format(time.RFC3339))
	if err != nil {
		cause = fmt.Errorf("%w: %w", cause, err)
	}

	return d.fence(cause)
}

// relaunchFenced launches the workflows again once the lease was renewed, if
// they were stopped as it was lost. It reports whether the engine keeps
// renewing the lease.
func (d *DBOS) relaunchFenced(ctx context.Context) bool {
	if !d.isFenced() {
		return true
	}

	err := d.relaunch()
	if errors.Is(err, errClosing) {
		return false
	}

	if err != nil {
		d.logger.WarnContext(ctx, "Failed to launch workflows again", slog.Any("error", err))
	}

	return true
}

// isFenced reports whether the workflows are stopped, as the engine lost its
// lease.
func (d *DBOS) isFenced() bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.fenced
}

// shutdown shuts down the engine, see Shutdown. Workflows that are launched
// again at once shut down on their own.
func (d *DBOS) shutdown(timeout time.Duration) error {
	d.mu.Lock()
	d.closing = true
	dbosCtx, renewing, reaping := d.ctx, d.renewing, d.reaping
	d.mu.Unlock()

	// The workflows of others are no longer taken over, but the lease is
	// renewed while the workflows of the engine stop.
	reaping.stop()

	err := dbos.Shutdown(dbosCtx, timeout)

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
// so that other executors can take them over. It reports whether they
// stopped. If they did not, they might run twice once other executors took
// them over, which OnFenced reports, so that the process exits.
func (d *DBOS) fence(cause error) bool {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()

		return false
	}

	d.fenced = true
	dbosCtx, reaping := d.ctx, d.reaping
	d.reaping = nil
	d.mu.Unlock()

	d.logger.Error("Stopping workflows, as their lease was lost", slog.Any("error", cause))

	reaping.stop()

	err := dbos.Shutdown(dbosCtx, d.ttl/fenceShare)
	if err == nil {
		return true
	}

	d.logger.Error("Failed to stop workflows", slog.Any("error", err))

	if d.onFenced != nil {
		d.onFenced(cause)
	}

	return false
}

// relaunch launches the workflows again once the lease was renewed after it
// was lost. DBOS cannot launch a context that was shut down again, so the
// workflows and queues are registered with a new one, which resumes the
// pending workflows of the engine like a process that restarted.
func (d *DBOS) relaunch() error {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()

		return errClosing
	}

	workflows, queues := maps.Clone(d.workflows), maps.Clone(d.queues)
	d.mu.Unlock()

	dbosCtx, err := dbos.NewContext(d.base, d.config)
	if err != nil {
		return fmt.Errorf("failed to create workflow engine: %w", err)
	}

	for name, workflow := range workflows {
		dbos.RegisterWorkflow(dbosCtx, workflow.run, dbos.WithWorkflowName(name), dbos.WithInstance(workflow))
	}

	for name, registered := range queues {
		queues[name], err = registerQueue(dbosCtx, name, registered.partitioned)
		if err != nil {
			return errors.Join(err, dbos.Shutdown(dbosCtx, d.ttl/fenceShare))
		}
	}

	// A failed launch shuts the context down.
	err = dbos.Launch(dbosCtx)
	if err != nil {
		return fmt.Errorf("failed to launch workflow engine: %w", err)
	}

	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()

		return errors.Join(errClosing, dbos.Shutdown(dbosCtx, d.ttl/fenceShare))
	}

	d.ctx, d.queues, d.fenced = dbosCtx, queues, false
	d.reaping = startLoop(d.base, d.reapEvery)
	d.mu.Unlock()

	d.logger.Warn("Launched workflows again, as their lease was renewed")

	return nil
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

	d.mu.Lock()
	dbosCtx := d.ctx
	d.mu.Unlock()

	pending, err := dbos.ListWorkflows(dbos.From(dbosCtx, ctx),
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

	recovery, ok := dbosCtx.(recoverer)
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
