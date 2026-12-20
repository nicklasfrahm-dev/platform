package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
)

const (
	// resultInterval is how often a handle checks whether its workflow ended.
	resultInterval = 200 * time.Millisecond
	// stepRetries is how often a failed step is retried.
	stepRetries = 3
	// stepInterval is the delay before a failed step is retried the first
	// time. It doubles with every retry.
	stepInterval = time.Second
	// stepMaxInterval bounds the delay between two retries of a step.
	stepMaxInterval = 30 * time.Second
	// lockNamespace is the first key of up's advisory locks. The lock that
	// serializes migrating the schema of DBOS is in it.
	lockNamespace = 0x7570
	// lockInterval is how often a replica tries to take the lock of the
	// migrations while another replica holds it.
	lockInterval = 500 * time.Millisecond
)

// DBOSConfig configures a DBOS engine.
type DBOSConfig struct {
	// AppName is the name of the application, such as up.
	AppName string
	// DatabaseURL is the URL of the Postgres database that records the
	// workflows. DBOS manages its own schema in it.
	DatabaseURL string
	// Version is the version of the workflows. Workflows are only resumed by
	// a process running the same version, so it must only change if the
	// steps of a workflow change, which would not resume correctly.
	Version string
	// ExecutorID identifies the process among those that run the workflows,
	// such as the name of its pod. It must be unique among the processes
	// that run at once, and should be kept by a process that restarts, so
	// that it resumes its own workflows right away. It defaults to the
	// hostname. DBOS__VMID overrides it.
	ExecutorID string
	// LeaseTTL is how long the lease of the process lasts without being
	// renewed, see DefaultLeaseTTL.
	LeaseTTL time.Duration
	// OnFenced is called with ErrFenced once the process lost its lease and
	// stopped its workflows. The process should then exit, as it no longer
	// runs workflows.
	OnFenced func(cause error)
	// Logger logs the workflows.
	Logger *slog.Logger
}

// DBOS runs workflows durably with DBOS Transact, which records them in
// Postgres. Every process is an executor that holds a lease while it runs:
// it resumes its own pending workflows on launch and takes over those of
// executors whose lease expired or was released, such as a pod that crashed
// or was replaced by a rolling update. A workflow therefore runs in one
// process at a time, as long as no process outlives its lease.
type DBOS struct {
	ctx dbos.Context
	// base outlives ctx, which DBOS cancels on shutdown, so that the lease
	// is renewed while the workflows stop.
	base       context.Context //nolint:containedctx // The lease is kept between Launch and Shutdown.
	executorID string
	version    string
	ttl        time.Duration
	leases     *leases
	onFenced   func(cause error)
	logger     *slog.Logger

	mu        sync.Mutex
	launched  bool
	workflows map[string]*dbosWorkflow
	queues    map[string]dbosQueue
	renewing  *loop
	reaping   *loop

	shutdownOnce sync.Once
	shutdownErr  error
}

// dbosQueue is a registered queue and whether it runs one workflow per
// partition at a time.
type dbosQueue struct {
	queue       dbos.Queue
	partitioned bool
}

var _ Engine = (*DBOS)(nil)

// NewDBOS migrates the schema of DBOS and creates an engine that records
// workflows in the database. Register the workflows, then call Launch to run
// them. Workflows are canceled if ctx ends, so it should outlive Shutdown.
func NewDBOS(ctx context.Context, cfg DBOSConfig) (*DBOS, error) {
	err := migrate(ctx, cfg)
	if err != nil {
		return nil, err
	}

	executorID := cfg.ExecutorID
	if executorID == "" {
		executorID, err = os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("failed to identify workflow executor: %w", err)
		}
	}

	leases, err := openLeases(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}

	dbosCtx, err := dbos.NewContext(ctx, dbos.Config{
		AppName:            cfg.AppName,
		DatabaseURL:        cfg.DatabaseURL,
		ApplicationVersion: cfg.Version,
		ExecutorID:         executorID,
		Logger:             cfg.Logger,
		SkipMigrations:     true,
	})
	if err != nil {
		leases.close()

		return nil, fmt.Errorf("failed to create workflow engine: %w", err)
	}

	return &DBOS{
		ctx:  dbosCtx,
		base: ctx,
		// DBOS__VMID overrides the executor ID, so the lease is taken for
		// the one DBOS runs the workflows as.
		executorID: dbos.GetExecutorID(dbosCtx),
		version:    cfg.Version,
		ttl:        cmp.Or(cfg.LeaseTTL, DefaultLeaseTTL),
		leases:     leases,
		onFenced:   cfg.OnFenced,
		logger:     cmp.Or(cfg.Logger, slog.Default()),
		workflows:  make(map[string]*dbosWorkflow),
		queues:     make(map[string]dbosQueue),
	}, nil
}

// migrate migrates the schema of DBOS. DBOS does not lock its migrations, so
// an advisory lock keeps replicas that start at once from racing to create
// the schema.
func migrate(ctx context.Context, cfg DBOSConfig) error {
	conn, err := pgx.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("failed to connect to workflow database: %w", err)
	}

	// Closing the session also releases the lock.
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	err = lockMigrations(ctx, conn)
	if err != nil {
		return err
	}

	var opts []dbos.MigrateOption
	if cfg.Logger != nil {
		opts = append(opts, dbos.WithMigrateLogger(cfg.Logger))
	}

	err = dbos.Migrate(ctx, cfg.DatabaseURL, opts...)
	if err != nil {
		return fmt.Errorf("failed to migrate workflow database: %w", err)
	}

	return nil
}

// lockMigrations takes the lock of the migrations for the session of conn.
// It tries again instead of waiting for the lock in a statement, because the
// migrations create indexes concurrently, which waits for every running
// statement, so a replica waiting for the lock would block the replica that
// holds it forever.
func lockMigrations(ctx context.Context, conn *pgx.Conn) error {
	for {
		var locked bool

		err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1, hashtext('dbos'))", lockNamespace).Scan(&locked)
		if err != nil {
			return fmt.Errorf("failed to lock workflow migrations: %w", err)
		}

		if locked {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("failed to lock workflow migrations: %w", ctx.Err())
		case <-time.After(lockInterval):
		}
	}
}

// Launch acquires the lease of the executor, resumes its pending workflows
// and starts running queued ones. It then keeps the lease and takes over the
// workflows of executors without one.
func (d *DBOS) Launch() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	renewed := time.Now()

	err := d.renew(d.base)
	if err != nil {
		return fmt.Errorf("failed to launch workflow engine: %w", err)
	}

	err = dbos.Launch(d.ctx)
	if err != nil {
		return fmt.Errorf("failed to launch workflow engine: %w", err)
	}

	d.launched = true
	d.renewing = startLoop(d.base, func(ctx context.Context) { d.keepLease(ctx, renewed) })
	d.reaping = startLoop(d.base, d.reapEvery)

	return nil
}

// Shutdown stops running workflows and waits up to timeout for the running
// ones to stop. If they stopped, the lease is released, so that other
// executors take over the workflows that did not end right away. Otherwise,
// they take them over once the lease expired. Only the first call shuts
// down, later ones return its result.
func (d *DBOS) Shutdown(timeout time.Duration) error {
	d.shutdownOnce.Do(func() { d.shutdownErr = d.shutdown(timeout) })

	return d.shutdownErr
}

// Register implements Engine.
func (d *DBOS) Register(name string, workflowFunc Func) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.launched {
		return fmt.Errorf("failed to register workflow %s: %w", name, errLaunched)
	}

	if _, ok := d.workflows[name]; ok {
		return fmt.Errorf("%w: %s is already registered", ErrDuplicate, name)
	}

	// DBOS identifies workflows by their function, so every workflow is
	// registered as the method of its own instance.
	workflow := &dbosWorkflow{name: name, fn: workflowFunc}
	dbos.RegisterWorkflow(d.ctx, workflow.run, dbos.WithWorkflowName(name), dbos.WithInstance(workflow))
	d.workflows[name] = workflow

	return nil
}

// errLaunched is returned if a workflow is registered after the engine was
// launched.
var errLaunched = errors.New("engine already launched")

// Start implements Engine. The workflow runs detached from ctx.
//
//nolint:ireturn // Handles depend on the engine.
func (d *DBOS) Start(ctx context.Context, name string, input json.RawMessage, opts StartOptions) (Handle, error) {
	d.mu.Lock()
	workflow, ok := d.workflows[name]
	d.mu.Unlock()

	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}

	options, err := d.startOptions(ctx, workflow, opts)
	if err != nil {
		return nil, err
	}

	// The workflow must outlive the request that started it.
	handle, err := dbos.RunWorkflow(d.ctx, workflow.run, dbosInput{Input: input, Trace: opts.Trace}, options...)
	if errors.Is(err, dbos.ErrQueueDeduplicated) {
		return nil, fmt.Errorf("%w: %s", ErrDuplicate, opts.DeduplicationID)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to run workflow %s: %w", name, err)
	}

	return dbosHandle{handle: handle}, nil
}

// List implements Engine.
func (d *DBOS) List(ctx context.Context, filter Filter) ([]Status, error) {
	options := []dbos.ListWorkflowsOption{
		dbos.WithFilterSortDesc(),
		dbos.WithFilterLoadInput(true),
		dbos.WithFilterLoadOutput(true),
	}

	if len(filter.Names) > 0 {
		options = append(options, dbos.WithFilterName(filter.Names...))
	}

	if !filter.CreatedAfter.IsZero() {
		options = append(options, dbos.WithFilterCreatedAfter(filter.CreatedAfter))
	}

	workflows, err := dbos.ListWorkflows(dbos.From(d.ctx, ctx), options...)
	if err != nil {
		return nil, fmt.Errorf("failed to list workflows: %w", err)
	}

	statuses := make([]Status, 0, len(workflows))

	for _, workflow := range workflows {
		status, err := toStatus(workflow)
		if err != nil {
			return nil, err
		}

		statuses = append(statuses, status)
	}

	return statuses, nil
}

// startOptions returns the options of DBOS that start workflow with opts.
func (d *DBOS) startOptions(
	ctx context.Context,
	workflow *dbosWorkflow,
	opts StartOptions,
) ([]dbos.WorkflowOption, error) {
	err := validateStart(opts)
	if err != nil {
		return nil, err
	}

	options := []dbos.WorkflowOption{dbos.WithRunInstance(workflow)}

	if opts.ID != "" {
		options = append(options, dbos.WithWorkflowID(opts.ID))
	}

	if opts.Queue != "" {
		queue, err := d.queue(ctx, opts.Queue, opts.PartitionKey != "")
		if err != nil {
			return nil, err
		}

		options = append(options, dbos.WithQueue(queue))
	}

	if opts.PartitionKey != "" {
		options = append(options, dbos.WithQueuePartitionKey(opts.PartitionKey))
	}

	if opts.DeduplicationID != "" {
		options = append(options, dbos.WithDeduplicationID(opts.DeduplicationID))
	}

	return options, nil
}

// queue returns the queue called name, which is registered on first use.
// A partitioned queue runs one workflow per partition key at a time. DBOS
// records queues in the database, so every replica runs the workflows of a
// queue once any replica registered it.
//
//nolint:ireturn // Queues are defined by DBOS.
func (d *DBOS) queue(ctx context.Context, name string, partitioned bool) (dbos.Queue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if registered, ok := d.queues[name]; ok {
		if registered.partitioned != partitioned {
			return nil, fmt.Errorf("%w: queue %s mixes workflows with and without partition key",
				ErrInvalidOptions, name)
		}

		return registered.queue, nil
	}

	var options []dbos.QueueOption
	if partitioned {
		options = append(options, dbos.WithPartitionConcurrency(1))
	}

	queue, err := dbos.RegisterQueue(dbos.From(d.ctx, ctx), name, options...)
	if err != nil {
		return nil, fmt.Errorf("failed to register queue %s: %w", name, err)
	}

	d.queues[name] = dbosQueue{queue: queue, partitioned: partitioned}

	return queue, nil
}

// toStatus converts the status of a DBOS workflow.
func toStatus(workflow dbos.WorkflowStatus) (Status, error) {
	status := Status{
		ID:        workflow.ID,
		Name:      workflow.Name,
		State:     toState(workflow.Status),
		CreatedAt: workflow.CreatedAt,
		UpdatedAt: workflow.UpdatedAt,
	}

	var err error

	input, err := listedJSON(workflow.Input)
	if err != nil {
		return Status{}, fmt.Errorf("failed to read input of workflow %s: %w", workflow.ID, err)
	}

	if input != nil {
		envelope, err := Decode[dbosInput](input)
		if err != nil {
			return Status{}, fmt.Errorf("failed to read input of workflow %s: %w", workflow.ID, err)
		}

		status.Input = envelope.Input
	}

	status.Output, err = listedJSON(workflow.Output)
	if err != nil {
		return Status{}, fmt.Errorf("failed to read output of workflow %s: %w", workflow.ID, err)
	}

	if workflow.Error != nil {
		status.Error = workflow.Error.Error()
	}

	return status, nil
}

// errNotJSON is returned if a listed input or output is not JSON.
var errNotJSON = errors.New("not JSON")

// listedJSON returns a listed input or output. DBOS lists the values it
// encoded as JSON as their JSON text, as it does not know their type.
func listedJSON(value any) (json.RawMessage, error) {
	if value == nil {
		return nil, nil
	}

	text, ok := value.(string)
	if !ok || !json.Valid([]byte(text)) {
		return nil, fmt.Errorf("%w: %T", errNotJSON, value)
	}

	return json.RawMessage(text), nil
}

// toState converts the status of a DBOS workflow to its state.
func toState(status dbos.WorkflowStatusType) State {
	switch status {
	case dbos.WorkflowStatusEnqueued, dbos.WorkflowStatusDelayed:
		return StateQueued
	case dbos.WorkflowStatusPending, dbos.WorkflowStatusSuspended:
		return StateRunning
	case dbos.WorkflowStatusSuccess:
		return StateSucceeded
	case dbos.WorkflowStatusError, dbos.WorkflowStatusCancelled, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded:
		return StateFailed
	default:
		return StateRunning
	}
}

// dbosWorkflow is a workflow registered with DBOS. It is the instance its
// run method is registered with.
type dbosWorkflow struct {
	name string
	fn   Func
}

// ConfigName implements dbos.ConfiguredInstance.
func (w *dbosWorkflow) ConfigName() string {
	return w.name
}

// dbosInput is the input of a workflow as DBOS records it, together with the
// trace context it continues.
type dbosInput struct {
	Input json.RawMessage   `json:"input"`
	Trace map[string]string `json:"trace,omitempty"`
}

// run runs the workflow.
func (w *dbosWorkflow) run(ctx dbos.Context, input dbosInput) (json.RawMessage, error) {
	return w.fn(dbosContext{Context: ctx, trace: input.Trace}, input.Input)
}

// dbosContext records the steps of a workflow with DBOS.
type dbosContext struct {
	dbos.Context

	trace map[string]string
}

// Trace implements Context.
func (c dbosContext) Trace() map[string]string {
	return c.trace
}

// Patched implements Context.
func (c dbosContext) Patched(name string) (bool, error) {
	patched, err := dbos.Patch(c.Context, name)
	if err != nil {
		return false, fmt.Errorf("failed to check patch %s: %w", name, err)
	}

	return patched, nil
}

// DeprecatePatch implements Context.
func (c dbosContext) DeprecatePatch(name string) error {
	err := dbos.DeprecatePatch(c.Context, name)
	if err != nil {
		return fmt.Errorf("failed to deprecate patch %s: %w", name, err)
	}

	return nil
}

// ID implements Context.
func (c dbosContext) ID() string {
	id, _ := dbos.GetWorkflowID(c.Context)

	return id
}

// Step implements Context. Failed steps are retried with an exponential
// backoff. A step that failed every retry fails with the error of its last
// attempt, as DBOS repeats the error of every attempt.
func (c dbosContext) Step(name string, fn StepFunc) (json.RawMessage, error) {
	var last error

	output, err := dbos.RunAsStep(c.Context, func(ctx context.Context) (json.RawMessage, error) {
		output, err := fn(ctx)
		last = err

		return output, err
	},
		dbos.WithStepName(name),
		dbos.WithStepMaxRetries(stepRetries),
		dbos.WithStepBaseInterval(stepInterval),
		dbos.WithStepMaxInterval(stepMaxInterval),
	)
	if errors.Is(err, dbos.ErrConflictingWorkflowID) {
		return nil, fmt.Errorf("%w: %w", ErrNotOwned, err)
	}

	if errors.Is(err, dbos.ErrMaxStepRetriesExceeded) && last != nil {
		return nil, fmt.Errorf("%w (retried %d times)", last, stepRetries)
	}

	if err != nil {
		return nil, err //nolint:wrapcheck // Workflows describe their failed steps.
	}

	return output, nil
}

// dbosHandle is a workflow started by DBOS.
type dbosHandle struct {
	handle dbos.WorkflowHandle[json.RawMessage]
}

// ID implements Handle.
func (h dbosHandle) ID() string {
	return h.handle.GetWorkflowID()
}

// Result implements Handle. It checks the status of the workflow until it
// ended, as DBOS waits for the result without a context.
func (h dbosHandle) Result(ctx context.Context) (json.RawMessage, error) {
	ticker := time.NewTicker(resultInterval)
	defer ticker.Stop()

	for {
		status, err := h.handle.GetStatus()
		if err != nil {
			return nil, fmt.Errorf("failed to get status of workflow %s: %w", h.ID(), err)
		}

		if ended(toState(status.Status)) {
			output, err := h.handle.GetResult()
			if err != nil {
				return nil, fmt.Errorf("workflow %s failed: %w", h.ID(), err)
			}

			return output, nil
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("failed to wait for workflow %s: %w", h.ID(), ctx.Err())
		case <-ticker.C:
		}
	}
}
