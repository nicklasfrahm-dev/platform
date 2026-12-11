package task

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// workflowName is the name of the workflow that opens the pull requests
	// of tasks.
	workflowName = "task"
	// queueName is the queue that runs the workflows of tasks.
	queueName = "tasks"
)

// runInput is the input of the workflow of a task, whose ID is the ID of
// the workflow.
type runInput struct {
	Spec      TaskSpec  `json:"spec"`
	CreatedAt time.Time `json:"createdAt"`
}

// runOutput is the output of the workflow of a task. Tasks that cannot be
// created end without a pull request instead of failing, so that they are
// neither shown nor reported as failed.
type runOutput struct {
	PullRequest *PullRequest `json:"pullRequest,omitempty"`
	// Invalid explains why the task is invalid, such as a chart that is up
	// to date.
	Invalid string `json:"invalid,omitempty"`
	// Conflict is the ID of an equal task that is in progress.
	Conflict string `json:"conflict,omitempty"`
}

// planned is the change a task plans, or why it is invalid.
type planned struct {
	Change  Change `json:"change"`
	Invalid string `json:"invalid,omitempty"`
}

// none is the output of steps without one.
type none struct{}

// run is the workflow of a task. It plans the change of the task and opens
// its pull request in steps, which are recorded, so that a task that was
// interrupted, such as by a restart, resumes after its last completed step
// instead of leaving a branch or an unlabelled pull request behind. Every
// step is idempotent, as it may run again if it was interrupted.
func (s *Service) run(ctx workflow.Context, input runInput) (runOutput, error) {
	task := newTask(ctx.ID(), input.Spec, TaskStatus{
		Phase:     TaskPhaseRunning,
		CreatedAt: input.CreatedAt,
		UpdatedAt: input.CreatedAt,
	})

	// The workflow continues the trace of the request that created the
	// task, if any, which the attributes make searchable by task.
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String("task.id", task.Metadata.Name),
		attribute.String("task.type", string(task.Spec.Type)),
		attribute.String("task.target", task.Spec.Target),
	)

	// A replica without a store may resume a task that another replica
	// created.
	if s.store == nil {
		return s.fail(ctx, task, ErrDisabled)
	}

	plan, err := workflow.Step(ctx, "plan", func(ctx context.Context) (planned, error) {
		return s.plan(ctx, task.Spec)
	})
	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to plan task: %w", err))
	}

	if plan.Invalid != "" {
		return runOutput{Invalid: plan.Invalid}, nil
	}

	s.changes.Publish(struct{}{})

	conflict, err := workflow.Step(ctx, "check", func(ctx context.Context) (string, error) {
		return s.conflict(ctx, task)
	})
	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to check for equal tasks: %w", err))
	}

	if conflict != "" {
		return runOutput{Conflict: conflict}, nil
	}

	pullRequest, err := s.open(ctx, task, plan.Change)
	if err != nil {
		return s.fail(ctx, task, err)
	}

	task.Status.PullRequest = &pullRequest

	return s.created(ctx, task)
}

// created publishes that a task opened its pull request and returns the
// output of its workflow.
func (s *Service) created(ctx workflow.Context, task Task) (runOutput, error) {
	_, err := workflow.Step(ctx, "publish", func(ctx context.Context) (none, error) {
		task.Status.UpdatedAt = s.now()
		s.publish(ctx, EventCreated, task, "")

		return none{}, nil
	})
	if err != nil {
		return runOutput{}, fmt.Errorf("failed to publish task: %w", err)
	}

	s.Invalidate()

	s.logger.InfoContext(ctx, "Created task",
		slog.String("id", task.Metadata.Name),
		slog.String("type", string(task.Spec.Type)),
		slog.String("target", task.Spec.Target),
		slog.String("pullRequest", task.Status.PullRequest.Url),
	)

	return runOutput{PullRequest: task.Status.PullRequest}, nil
}

// plan plans the change of a task. Invalid tasks are reported in the
// result, so that the step is neither retried nor failed.
func (s *Service) plan(ctx context.Context, spec TaskSpec) (planned, error) {
	driver, ok := s.drivers[spec.Type]
	if !ok {
		return planned{Invalid: fmt.Sprintf("%s: unsupported type %q", ErrInvalid, spec.Type)}, nil
	}

	change, err := driver.Plan(ctx, spec.Target)
	if errors.Is(err, ErrInvalid) {
		return planned{Invalid: err.Error()}, nil
	}

	if err != nil {
		return planned{}, err //nolint:wrapcheck // The workflow describes the failed step.
	}

	return planned{Change: change}, nil
}

// conflict returns the ID of another task with the same spec that is in
// progress, if any. Only one workflow per spec runs at a time, but an equal
// task may have opened its pull request since the task was created. The
// stored tasks are read without the cache, so that no pull request is
// missed.
func (s *Service) conflict(ctx context.Context, task Task) (string, error) {
	stored, err := s.store.List(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to list tasks: %w", err)
	}

	running, err := s.workflowTasks(ctx)
	if err != nil {
		return "", err
	}

	for _, other := range InProgress(s.merge(combine(stored, running)), task.Spec) {
		if other.Metadata.Name != task.Metadata.Name {
			return other.Metadata.Name, nil
		}
	}

	return "", nil
}

// open commits the change of a task to its branch, opens its pull request
// and labels it, each in its own step. The branch is deleted again if the
// pull request cannot be opened.
func (s *Service) open(ctx workflow.Context, task Task, change Change) (PullRequest, error) {
	commit, err := workflow.Step(ctx, "commit", func(ctx context.Context) (string, error) {
		return s.store.Commit(ctx, change)
	})
	if err != nil {
		return PullRequest{}, fmt.Errorf("failed to commit change: %w", err)
	}

	_, err = workflow.Step(ctx, "branch", func(ctx context.Context) (none, error) {
		return none{}, s.store.Branch(ctx, task, commit)
	})
	if err != nil {
		return PullRequest{}, fmt.Errorf("failed to create branch: %w", err)
	}

	pullRequest, err := workflow.Step(ctx, "pull-request", func(ctx context.Context) (PullRequest, error) {
		return s.store.OpenPullRequest(ctx, task, change)
	})
	if err != nil {
		_, deleteErr := workflow.Step(ctx, "delete-branch", func(ctx context.Context) (none, error) {
			return none{}, s.store.DeleteBranch(ctx, task)
		})

		return PullRequest{}, errors.Join(fmt.Errorf("failed to open pull request: %w", err), deleteErr)
	}

	_, err = workflow.Step(ctx, "label", func(ctx context.Context) (none, error) {
		return none{}, s.store.Label(ctx, pullRequest)
	})
	if err != nil {
		return PullRequest{}, fmt.Errorf("failed to label pull request %s: %w", pullRequest.Url, err)
	}

	return pullRequest, nil
}

// fail publishes that a task failed and returns err, which fails the
// workflow.
func (s *Service) fail(ctx workflow.Context, task Task, err error) (runOutput, error) {
	task.Status.Phase = TaskPhaseFailed
	task.Status.Message = err.Error()

	_, publishErr := workflow.Step(ctx, "publish-failure", func(ctx context.Context) (none, error) {
		task.Status.UpdatedAt = s.now()
		s.publish(ctx, EventFailed, task, "")

		return none{}, nil
	})

	s.Invalidate()

	s.logger.WarnContext(ctx, "Failed to run task",
		slog.String("id", task.Metadata.Name),
		slog.Any("error", err),
	)

	return runOutput{}, errors.Join(err, publishErr)
}

// workflowTasks returns the tasks of the workflows that started within the
// retention, which are shown until the store lists their pull request.
// Workflows that ended without a pull request, as their task was invalid,
// are left out.
func (s *Service) workflowTasks(ctx context.Context) ([]Task, error) {
	statuses, err := s.engine.List(ctx, workflow.Filter{
		Name:         workflowName,
		CreatedAfter: s.now().Add(-retention),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list running tasks: %w", err)
	}

	tasks := make([]Task, 0, len(statuses))

	for _, status := range statuses {
		task, ok, err := toWorkflowTask(status)
		if err != nil {
			return nil, err
		}

		if ok {
			tasks = append(tasks, task)
		}
	}

	return tasks, nil
}

// toWorkflowTask returns the task of a workflow, unless the workflow ended
// without a pull request.
func toWorkflowTask(status workflow.Status) (Task, bool, error) {
	input, err := workflow.Decode[runInput](status.Input)
	if err != nil {
		return Task{}, false, fmt.Errorf("failed to decode task %s: %w", status.ID, err)
	}

	taskStatus := TaskStatus{CreatedAt: input.CreatedAt, UpdatedAt: status.UpdatedAt}

	switch status.State {
	case workflow.StateQueued:
		taskStatus.Phase = TaskPhaseOpen
	case workflow.StateRunning:
		taskStatus.Phase = TaskPhaseRunning
	case workflow.StateFailed:
		taskStatus.Phase = TaskPhaseFailed
		taskStatus.Message = status.Error
	case workflow.StateSucceeded:
		output, err := workflow.Decode[runOutput](status.Output)
		if err != nil {
			return Task{}, false, fmt.Errorf("failed to decode task %s: %w", status.ID, err)
		}

		if output.PullRequest == nil {
			return Task{}, false, nil
		}

		taskStatus.Phase = TaskPhaseRunning
		taskStatus.PullRequest = output.PullRequest
	}

	return newTask(status.ID, input.Spec, taskStatus), true, nil
}

// combine adds the tasks of workflows to the stored tasks, unless the store
// lists them, which shows them as they are now.
func combine(stored, running []Task) []Task {
	listed := make(map[string]bool, len(stored))
	for _, task := range stored {
		listed[task.Metadata.Name] = true
	}

	tasks := append([]Task(nil), stored...)

	for _, task := range running {
		if !listed[task.Metadata.Name] {
			tasks = append(tasks, task)
		}
	}

	return tasks
}

// deduplicationID identifies the workflows of equal tasks, of which only one
// may run at a time.
func deduplicationID(spec TaskSpec) string {
	return string(spec.Type) + "/" + spec.Target
}

// reportedError is an error that a workflow reported as text. It still
// matches the error it was caused by.
type reportedError struct {
	cause   error
	message string
}

func (e reportedError) Error() string {
	return e.message
}

func (e reportedError) Is(target error) bool {
	return target == e.cause
}
