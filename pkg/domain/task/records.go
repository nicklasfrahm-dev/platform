package task

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Records store the tasks that the service lists, so that listing them reads
// the database instead of the pull requests on GitHub, which lists changes
// slowly and with a delay. All replicas share the records.
//
// Records are written by the workflows of the tasks, by the events that
// report changes of their pull requests, and by the reconciliation with the
// pull requests on GitHub, which remains the source of truth for them. A
// record is only replaced by a task that was updated at the same time or
// later, so that a source reporting an older state, such as the delayed list
// of GitHub, does not undo a change. Replicas and GitHub stamp the updates
// with their own clocks, which are assumed to be synchronized.
//
// A deleted record is kept as a tombstone, so that reconciling does not
// record the task again from its pull request or workflow.
type Records interface {
	// List returns up to limit tasks that are not deleted, newest first.
	List(ctx context.Context, limit int) ([]Task, error)
	// Get returns the task with the given ID, ErrDeleted or ErrNotFound.
	Get(ctx context.Context, id string) (Task, error)
	// Put stores the task, unless its record was updated later or deleted,
	// and reports whether it stored it.
	Put(ctx context.Context, task Task) (bool, error)
	// Delete deletes the task with the given ID or returns ErrNotFound.
	Delete(ctx context.Context, id string) error
}

// newestFirst orders tasks by their creation, newest first.
func newestFirst(a, b Task) int {
	return cmp.Or(b.Status.CreatedAt.Compare(a.Status.CreatedAt), cmp.Compare(a.Metadata.Name, b.Metadata.Name))
}

// MemoryRecords store tasks in memory, so that they are not shared, such as
// in tests.
type MemoryRecords struct {
	mu      sync.Mutex
	tasks   map[string]Task
	deleted map[string]bool
}

var _ Records = (*MemoryRecords)(nil)

// NewMemoryRecords creates records in memory.
func NewMemoryRecords() *MemoryRecords {
	return &MemoryRecords{tasks: make(map[string]Task), deleted: make(map[string]bool)}
}

// List implements Records.
func (r *MemoryRecords) List(_ context.Context, limit int) ([]Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	tasks := make([]Task, 0, len(r.tasks))
	for _, task := range r.tasks {
		tasks = append(tasks, task)
	}

	slices.SortFunc(tasks, newestFirst)

	return tasks[:min(limit, len(tasks))], nil
}

// Get implements Records.
func (r *MemoryRecords) Get(_ context.Context, taskID string) (Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.deleted[taskID] {
		return Task{}, fmt.Errorf("%w: %s", ErrDeleted, taskID)
	}

	task, ok := r.tasks[taskID]
	if !ok {
		return Task{}, fmt.Errorf("%w: %s", ErrNotFound, taskID)
	}

	return task, nil
}

// Put implements Records.
func (r *MemoryRecords) Put(_ context.Context, task Task) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.deleted[task.Metadata.Name] {
		return false, nil
	}

	if stored, ok := r.tasks[task.Metadata.Name]; ok && stored.Status.UpdatedAt.After(task.Status.UpdatedAt) {
		return false, nil
	}

	r.tasks[task.Metadata.Name] = task

	return true, nil
}

// Delete implements Records.
func (r *MemoryRecords) Delete(_ context.Context, taskID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.tasks[taskID]; !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, taskID)
	}

	delete(r.tasks, taskID)
	r.deleted[taskID] = true

	return nil
}

// PostgresRecords store tasks in the table tasks of a PostgreSQL database,
// which the migrations of the cache create.
type PostgresRecords struct {
	pool *pgxpool.Pool
}

var _ Records = (*PostgresRecords)(nil)

// NewPostgresRecords creates records in the database of pool.
func NewPostgresRecords(pool *pgxpool.Pool) *PostgresRecords {
	return &PostgresRecords{pool: pool}
}

// List implements Records.
func (r *PostgresRecords) List(ctx context.Context, limit int) ([]Task, error) {
	rows, err := r.pool.Query(ctx,
		"SELECT data FROM tasks WHERE deleted_at IS NULL ORDER BY created_at DESC, id LIMIT $1", limit)
	if err != nil {
		return nil, fmt.Errorf("failed to list task records: %w", err)
	}

	tasks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Task, error) {
		return scanTask(row)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read task records: %w", err)
	}

	return tasks, nil
}

// Get implements Records.
func (r *PostgresRecords) Get(ctx context.Context, taskID string) (Task, error) {
	var (
		data    []byte
		deleted bool
	)

	err := r.pool.QueryRow(ctx, "SELECT data, deleted_at IS NOT NULL FROM tasks WHERE id = $1", taskID).
		Scan(&data, &deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return Task{}, fmt.Errorf("%w: %s", ErrNotFound, taskID)
	}

	if err != nil {
		return Task{}, fmt.Errorf("failed to read task record %s: %w", taskID, err)
	}

	if deleted {
		return Task{}, fmt.Errorf("%w: %s", ErrDeleted, taskID)
	}

	return decodeTask(data)
}

// putQuery inserts a task or replaces its record, unless the record was
// updated later or deleted.
const putQuery = `INSERT INTO tasks (id, type, application, phase, created_at, updated_at, data)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (id) DO UPDATE SET
    type = EXCLUDED.type,
    application = EXCLUDED.application,
    phase = EXCLUDED.phase,
    created_at = EXCLUDED.created_at,
    updated_at = EXCLUDED.updated_at,
    data = EXCLUDED.data
WHERE tasks.updated_at <= EXCLUDED.updated_at AND tasks.deleted_at IS NULL`

// Put implements Records.
func (r *PostgresRecords) Put(ctx context.Context, task Task) (bool, error) {
	data, err := json.Marshal(task)
	if err != nil {
		return false, fmt.Errorf("failed to encode task %s: %w", task.Metadata.Name, err)
	}

	tag, err := r.pool.Exec(ctx, putQuery, task.Metadata.Name, string(task.Spec.Type), task.Spec.Application,
		string(task.Status.Phase), task.Status.CreatedAt, task.Status.UpdatedAt, data)
	if err != nil {
		return false, fmt.Errorf("failed to store task %s: %w", task.Metadata.Name, err)
	}

	return tag.RowsAffected() == 1, nil
}

// Delete implements Records.
func (r *PostgresRecords) Delete(ctx context.Context, taskID string) error {
	tag, err := r.pool.Exec(ctx, "UPDATE tasks SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL", taskID)
	if err != nil {
		return fmt.Errorf("failed to delete task %s: %w", taskID, err)
	}

	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, taskID)
	}

	return nil
}

// scanTask decodes the task of a row.
func scanTask(row pgx.Row) (Task, error) {
	var data []byte

	err := row.Scan(&data)
	if err != nil {
		return Task{}, err //nolint:wrapcheck // Callers describe the row.
	}

	return decodeTask(data)
}

// decodeTask decodes the data of a record.
func decodeTask(data []byte) (Task, error) {
	var task Task

	err := json.Unmarshal(data, &task)
	if err != nil {
		return Task{}, fmt.Errorf("failed to decode task: %w", err)
	}

	return task, nil
}
