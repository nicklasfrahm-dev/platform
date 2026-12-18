package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Memory runs workflows in memory. Its workflows are lost on restart, so it
// suits tests, while DBOS runs workflows durably.
type Memory struct {
	mu        sync.Mutex
	funcs     map[string]Func
	workflows map[string]*memoryWorkflow
	// partitions are the workflows started last by queue and partition key,
	// which the next one waits for.
	partitions map[[2]string]*memoryWorkflow
	now        func() time.Time
}

var _ Engine = (*Memory)(nil)

// NewMemory creates an engine that runs workflows in memory.
func NewMemory() *Memory {
	return &Memory{
		funcs:      make(map[string]Func),
		workflows:  make(map[string]*memoryWorkflow),
		partitions: make(map[[2]string]*memoryWorkflow),
		now:        time.Now,
	}
}

// memoryWorkflow is a workflow that Memory started.
type memoryWorkflow struct {
	status Status
	queue  string
	dedup  string
	trace  map[string]string
	done   chan struct{}
}

// Register implements Engine.
func (m *Memory) Register(name string, workflowFunc Func) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.funcs[name]; ok {
		return fmt.Errorf("%w: %s is already registered", ErrDuplicate, name)
	}

	m.funcs[name] = workflowFunc

	return nil
}

// Start implements Engine. It runs the workflow in the background, also if
// it was started on a queue, unless it waits for the workflows with the same
// partition key.
//
//nolint:ireturn // Handles depend on the engine.
func (m *Memory) Start(ctx context.Context, name string, input json.RawMessage, opts StartOptions) (Handle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	workflowFunc, ok := m.funcs[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}

	if existing, ok := m.workflows[opts.ID]; ok {
		return memoryHandle{memory: m, workflow: existing}, nil
	}

	err := validateStart(opts)
	if err != nil {
		return nil, err
	}

	if m.duplicate(opts) {
		return nil, fmt.Errorf("%w: %s", ErrDuplicate, opts.DeduplicationID)
	}

	workflowID := opts.ID
	if workflowID == "" {
		workflowID = uuid.NewString()
	}

	now := m.now()
	workflow := &memoryWorkflow{
		status: Status{
			ID:        workflowID,
			Name:      name,
			State:     StateRunning,
			Input:     slices.Clone(input),
			CreatedAt: now,
			UpdatedAt: now,
		},
		queue: opts.Queue,
		dedup: opts.DeduplicationID,
		trace: opts.Trace,
		done:  make(chan struct{}),
	}
	m.workflows[workflowID] = workflow

	go m.run(context.WithoutCancel(ctx), workflow, m.enqueue(workflow, opts), workflowFunc)

	return memoryHandle{memory: m, workflow: workflow}, nil
}

// List implements Engine.
func (m *Memory) List(_ context.Context, filter Filter) ([]Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	statuses := make([]Status, 0, len(m.workflows))

	for _, workflow := range m.workflows {
		status := workflow.status
		if len(filter.Names) > 0 && !slices.Contains(filter.Names, status.Name) {
			continue
		}

		if !filter.CreatedAfter.IsZero() && !status.CreatedAt.After(filter.CreatedAfter) {
			continue
		}

		statuses = append(statuses, status)
	}

	slices.SortFunc(statuses, func(a, b Status) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})

	return statuses, nil
}

// duplicate reports whether a workflow with the deduplication ID of opts is
// queued or running on its queue.
func (m *Memory) duplicate(opts StartOptions) bool {
	if opts.DeduplicationID == "" {
		return false
	}

	for _, other := range m.workflows {
		if other.queue == opts.Queue && other.dedup == opts.DeduplicationID && !ended(other.status.State) {
			return true
		}
	}

	return false
}

// enqueue makes workflow the last workflow of the partition of opts and
// returns the workflow it waits for, if any, in which case it is queued.
func (m *Memory) enqueue(workflow *memoryWorkflow, opts StartOptions) *memoryWorkflow {
	if opts.PartitionKey == "" {
		return nil
	}

	partition := [2]string{opts.Queue, opts.PartitionKey}
	previous := m.partitions[partition]
	m.partitions[partition] = workflow

	if previous != nil && !ended(previous.status.State) {
		workflow.status.State = StateQueued
	}

	return previous
}

// run runs a workflow detached from the context that started it, once the
// previous workflow of its partition ended, if any, and records how it ended.
func (m *Memory) run(ctx context.Context, workflow, previous *memoryWorkflow, workflowFunc Func) {
	defer close(workflow.done)

	if previous != nil {
		<-previous.done

		m.mu.Lock()
		workflow.status.State = StateRunning
		workflow.status.UpdatedAt = m.now()
		m.mu.Unlock()
	}

	output, err := workflowFunc(memoryContext{Context: ctx, id: workflow.status.ID, trace: workflow.trace},
		workflow.status.Input)

	m.mu.Lock()
	defer m.mu.Unlock()

	workflow.status.UpdatedAt = m.now()

	if err != nil {
		workflow.status.State = StateFailed
		workflow.status.Error = err.Error()

		return
	}

	workflow.status.State = StateSucceeded
	workflow.status.Output = output
}

// memoryHandle is a workflow started by Memory.
type memoryHandle struct {
	memory   *Memory
	workflow *memoryWorkflow
}

// ID implements Handle.
func (h memoryHandle) ID() string {
	return h.workflow.status.ID
}

// Result implements Handle. Like DBOS, it returns the output of a workflow
// that already ended, also if ctx ended too, as select picks a ready case at
// random.
func (h memoryHandle) Result(ctx context.Context) (json.RawMessage, error) {
	select {
	case <-h.workflow.done:
	default:
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("failed to wait for workflow %s: %w", h.workflow.status.ID, ctx.Err())
		case <-h.workflow.done:
		}
	}

	h.memory.mu.Lock()
	defer h.memory.mu.Unlock()

	if h.workflow.status.State == StateFailed {
		//nolint:err113 // Workflows record their errors as text.
		return nil, fmt.Errorf("workflow %s failed: %s", h.workflow.status.ID, h.workflow.status.Error)
	}

	return h.workflow.status.Output, nil
}

// memoryContext runs steps without recording them.
//
//nolint:containedctx // It implements Context.
type memoryContext struct {
	context.Context

	id    string
	trace map[string]string
}

// ID implements Context.
func (c memoryContext) ID() string {
	return c.id
}

// Trace implements Context.
func (c memoryContext) Trace() map[string]string {
	return c.trace
}

// Patched implements Context. Memory never resumes workflows, so they all
// take the new path.
func (c memoryContext) Patched(string) (bool, error) {
	return true, nil
}

// DeprecatePatch implements Context.
func (c memoryContext) DeprecatePatch(string) error {
	return nil
}

// Step implements Context.
func (c memoryContext) Step(_ string, fn StepFunc) (json.RawMessage, error) {
	return fn(c)
}

// ended reports whether a workflow in state has ended.
func ended(state State) bool {
	return state == StateSucceeded || state == StateFailed
}
