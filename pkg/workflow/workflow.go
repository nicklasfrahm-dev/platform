// Package workflow runs durable workflows: functions whose steps are
// recorded, so that a workflow interrupted by a crash or a restart resumes
// after its last completed step instead of starting over. Engines are
// pluggable: DBOS runs workflows durably in Postgres, while Memory runs them
// in memory, such as in tests.
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/trace"
)

var (
	// ErrDuplicate is returned if a workflow with the same deduplication ID
	// is still queued or running.
	ErrDuplicate = errors.New("duplicate workflow")
	// ErrUnknown is returned if a workflow is started that is not registered.
	ErrUnknown = errors.New("unknown workflow")
	// ErrRetired is returned if a retired version of a workflow is started.
	ErrRetired = errors.New("retired workflow")
)

// State is the state of a workflow.
type State string

const (
	// StateQueued workflows wait to be run.
	StateQueued State = "Queued"
	// StateRunning workflows are running or wait to be resumed.
	StateRunning State = "Running"
	// StateSucceeded workflows returned an output.
	StateSucceeded State = "Succeeded"
	// StateFailed workflows returned an error, were canceled or could not
	// be resumed.
	StateFailed State = "Failed"
)

// Func is a workflow. It runs its steps through ctx. Its input and output are
// JSON, so that they can be recorded.
type Func func(ctx Context, input json.RawMessage) (json.RawMessage, error)

// StepFunc is a step of a workflow. Steps are retried and may run again if
// the workflow is resumed while they were running, so they must be
// idempotent.
type StepFunc func(ctx context.Context) (json.RawMessage, error)

// Context is the context of a running workflow.
type Context interface {
	context.Context

	// ID returns the ID of the workflow.
	ID() string
	// Trace returns the trace context the workflow was started in, if any.
	Trace() map[string]string
	// Step runs fn as the step called name and records its output. A
	// resumed workflow gets the recorded output of the steps it completed
	// before, which do not run again.
	Step(name string, fn StepFunc) (json.RawMessage, error)
	// Patched reports whether the workflow takes the new path at the patch
	// called name, which changes its steps from here on. Workflows that
	// recorded a step here before the patch existed take the old path, all
	// others the new one. Once no workflow takes the old path anymore,
	// replace the patch with DeprecatePatch.
	Patched(name string) (bool, error)
	// DeprecatePatch replaces the patch called name, once every workflow
	// takes its new path, so that workflows that recorded the patch still
	// resume. Once none of them runs anymore, remove the call.
	DeprecatePatch(name string) error
}

// StartOptions configure how a workflow is started.
type StartOptions struct {
	// ID is the ID of the workflow. Starting a workflow with the ID of an
	// existing one returns the existing one. Engines generate an ID if it is
	// empty.
	ID string
	// Queue is the queue that runs the workflow. Without a queue, the
	// workflow runs right away.
	Queue string
	// DeduplicationID rejects the workflow with ErrDuplicate if another
	// workflow with the same deduplication ID is queued or running on Queue.
	DeduplicationID string
	// Trace is the trace context that the workflow continues, which engines
	// record with its input. Workflow.Start sets it.
	Trace map[string]string
}

// Handle is a started workflow.
type Handle interface {
	// ID returns the ID of the workflow.
	ID() string
	// Result waits until the workflow ended and returns its output. It
	// returns the error of ctx if ctx ends first, in which case the
	// workflow keeps running.
	Result(ctx context.Context) (json.RawMessage, error)
}

// Filter selects workflows.
type Filter struct {
	// Names selects the workflows registered under any of the names, such
	// as all versions of a workflow, unless it is empty.
	Names []string
	// CreatedAfter selects the workflows created after the time, unless it
	// is zero.
	CreatedAfter time.Time
}

// Status is the status of a workflow.
type Status struct {
	// ID is the ID of the workflow.
	ID string
	// Name is the name the workflow is registered under.
	Name string
	// State is the state of the workflow.
	State State
	// Input is the input of the workflow.
	Input json.RawMessage
	// Output is the output of a succeeded workflow.
	Output json.RawMessage
	// Error describes why a failed workflow failed.
	Error string
	// CreatedAt is when the workflow was started.
	CreatedAt time.Time
	// UpdatedAt is when the state of the workflow changed last.
	UpdatedAt time.Time
}

// Engine runs workflows.
type Engine interface {
	// Register registers fn as the workflow called name. Workflows must be
	// registered before the engine runs any, so that it can resume them.
	Register(name string, fn Func) error
	// Start starts the workflow registered as name with input.
	Start(ctx context.Context, name string, input json.RawMessage, opts StartOptions) (Handle, error)
	// List returns the workflows selected by filter, newest first.
	List(ctx context.Context, filter Filter) ([]Status, error)
}

// Option configures a registered workflow.
type Option func(*registration)

// registration configures a registered workflow.
type registration struct {
	tracing tracing
	version int
	retired bool
}

// WithVersion registers the workflow as version of it, 1 by default.
//
// Small changes to the steps of a workflow are made with patches, see
// Context.Patched. Larger ones are made in a new version: the previous
// version is kept as it is and registered as Retired, so that the workflows
// in flight finish with it, while new ones start with the new version.
func WithVersion(version int) Option {
	return func(r *registration) {
		r.version = version
	}
}

// Retired registers a version of a workflow only to resume the workflows in
// flight that started it. Starting it fails with ErrRetired. Remove the
// version once none of its workflows is queued or running anymore.
func Retired() Option {
	return func(r *registration) {
		r.retired = true
	}
}

// VersionName returns the name that a version of the workflow called name is
// registered under, such as task/v1.
func VersionName(name string, version int) string {
	return fmt.Sprintf("%s/v%d", name, version)
}

// Workflow is a registered version of a workflow with an input of type I and
// an output of type O, which are encoded as JSON.
type Workflow[I, O any] struct {
	engine  Engine
	name    string
	tracing tracing
	retired bool
}

// Register registers run as a version of the workflow called name with
// engine, under the name VersionName returns. A workflow started in a trace
// continues it when it runs, with a span for the workflow and for every
// step that runs.
func Register[I, O any](
	engine Engine,
	name string,
	run func(ctx Context, input I) (O, error),
	opts ...Option,
) (Workflow[I, O], error) {
	config := registration{tracing: defaultTracing(), version: 1}

	for _, opt := range opts {
		opt(&config)
	}

	name = VersionName(name, config.version)
	tracing := config.tracing

	err := engine.Register(name, func(ctx Context, raw json.RawMessage) (json.RawMessage, error) {
		ctx, span := tracing.startRunning(ctx, name)
		defer span.End()

		output, err := runDecoded(ctx, name, raw, run)
		if err != nil {
			recordError(span, err)

			return nil, err
		}

		return output, nil
	})
	if err != nil {
		return Workflow[I, O]{}, fmt.Errorf("failed to register workflow %s: %w", name, err)
	}

	return Workflow[I, O]{engine: engine, name: name, tracing: tracing, retired: config.retired}, nil
}

// runDecoded runs a workflow with its decoded input and encodes its output.
func runDecoded[I, O any](
	ctx Context,
	name string,
	raw json.RawMessage,
	run func(ctx Context, input I) (O, error),
) (json.RawMessage, error) {
	var input I

	err := json.Unmarshal(raw, &input)
	if err != nil {
		return nil, fmt.Errorf("failed to decode input of workflow %s: %w", name, err)
	}

	output, err := run(ctx, input)
	if err != nil {
		return nil, err
	}

	return encode(output)
}

// Name returns the name the version of the workflow is registered under.
func (w Workflow[I, O]) Name() string {
	return w.name
}

// Start starts the workflow with input. If ctx belongs to a trace, starting
// the workflow is traced and the workflow continues the trace.
func (w Workflow[I, O]) Start(ctx context.Context, input I, opts StartOptions) (Run[O], error) {
	if w.retired {
		return Run[O]{}, fmt.Errorf("%w: %s", ErrRetired, w.name)
	}

	raw, err := encode(input)
	if err != nil {
		return Run[O]{}, err
	}

	var span trace.Span

	opts.Trace, span = w.tracing.startProducing(ctx, w.name)
	defer span.End()

	handle, err := w.engine.Start(ctx, w.name, raw, opts)
	if err != nil {
		err = fmt.Errorf("failed to start workflow %s: %w", w.name, err)
		recordError(span, err)

		return Run[O]{}, err
	}

	return Run[O]{handle: handle}, nil
}

// Run is a started workflow with an output of type O.
type Run[O any] struct {
	handle Handle
}

// ID returns the ID of the workflow.
func (r Run[O]) ID() string {
	return r.handle.ID()
}

// Result waits until the workflow ended and returns its output. It returns
// the error of ctx if ctx ends first, in which case the workflow keeps
// running.
//
//nolint:ireturn // Generic over the output of the workflow.
func (r Run[O]) Result(ctx context.Context) (O, error) {
	raw, err := r.handle.Result(ctx)
	if err != nil {
		var zero O

		return zero, err //nolint:wrapcheck // Engines describe the error.
	}

	return Decode[O](raw)
}

// Step runs fn as the step called name of the workflow and records its
// output, which is encoded as JSON. See Context.Step.
//
//nolint:ireturn // Generic over the output of the step.
func Step[T any](ctx Context, name string, fn func(ctx context.Context) (T, error)) (T, error) {
	raw, err := ctx.Step(name, func(ctx context.Context) (json.RawMessage, error) {
		output, err := fn(ctx)
		if err != nil {
			return nil, err
		}

		return encode(output)
	})
	if err != nil {
		var zero T

		return zero, err //nolint:wrapcheck // Workflows describe their failed steps.
	}

	return Decode[T](raw)
}

// Decode decodes the input or output of a workflow.
//
//nolint:ireturn // Generic over the decoded type.
func Decode[T any](raw json.RawMessage) (T, error) {
	var value T

	if len(raw) == 0 {
		return value, nil
	}

	err := json.Unmarshal(raw, &value)
	if err != nil {
		return value, fmt.Errorf("failed to decode %T: %w", value, err)
	}

	return value, nil
}

func encode(value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("failed to encode %T: %w", value, err)
	}

	return raw, nil
}
