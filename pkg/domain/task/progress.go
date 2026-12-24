package task

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// stepsPatch is the patch of the workflow of executed tasks that records the
// progress of their steps. Workflows that planned before it record none.
const stepsPatch = "task-steps"

// planStepPatch is the patch of the workflow of executed tasks that shows
// their planning as their first step, so that a task that plans shows its
// progress before the steps of its plan are known. Workflows that planned
// before it show no such step.
const planStepPatch = "task-plan-step"

// planStepName is the name of the step of an executed task that plans it.
const planStepName = "Plan"

// stepProgress records the progress of the steps of an executed task, each
// in a step of its workflow that records and publishes the task, so that all
// replicas show it.
type stepProgress struct {
	service *Service
	// task is the task of the workflow, which completed and fail record with
	// the progress.
	task *Task
	// enabled reports whether the workflow took the stepsPatch.
	enabled bool
	// offset is the index of the first step of the plan in the steps of the
	// task, which follow the step that planned it, if any.
	offset int
}

var _ Progress = (*stepProgress)(nil)

// Start implements Progress. Without steps, such as for a workflow that
// planned before the steps were recorded, nothing is recorded. A step that
// is not planned is only logged, as a rollout must not fail for its progress.
func (p *stepProgress) Start(ctx workflow.Context, index int) error {
	return p.record(ctx, index, "step", startStep)
}

// Drift implements Progress, like Start.
func (p *stepProgress) Drift(ctx workflow.Context, index int) error {
	return p.record(ctx, index, "drift", driftStep)
}

// record records and publishes the steps that change returns for the step
// of the plan at index, in the step of the workflow called record-<kind>/
// followed by index.
func (p *stepProgress) record(
	ctx workflow.Context,
	index int,
	kind string,
	change func(steps []TaskStep, index int, when time.Time) []TaskStep,
) error {
	if !p.enabled || len(p.task.Status.Steps) == 0 {
		return nil
	}

	step := index + p.offset

	if index < 0 || step >= len(p.task.Status.Steps) {
		p.service.logger.WarnContext(ctx, "Skipped progress of unplanned step",
			slog.String("id", p.task.Metadata.Name),
			slog.Int("step", index),
			slog.Int("steps", len(p.task.Status.Steps)),
		)

		return nil
	}

	occurrence := kind + ":" + strconv.Itoa(index)
	name := "record-" + kind + "/" + strconv.Itoa(index)

	recordedAt, err := workflow.Step(ctx, name, func(ctx context.Context) (time.Time, error) {
		now := p.service.now()

		task := *p.task
		task.Status.Steps = change(task.Status.Steps, step, now)
		task.Status.UpdatedAt = now

		_, err := p.service.put(ctx, task)
		if err != nil {
			return time.Time{}, err
		}

		p.service.publish(ctx, EventUpdated, task, occurrence)

		return now, nil
	})
	if err != nil {
		return fmt.Errorf("failed to record progress: %w", err)
	}

	// A resumed workflow replays the step without running it, so the task
	// of the workflow is updated from its output.
	p.task.Status.Steps = change(p.task.Status.Steps, step, recordedAt)
	p.task.Status.UpdatedAt = recordedAt

	return nil
}

// pendingSteps returns steps as not started yet.
func pendingSteps(steps []TaskStep) []TaskStep {
	if len(steps) == 0 {
		return nil
	}

	pending := slices.Clone(steps)
	for i := range pending {
		pending[i].Phase = TaskStepPhasePending
		pending[i].StartedAt = nil
		pending[i].CompletedAt = nil
	}

	return pending
}

// startStep returns steps with the step at index running since when, which
// completes the steps that were running before.
func startStep(steps []TaskStep, index int, when time.Time) []TaskStep {
	started := slices.Clone(steps)

	for i := range started {
		if i != index && started[i].Phase == TaskStepPhaseRunning {
			started[i].Phase = TaskStepPhaseSucceeded
			started[i].CompletedAt = &when
		}
	}

	started[index].Phase = TaskStepPhaseRunning
	started[index].StartedAt = &when
	started[index].CompletedAt = nil

	return started
}

// driftStep returns steps with the step at index drifted at when.
func driftStep(steps []TaskStep, index int, when time.Time) []TaskStep {
	drifted := slices.Clone(steps)

	drifted[index].Phase = TaskStepPhaseDrifted
	drifted[index].CompletedAt = &when

	return drifted
}

// settleSteps returns steps with the running steps ended in phase at when.
// Pending steps stay pending, as they never started.
func settleSteps(steps []TaskStep, phase TaskStepPhase, when time.Time) []TaskStep {
	if len(steps) == 0 {
		return steps
	}

	settled := slices.Clone(steps)

	for i := range settled {
		if settled[i].Phase == TaskStepPhaseRunning {
			settled[i].Phase = phase
			settled[i].CompletedAt = &when
		}
	}

	return settled
}

// withRecorded returns task, rebuilt from its pull request or workflow, with
// what only the record before knows: the commit, the upgrades and the steps
// of an executed task. Running steps end with the task if it completed or
// failed.
func withRecorded(task, before Task) Task {
	if task.Status.Commit == nil {
		task.Status.Commit = before.Status.Commit
	}

	if len(task.Status.Upgrades) == 0 {
		task.Status.Upgrades = before.Status.Upgrades
	}

	if len(task.Status.Steps) > 0 {
		return task
	}

	task.Status.Steps = before.Status.Steps

	switch task.Status.Phase {
	case TaskPhaseCompleted:
		task.Status.Steps = settleSteps(task.Status.Steps, TaskStepPhaseSucceeded, task.Status.UpdatedAt)
	case TaskPhaseFailed, TaskPhaseCanceled:
		task.Status.Steps = settleSteps(task.Status.Steps, TaskStepPhaseFailed, task.Status.UpdatedAt)
	case TaskPhaseOpen, TaskPhaseRunning:
	}

	return task
}
