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
	// of tasks. Small changes to its steps are patches, see
	// workflow.Context.Patched, larger ones a new version, see
	// workflow.Versions.
	workflowName = "task"
	// queueName is the queue that runs the workflows of tasks.
	queueName = "tasks"
	// executionQueue is the queue that runs the workflows of executed tasks,
	// one per type and application at a time, in the order they were
	// created.
	executionQueue = "executions"
)

// runInput is the input of the workflow of a task, whose ID is the ID of
// the workflow.
type runInput struct {
	Spec      TaskSpec  `json:"spec"`
	CreatedAt time.Time `json:"createdAt"`
}

// runOutput is the output of the workflow of a task.
type runOutput struct {
	PullRequest *PullRequest `json:"pullRequest,omitempty"`
	// Executed reports that the task executed its plan instead of opening a
	// pull request.
	Executed bool `json:"executed,omitempty"`
}

// executionPlan is the plan of an executed task, or why it is invalid.
type executionPlan struct {
	Plan    Plan   `json:"plan"`
	Invalid string `json:"invalid,omitempty"`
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
// instead of leaving a branch or an unlabelled pull request behind. Tasks of
// an executor execute their plan instead, see execute. Every step is
// idempotent, as it may run again if it was interrupted.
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
		attribute.String("task.application", task.Spec.Application),
		attribute.String("task.version", task.Spec.Version),
		attribute.String("task.targets", FormatTargets(task.Spec.Targets)),
	)

	// A replica without a store may resume a task that another replica
	// created.
	if s.store == nil {
		return s.fail(ctx, task, ErrDisabled)
	}

	err := s.recordRunning(ctx, task)
	if err != nil {
		return s.fail(ctx, task, err)
	}

	if executor, ok := s.executors[task.Spec.Type]; ok {
		return s.execute(ctx, task, executor)
	}

	plan, err := workflow.Step(ctx, "plan", func(ctx context.Context) (planned, error) {
		return s.plan(ctx, task.Spec)
	})
	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to plan task: %w", err))
	}

	if plan.Invalid != "" {
		//nolint:err113 // The step recorded why the task is invalid as text.
		invalid := errors.New(plan.Invalid)

		return s.fail(ctx, task, fmt.Errorf("failed to plan task: %w", invalid))
	}

	conflict, err := workflow.Step(ctx, "check", func(ctx context.Context) (string, error) {
		return s.conflict(ctx, task)
	})
	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to check for equal tasks: %w", err))
	}

	if conflict != "" {
		return s.fail(ctx, task, fmt.Errorf("%w: %s is in progress", ErrConflict, conflict))
	}

	pullRequest, err := s.open(ctx, task, plan.Change)
	if err != nil {
		return s.fail(ctx, task, err)
	}

	task.Status.PullRequest = &pullRequest

	return s.created(ctx, task)
}

// execute is the workflow of a task of an executor: it records the plan of
// the task in a step, so that a resumed task executes the plan it started
// with, and executes it in the steps of the executor. Executed tasks of a
// type and application run one after another, so they need no check for
// tasks in progress.
func (s *Service) execute(ctx workflow.Context, task Task, executor Executor) (runOutput, error) {
	// Workflows that planned before the planning was shown resume without
	// showing it.
	showPlanning, err := ctx.Patched(planStepPatch)
	if err != nil {
		return s.fail(ctx, task, err)
	}

	if showPlanning {
		err = s.recordPlanning(ctx, &task)
		if err != nil {
			return s.fail(ctx, task, err)
		}
	}

	plan, err := workflow.Step(ctx, "plan", func(ctx context.Context) (executionPlan, error) {
		return planExecution(ctx, executor, task.Spec)
	})
	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to plan task: %w", err))
	}

	if plan.Invalid != "" {
		//nolint:err113 // The step recorded why the task is invalid as text.
		invalid := errors.New(plan.Invalid)

		return s.fail(ctx, task, fmt.Errorf("failed to plan task: %w", invalid))
	}

	task.Status.Commit = plan.Plan.Commit
	task.Status.Upgrades = plan.Plan.Upgrades

	// Workflows that recorded their plan before the steps were recorded
	// resume without recording them, as they recorded other steps since.
	patched, err := ctx.Patched(stepsPatch)
	if err != nil {
		return s.fail(ctx, task, err)
	}

	// The step that planned, if any, runs until the first step of the plan
	// starts or the task ends.
	planning := len(task.Status.Steps)

	if patched {
		task.Status.Steps = append(task.Status.Steps, pendingSteps(plan.Plan.Steps)...)
	}

	err = s.recordPlanned(ctx, task)
	if err != nil {
		return s.fail(ctx, task, err)
	}

	s.logger.InfoContext(ctx, "Executing task",
		slog.String("id", task.Metadata.Name),
		slog.String("type", string(task.Spec.Type)),
		slog.String("application", task.Spec.Application),
		slog.String("plan", string(plan.Plan.Data)),
	)

	progress := &stepProgress{service: s, task: &task, enabled: patched, offset: planning}

	err = executor.Execute(ctx, task.Spec, plan.Plan.Data, progress)
	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to execute task: %w", err))
	}

	return s.completed(ctx, task)
}

// recordPlanning records and publishes that an executed task started to plan,
// as its first step, which the task shows while the steps of its plan are
// not known yet.
func (s *Service) recordPlanning(ctx workflow.Context, task *Task) error {
	planning := func(startedAt time.Time) []TaskStep {
		return []TaskStep{{
			Name:      planStepName,
			Target:    task.Spec.Application,
			Phase:     TaskStepPhaseRunning,
			StartedAt: &startedAt,
		}}
	}

	startedAt, err := workflow.Step(ctx, "record-planning", func(ctx context.Context) (time.Time, error) {
		now := s.now()

		recorded := *task
		recorded.Status.Steps = planning(now)
		recorded.Status.UpdatedAt = now

		_, err := s.put(ctx, recorded)
		if err != nil {
			return time.Time{}, err
		}

		s.publish(ctx, EventUpdated, recorded, "planning")

		return now, nil
	})
	if err != nil {
		return fmt.Errorf("failed to record planning: %w", err)
	}

	// A resumed workflow replays the step without running it, so the task
	// of the workflow is updated from its output.
	task.Status.Steps = planning(startedAt)
	task.Status.UpdatedAt = startedAt

	return nil
}

// recordPlanned records and publishes that an executed task planned what it
// executes, such as its commit, so that all replicas show it running.
func (s *Service) recordPlanned(ctx workflow.Context, task Task) error {
	_, err := workflow.Step(ctx, "record-planned", func(ctx context.Context) (none, error) {
		task.Status.UpdatedAt = s.now()

		_, err := s.put(ctx, task)
		if err != nil {
			return none{}, err
		}

		s.publish(ctx, EventUpdated, task, "planned")

		return none{}, nil
	})
	if err != nil {
		return fmt.Errorf("failed to record plan: %w", err)
	}

	return nil
}

// planExecution plans a task of an executor. Invalid tasks are reported in
// the result, so that the step is neither retried nor failed.
func planExecution(ctx context.Context, executor Executor, spec TaskSpec) (executionPlan, error) {
	plan, err := executor.Plan(ctx, spec)
	if errors.Is(err, ErrInvalid) {
		return executionPlan{Invalid: err.Error()}, nil
	}

	if err != nil {
		return executionPlan{}, err //nolint:wrapcheck // The workflow describes the failed step.
	}

	return executionPlan{Plan: plan}, nil
}

// completed records and publishes that a task executed its plan and returns
// the output of its workflow.
func (s *Service) completed(ctx workflow.Context, task Task) (runOutput, error) {
	task.Status.Phase = TaskPhaseCompleted

	_, err := workflow.Step(ctx, "publish-completed", func(ctx context.Context) (none, error) {
		task.Status.UpdatedAt = s.now()
		task.Status.Steps = settleSteps(task.Status.Steps, TaskStepPhaseSucceeded, task.Status.UpdatedAt)

		_, err := s.put(ctx, task)
		if err != nil {
			return none{}, err
		}

		s.publish(ctx, EventCompleted, task, "")

		return none{}, nil
	})
	if err != nil {
		return runOutput{}, fmt.Errorf("failed to publish task: %w", err)
	}

	s.logger.InfoContext(ctx, "Executed task",
		slog.String("id", task.Metadata.Name),
		slog.String("type", string(task.Spec.Type)),
		slog.String("application", task.Spec.Application),
	)

	return runOutput{Executed: true}, nil
}

// recordRunning records that a task started running.
func (s *Service) recordRunning(ctx workflow.Context, task Task) error {
	_, err := workflow.Step(ctx, "record-running", func(ctx context.Context) (none, error) {
		task.Status.UpdatedAt = s.now()

		_, err := s.put(ctx, task)

		return none{}, err
	})
	if err != nil {
		return fmt.Errorf("failed to record task: %w", err)
	}

	return nil
}

// created records and publishes that a task opened its pull request and
// returns the output of its workflow.
func (s *Service) created(ctx workflow.Context, task Task) (runOutput, error) {
	_, err := workflow.Step(ctx, "publish", func(ctx context.Context) (none, error) {
		task.Status.UpdatedAt = s.now()

		_, err := s.put(ctx, task)
		if err != nil {
			return none{}, err
		}

		s.publish(ctx, EventCreated, task, "")

		return none{}, nil
	})
	if err != nil {
		return runOutput{}, fmt.Errorf("failed to publish task: %w", err)
	}

	s.logger.InfoContext(ctx, "Created task",
		slog.String("id", task.Metadata.Name),
		slog.String("type", string(task.Spec.Type)),
		slog.String("application", task.Spec.Application),
		slog.String("targets", FormatTargets(task.Spec.Targets)),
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

	change, err := driver.Plan(ctx, spec)
	if errors.Is(err, ErrInvalid) {
		return planned{Invalid: err.Error()}, nil
	}

	if err != nil {
		return planned{}, err //nolint:wrapcheck // The workflow describes the failed step.
	}

	return planned{Change: change}, nil
}

// conflict returns the ID of another task bound to the same type and
// application that is in progress, if any. Only one workflow per binding runs
// at a time, but another task may have opened its pull request since the
// task was created. The pull requests of the tasks that the records show in
// progress are read again, as their records may miss that they ended.
func (s *Service) conflict(ctx context.Context, task Task) (string, error) {
	tasks, err := s.records.List(ctx, listLimit)
	if err != nil {
		return "", fmt.Errorf("failed to list tasks: %w", err)
	}

	for _, other := range InProgress(tasks, task.Spec) {
		if other.Metadata.Name == task.Metadata.Name {
			continue
		}

		current, err := s.current(ctx, other)
		if err != nil {
			return "", err
		}

		if inProgress(current.Status.Phase) {
			return current.Metadata.Name, nil
		}
	}

	return "", nil
}

// current reads a task with a pull request from GitHub and records it, as
// its record may miss a change that no event reported.
func (s *Service) current(ctx context.Context, task Task) (Task, error) {
	if task.Status.PullRequest == nil {
		return task, nil
	}

	fresh, err := s.store.Get(ctx, task.Metadata.Name)
	if errors.Is(err, ErrNotFound) {
		return task, nil
	}

	if err != nil {
		return Task{}, fmt.Errorf("failed to get task %s: %w", task.Metadata.Name, err)
	}

	_, err = s.put(ctx, fresh)
	if err != nil {
		return Task{}, err
	}

	return fresh, nil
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

	return s.autoMerge(ctx, task, change, pullRequest)
}

// autoMergePatch is the patch of the workflow of tasks with pull requests
// that enables auto-merge on those whose change asks for it. Workflows that
// opened their pull request before it enable none.
const autoMergePatch = "task-auto-merge"

// autoMerge enables auto-merge on the pull request of a task if its change
// asks for it. The pull request is open either way, so a failure leaves it
// for someone to merge instead of failing the task.
func (s *Service) autoMerge(
	ctx workflow.Context,
	task Task,
	change Change,
	pullRequest PullRequest,
) (PullRequest, error) {
	patched, err := ctx.Patched(autoMergePatch)
	if err != nil {
		return PullRequest{}, fmt.Errorf("failed to check patch %s: %w", autoMergePatch, err)
	}

	if !patched || !change.AutoMerge {
		return pullRequest, nil
	}

	_, err = workflow.Step(ctx, "auto-merge", func(ctx context.Context) (none, error) {
		return none{}, s.store.EnableAutoMerge(ctx, pullRequest)
	})
	if err != nil {
		s.logger.WarnContext(ctx, "Failed to enable auto-merge",
			slog.String("id", task.Metadata.Name),
			slog.String("pullRequest", pullRequest.Url),
			slog.Any("error", err),
		)

		return pullRequest, nil
	}

	pullRequest.AutoMerge = true

	return pullRequest, nil
}

// fail publishes that a task failed and returns err, which fails the
// workflow.
func (s *Service) fail(ctx workflow.Context, task Task, err error) (runOutput, error) {
	// Another process took over the workflow and continues the task, so it
	// must not be published as failed.
	if errors.Is(err, workflow.ErrNotOwned) {
		s.logger.InfoContext(ctx, "Task continues in another process",
			slog.String("id", task.Metadata.Name),
			slog.Any("error", err),
		)

		return runOutput{}, err
	}

	task.Status.Phase = TaskPhaseFailed
	task.Status.Message = err.Error()

	// A task that drifted executed its plan, so the step that ran last
	// succeeded.
	settled := TaskStepPhaseFailed
	if errors.Is(err, ErrDrift) {
		settled = TaskStepPhaseSucceeded
	}

	_, publishErr := workflow.Step(ctx, "publish-failure", func(ctx context.Context) (none, error) {
		task.Status.UpdatedAt = s.now()
		task.Status.Steps = settleSteps(task.Status.Steps, settled, task.Status.UpdatedAt)

		_, err := s.put(ctx, task)
		if err != nil {
			return none{}, err
		}

		s.publish(ctx, EventFailed, task, "")

		return none{}, nil
	})

	s.logger.WarnContext(ctx, "Failed to run task",
		slog.String("id", task.Metadata.Name),
		slog.Any("error", err),
	)

	return runOutput{}, errors.Join(err, publishErr)
}

// workflowTasks returns the tasks of the workflows that started within the
// retention, which the records are reconciled with, such as those that
// failed before opening their pull request. Workflows that succeeded without
// a pull request are left out.
func (s *Service) workflowTasks(ctx context.Context) ([]Task, error) {
	statuses, err := s.engine.List(ctx, workflow.Filter{
		Names:        s.workflows,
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

// toWorkflowTask returns the task of a workflow, unless the workflow
// succeeded without a pull request or executing its plan, which no version
// of it does.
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

		switch {
		case output.Executed:
			taskStatus.Phase = TaskPhaseCompleted
		case output.PullRequest == nil:
			return Task{}, false, nil
		default:
			taskStatus.Phase = TaskPhaseRunning
			taskStatus.PullRequest = output.PullRequest
		}
	}

	return newTask(status.ID, input.Spec, taskStatus), true, nil
}

// deduplicationID identifies the workflows of equal tasks, of which only one
// may run at a time.
func deduplicationID(spec TaskSpec) string {
	return specID(spec)
}
