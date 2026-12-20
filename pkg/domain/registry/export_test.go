package registry

import (
	"context"
	"fmt"
	"io/fs"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// Plan exports plan for tests.
func Plan(spec CleanupPolicySpec, versions []Version, inUse func(Version) bool, now time.Time) []Version {
	return plan(spec, versions, inUse, now)
}

// InUse reports which versions of an artifact of owner the files of fsys
// refer to.
func InUse(fsys fs.FS, owner, artifact string) (func(Version) bool, error) {
	refs, err := deployedReferences(fsys, owner)
	if err != nil {
		return nil, err
	}

	return refs.inUse(artifact), nil
}

// IntervalTaskID exports intervalTaskID for tests.
func IntervalTaskID(slot time.Time) string {
	return intervalTaskID(slot)
}

// Apply plans and executes the RegistryCleanup task of spec with progress in
// a workflow in memory called id, as the task service does.
func (c *Cleanup) Apply(ctx context.Context, workflowID string, spec task.TaskSpec, progress task.Progress) error {
	engine := workflow.NewMemory()

	run, err := workflow.Register(engine, "cleanup", workflow.Versions[task.TaskSpec, none]{
		1: func(ctx workflow.Context, spec task.TaskSpec) (none, error) {
			plan, err := workflow.Step(ctx, "plan", func(ctx context.Context) (task.Plan, error) {
				return c.Plan(ctx, spec)
			})
			if err != nil {
				return none{}, fmt.Errorf("failed to plan cleanup: %w", err)
			}

			return none{}, c.Execute(ctx, spec, plan.Data, progress)
		},
	})
	if err != nil {
		return fmt.Errorf("failed to register cleanup: %w", err)
	}

	started, err := run.Start(ctx, spec, workflow.StartOptions{ID: workflowID})
	if err != nil {
		return fmt.Errorf("failed to start cleanup: %w", err)
	}

	_, err = started.Result(ctx)
	if err != nil {
		return fmt.Errorf("failed to clean up: %w", err)
	}

	return nil
}
