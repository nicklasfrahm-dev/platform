package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

var errExecute = errors.New("node did not come back")

// fakeExecutor returns plan or planErr and executes plans in the steps of
// plannedSteps, of which the last fails with executeErr. With drift, the
// first step drifts and the execution fails with task.ErrDrift.
type fakeExecutor struct {
	plan       json.RawMessage
	planErr    error
	executeErr error
	drift      bool

	mu       sync.Mutex
	executed []string
}

// plannedCommit is the commit that the plans of fakeExecutor roll out.
var plannedCommit = task.TaskCommit{ //nolint:gochecknoglobals // A fixture of the tests.
	Sha:   "9f2c1e4b7a0d3c6e8f1a2b3c4d5e6f708192a3b4",
	Title: "feat(config): upgrade prd-cph02 to talos v1.14.8",
	Url:   "https://github.com/example/platform/commit/9f2c1e4b7a0d3c6e8f1a2b3c4d5e6f708192a3b4",
}

// executedNode is the node that the plans of fakeExecutor roll out.
const executedNode = "alpaca"

// plannedSteps are the steps of the plans of fakeExecutor.
func plannedSteps() []task.TaskStep {
	return []task.TaskStep{
		{Name: "UpgradeTalos", Target: executedNode, Phase: task.TaskStepPhasePending},
		{Name: "ApplyConfig", Target: executedNode, Phase: task.TaskStepPhasePending},
	}
}

// plannedUpgrades are what the fake executor plans to upgrade.
func plannedUpgrades() []task.TaskUpgrade {
	return []task.TaskUpgrade{task.TaskUpgradeTalos}
}

func (e *fakeExecutor) Plan(context.Context, task.TaskSpec) (task.Plan, error) {
	commit := plannedCommit

	return task.Plan{Commit: &commit, Upgrades: plannedUpgrades(), Data: e.plan, Steps: plannedSteps()}, e.planErr
}

func (e *fakeExecutor) Execute(
	ctx workflow.Context, _ task.TaskSpec, plan json.RawMessage, progress task.Progress,
) error {
	err := progress.Start(ctx, 0)
	if err != nil {
		return err //nolint:wrapcheck // The test compares the error.
	}

	_, err = ctx.Step("upgrade", func(context.Context) (json.RawMessage, error) {
		return nil, nil
	})
	if err != nil {
		return err //nolint:wrapcheck // The test compares the error of the step.
	}

	if e.drift {
		err = progress.Drift(ctx, 0)
		if err != nil {
			return err //nolint:wrapcheck // The test compares the error.
		}
	}

	err = progress.Start(ctx, 1)
	if err != nil {
		return err //nolint:wrapcheck // The test compares the error.
	}

	_, err = ctx.Step("execute", func(context.Context) (json.RawMessage, error) {
		e.mu.Lock()
		defer e.mu.Unlock()

		e.executed = append(e.executed, string(plan))

		return nil, e.executeErr
	})
	if err == nil && e.drift {
		return fmt.Errorf("%w: %s is unreachable", task.ErrDrift, executedNode)
	}

	return err //nolint:wrapcheck // The test compares the error of the step.
}

// talosSpec is the spec of a task rolling out a cluster.
func talosSpec() task.TaskSpec {
	return task.TaskSpec{Type: task.TalosRollout, Application: "prd-cph02"}
}

// executedPlan is the plan of the executors of executedTests.
const executedPlan = `{"nodes":["alpaca"]}`

// executedTest is a task of an executor and how it ends.
type executedTest struct {
	name         string
	executor     *fakeExecutor
	wantPhase    task.TaskPhase
	wantMessage  string
	wantExecuted int
	// wantSteps are the phases that the planned steps end in.
	wantSteps []task.TaskStepPhase
}

func executedTests() []executedTest {
	plan := executedPlan

	return []executedTest{
		{
			name:         "executed",
			executor:     &fakeExecutor{plan: json.RawMessage(plan)},
			wantPhase:    task.TaskPhaseCompleted,
			wantExecuted: 1,
			wantSteps: []task.TaskStepPhase{
				task.TaskStepPhaseSucceeded, task.TaskStepPhaseSucceeded, task.TaskStepPhaseSucceeded,
			},
		},
		{
			name:        "nothing to do",
			executor:    &fakeExecutor{planErr: fmt.Errorf("%w: nodes run v1.14.8", task.ErrInvalid)},
			wantPhase:   task.TaskPhaseFailed,
			wantMessage: "failed to plan task: invalid task: nodes run v1.14.8",
			wantSteps:   []task.TaskStepPhase{task.TaskStepPhaseFailed},
		},
		{
			name:         "execution fails",
			executor:     &fakeExecutor{plan: json.RawMessage(plan), executeErr: errExecute},
			wantPhase:    task.TaskPhaseFailed,
			wantMessage:  "failed to execute task: " + errExecute.Error(),
			wantExecuted: 1,
			wantSteps: []task.TaskStepPhase{
				task.TaskStepPhaseSucceeded, task.TaskStepPhaseSucceeded, task.TaskStepPhaseFailed,
			},
		},
		{
			name:         "execution drifts",
			executor:     &fakeExecutor{plan: json.RawMessage(plan), drift: true},
			wantPhase:    task.TaskPhaseFailed,
			wantMessage:  "failed to execute task: config drift: " + executedNode + " is unreachable",
			wantExecuted: 1,
			wantSteps: []task.TaskStepPhase{
				task.TaskStepPhaseSucceeded, task.TaskStepPhaseDrifted, task.TaskStepPhaseSucceeded,
			},
		},
	}
}

// assertSteps checks that the steps of a task, the step that planned it and
// the planned steps, ended in the phases of wantSteps, each started and
// completed.
func (test executedTest) assertSteps(t *testing.T, got []task.TaskStep) {
	t.Helper()

	if len(got) != len(test.wantSteps) {
		t.Fatalf("got steps %+v, want phases %q", got, test.wantSteps)
	}

	steps := append([]task.TaskStep{{Name: "Plan", Target: talosSpec().Application}}, plannedSteps()...)

	for i, step := range got {
		want := steps[i]
		if step.Name != want.Name || step.Target != want.Target || step.Phase != test.wantSteps[i] ||
			step.StartedAt == nil || step.CompletedAt == nil || step.CompletedAt.Before(*step.StartedAt) {
			t.Fatalf("got step %d %+v, want %s %s %s, started and completed",
				i, step, want.Name, want.Target, test.wantSteps[i])
		}
	}
}

func TestCreateExecuted(t *testing.T) {
	t.Parallel()

	for _, test := range executedTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			store := &fakeStore{}
			service := newService(t, store, fakeDriver{},
				task.WithExecutors(task.Executors{task.TalosRollout: test.executor}))

			created, err := service.Create(t.Context(), talosSpec())
			if err != nil {
				t.Fatal(err)
			}

			got := waitForTask(t, service, created.Metadata.Name, func(got task.Task) bool {
				return got.Status.Phase == test.wantPhase
			})

			if got.Status.PullRequest != nil || !strings.Contains(got.Status.Message, test.wantMessage) {
				t.Fatalf("got %+v, want no pull request and message %q", got.Status, test.wantMessage)
			}

			// Tasks that planned show the commit that they execute.
			planned := test.executor.planErr == nil
			if (got.Status.Commit != nil) != planned || (planned && *got.Status.Commit != plannedCommit) {
				t.Fatalf("got commit %+v, want %+v if planned", got.Status.Commit, plannedCommit)
			}

			if planned != slices.Equal(got.Status.Upgrades, plannedUpgrades()) {
				t.Fatalf("got upgrades %q, want %q if planned", got.Status.Upgrades, plannedUpgrades())
			}

			test.assertSteps(t, got.Status.Steps)
			test.assertExecuted(t, store)
		})
	}
}

// TestCreateExecutedNotOwned checks that a task whose workflow was taken
// over by another process is not published as failed by the process that
// lost it, as the task continues in the other one.
func TestCreateExecutedNotOwned(t *testing.T) {
	t.Parallel()

	engine := workflow.NewMemory()
	publisher := &fakePublisher{}
	executor := &fakeExecutor{
		plan:       json.RawMessage(executedPlan),
		executeErr: fmt.Errorf("lost the workflow: %w", workflow.ErrNotOwned),
	}

	service, err := task.NewService(&fakeStore{}, task.NewMemoryRecords(),
		task.Drivers{task.ChartUpgrade: fakeDriver{}, task.ChartRelease: fakeDriver{}},
		engine, slog.New(slog.DiscardHandler),
		task.WithExecutors(task.Executors{task.TalosRollout: executor}),
		task.WithPublisher(publisher),
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = service.Create(t.Context(), talosSpec())
	if err != nil {
		t.Fatal(err)
	}

	waitForWorkflow(t, engine, workflow.StateFailed)

	for _, published := range publisher.published() {
		if strings.HasPrefix(published, task.EventFailed+" ") {
			t.Fatalf("got events %v, want no failure of a task that continues elsewhere", publisher.published())
		}
	}
}

// waitForWorkflow waits until a workflow of engine is in state.
func waitForWorkflow(t *testing.T, engine workflow.Engine, state workflow.State) {
	t.Helper()

	deadline := time.Now().Add(waitTimeout)

	for {
		statuses, err := engine.List(t.Context(), workflow.Filter{})
		if err != nil {
			t.Fatal(err)
		}

		for _, status := range statuses {
			if status.State == state {
				return
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("got workflows %+v, want one %s", statuses, state)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// assertExecuted checks that the executor executed its plan as often as
// expected and that no pull request was opened.
func (test executedTest) assertExecuted(t *testing.T, store *fakeStore) {
	t.Helper()

	test.executor.mu.Lock()
	defer test.executor.mu.Unlock()

	if len(test.executor.executed) != test.wantExecuted ||
		(test.wantExecuted > 0 && test.executor.executed[0] != executedPlan) {
		t.Fatalf("got plans %q executed, want %d of %s", test.executor.executed, test.wantExecuted, executedPlan)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.changes) != 0 {
		t.Fatalf("got changes %+v, want no pull request", store.changes)
	}
}

func TestCreateExecutedInvalid(t *testing.T) {
	t.Parallel()

	executors := task.WithExecutors(task.Executors{task.TalosRollout: &fakeExecutor{}})
	withVersion := talosSpec()
	withVersion.Version = "v1.14.8"
	withTargets := talosSpec()
	withTargets.Targets = []task.TaskTarget{{Service: "alpaca"}}

	tests := []struct {
		name    string
		spec    task.TaskSpec
		opts    []task.Option
		wantErr string
	}{
		{name: "version", spec: withVersion, opts: []task.Option{executors}, wantErr: "have no version"},
		{name: "targets", spec: withTargets, opts: []task.Option{executors}, wantErr: "have no targets"},
		{name: "no executor", spec: talosSpec(), wantErr: "unsupported type"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			service := newService(t, &fakeStore{}, fakeDriver{}, test.opts...)

			_, err := service.Create(t.Context(), test.spec)
			if !errors.Is(err, task.ErrInvalid) || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Create() error = %v, want %v with %q", err, task.ErrInvalid, test.wantErr)
			}
		})
	}
}

func TestToWorkflowTaskExecuted(t *testing.T) {
	t.Parallel()

	input, err := json.Marshal(map[string]any{"spec": talosSpec(), "createdAt": time.Unix(0, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}

	got, listed, err := task.ToWorkflowTask(workflow.Status{
		ID:     "019b1c3e-6d10-7a8e-8b2f-1c2d3e4f5a6b",
		State:  workflow.StateSucceeded,
		Input:  input,
		Output: json.RawMessage(`{"executed":true}`),
	})
	if err != nil || !listed || got.Status.Phase != task.TaskPhaseCompleted || got.Spec.Type != task.TalosRollout {
		t.Fatalf("ToWorkflowTask() = %+v, %t, %v, want a completed TalosRollout task", got, listed, err)
	}
}

// gatedExecutor executes plans in a single step that waits until its gate is
// closed.
type gatedExecutor struct {
	gate chan struct{}
}

func (*gatedExecutor) Plan(context.Context, task.TaskSpec) (task.Plan, error) {
	return task.Plan{Steps: plannedSteps()[:1], Data: json.RawMessage(`{}`)}, nil
}

func (e *gatedExecutor) Execute(
	ctx workflow.Context, _ task.TaskSpec, _ json.RawMessage, progress task.Progress,
) error {
	err := progress.Start(ctx, 0)
	if err != nil {
		return err //nolint:wrapcheck // The test compares the error.
	}

	_, err = ctx.Step("execute", func(ctx context.Context) (json.RawMessage, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.gate:
		}

		return nil, nil
	})

	return err //nolint:wrapcheck // The test compares the error of the step.
}

// executesFirstStep reports whether a task planned and runs the first step
// of its plan.
func executesFirstStep(got task.Task) bool {
	return got.Status.Phase == task.TaskPhaseRunning && len(got.Status.Steps) == 2 &&
		got.Status.Steps[0].Phase == task.TaskStepPhaseSucceeded &&
		got.Status.Steps[1].Phase == task.TaskStepPhaseRunning && got.Status.Steps[1].StartedAt != nil
}

// TestCreateExecutedQueues checks that an executed task of an application
// that is in progress is queued after it, while only one may wait.
func TestCreateExecutedQueues(t *testing.T) {
	t.Parallel()

	executor := &gatedExecutor{gate: make(chan struct{})}
	service := newService(t, &fakeStore{}, fakeDriver{},
		task.WithExecutors(task.Executors{task.TalosRollout: executor}))

	first, err := service.Create(t.Context(), talosSpec())
	if err != nil {
		t.Fatal(err)
	}

	// The task shows the step that it executes while it runs, after the
	// step that planned it.
	waitForTask(t, service, first.Metadata.Name, executesFirstStep)

	second, err := service.Create(t.Context(), talosSpec())
	if err != nil {
		t.Fatalf("got %v while a task runs, want the task queued", err)
	}

	_, err = service.Create(t.Context(), talosSpec())
	if !errors.Is(err, task.ErrConflict) {
		t.Fatalf("got %v while a task is queued, want %v", err, task.ErrConflict)
	}

	got, err := service.Get(t.Context(), second.Metadata.Name)
	if err != nil || got.Status.Phase != task.TaskPhaseOpen {
		t.Fatalf("got %+v, %v, want the second task to wait", got.Status, err)
	}

	close(executor.gate)

	for _, created := range []task.Task{first, second} {
		waitForTask(t, service, created.Metadata.Name, func(got task.Task) bool {
			return got.Status.Phase == task.TaskPhaseCompleted
		})
	}
}

func TestCreateOnce(t *testing.T) {
	t.Parallel()

	executor := &fakeExecutor{plan: json.RawMessage(executedPlan)}
	service := newService(t, &fakeStore{}, fakeDriver{},
		task.WithExecutors(task.Executors{task.RegistryCleanup: executor}))
	spec := task.TaskSpec{
		Type:        task.RegistryCleanup,
		Application: "registry",
		Targets:     []task.TaskTarget{{Service: "images"}},
	}

	const name = "019b3c1e-8a00-7a2f-9c1d-5e2f3a4b6c7d"

	created, err := service.CreateOnce(t.Context(), name, spec)
	if err != nil || created.Metadata.Name != name {
		t.Fatalf("CreateOnce() = %+v, %v, want task %s", created, err, name)
	}

	waitForTask(t, service, name, func(got task.Task) bool { return got.Status.Phase == task.TaskPhaseCompleted })

	// The task exists, so it is neither created nor executed again.
	again, err := service.CreateOnce(t.Context(), name, spec)
	if err != nil || again.Status.Phase != task.TaskPhaseCompleted {
		t.Fatalf("CreateOnce() = %+v, %v, want the completed task", again.Status, err)
	}

	executor.mu.Lock()
	defer executor.mu.Unlock()

	if len(executor.executed) != 1 {
		t.Fatalf("executed %d times, want once", len(executor.executed))
	}

	// Names must be task IDs, which name their branches.
	_, err = service.CreateOnce(t.Context(), "cleanup", spec)
	if !errors.Is(err, task.ErrInvalid) {
		t.Fatalf("CreateOnce() error = %v, want %v", err, task.ErrInvalid)
	}

	// Targets of a RegistryCleanup task have no keys.
	spec.Targets[0].Key = "image.tag"

	_, err = service.Create(t.Context(), spec)
	if !errors.Is(err, task.ErrInvalid) || !strings.Contains(err.Error(), "have no keys") {
		t.Fatalf("Create() error = %v, want %v for keys", err, task.ErrInvalid)
	}
}

// gatedPlanner plans like its executor once gate is closed.
type gatedPlanner struct {
	*fakeExecutor

	gate chan struct{}
}

func (p *gatedPlanner) Plan(ctx context.Context, spec task.TaskSpec) (task.Plan, error) {
	select {
	case <-ctx.Done():
		return task.Plan{}, ctx.Err() //nolint:wrapcheck // The task fails with it.
	case <-p.gate:
	}

	return p.fakeExecutor.Plan(ctx, spec)
}

// TestCreateExecutedShowsPlanning checks that an executed task shows that it
// plans before the steps of its plan are known.
func TestCreateExecutedShowsPlanning(t *testing.T) {
	t.Parallel()

	planner := &gatedPlanner{fakeExecutor: &fakeExecutor{plan: json.RawMessage(executedPlan)}, gate: make(chan struct{})}
	service := newService(t, &fakeStore{}, fakeDriver{},
		task.WithExecutors(task.Executors{task.TalosRollout: planner}))

	created, err := service.Create(t.Context(), talosSpec())
	if err != nil {
		t.Fatal(err)
	}

	waitForTask(t, service, created.Metadata.Name, func(got task.Task) bool {
		return len(got.Status.Steps) == 1 && got.Status.Steps[0].Name == "Plan" &&
			got.Status.Steps[0].Phase == task.TaskStepPhaseRunning && got.Status.Steps[0].StartedAt != nil
	})

	close(planner.gate)

	waitForTask(t, service, created.Metadata.Name, func(got task.Task) bool {
		return got.Status.Phase == task.TaskPhaseCompleted && len(got.Status.Steps) == 3 &&
			got.Status.Steps[0].Phase == task.TaskStepPhaseSucceeded
	})
}
