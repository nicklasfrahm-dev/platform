package task_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// Times of the progress of steps.
var (
	stepStart = time.Date(2026, 12, 18, 16, 18, 25, 0, time.UTC) //nolint:gochecknoglobals // A fixture of the tests.
	stepEnd   = stepStart.Add(time.Minute)                       //nolint:gochecknoglobals // A fixture of the tests.
)

// step returns a step of node a called name in phase, started and completed
// at the times that are not nil.
func step(name string, phase task.TaskStepPhase, startedAt, completedAt *time.Time) task.TaskStep {
	return task.TaskStep{Name: name, Target: "a", Phase: phase, StartedAt: startedAt, CompletedAt: completedAt}
}

func TestStartStep(t *testing.T) {
	t.Parallel()

	pending := task.TaskStepPhasePending
	running := task.TaskStepPhaseRunning
	succeeded := task.TaskStepPhaseSucceeded
	start, end := &stepStart, &stepEnd

	tests := []struct {
		name  string
		steps []task.TaskStep
		index int
		want  []task.TaskStep
	}{
		{
			name:  "first step",
			steps: []task.TaskStep{step("UpgradeTalos", pending, nil, nil), step("ApplyConfig", pending, nil, nil)},
			want:  []task.TaskStep{step("UpgradeTalos", running, end, nil), step("ApplyConfig", pending, nil, nil)},
		},
		{
			name:  "next step completes the running one",
			steps: []task.TaskStep{step("UpgradeTalos", running, start, nil), step("ApplyConfig", pending, nil, nil)},
			index: 1,
			want:  []task.TaskStep{step("UpgradeTalos", succeeded, start, end), step("ApplyConfig", running, end, nil)},
		},
		{
			name:  "running step starts again",
			steps: []task.TaskStep{step("UpgradeTalos", succeeded, start, start), step("ApplyConfig", running, start, nil)},
			index: 1,
			want:  []task.TaskStep{step("UpgradeTalos", succeeded, start, start), step("ApplyConfig", running, end, nil)},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			before := slices.Clone(test.steps)

			got := task.StartStep(test.steps, test.index, stepEnd)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("StartStep() = %+v, want %+v", got, test.want)
			}

			// The steps of a recorded status are never changed.
			if !reflect.DeepEqual(test.steps, before) {
				t.Fatalf("StartStep() changed its input to %+v", test.steps)
			}
		})
	}
}

func TestSettleSteps(t *testing.T) {
	t.Parallel()

	pending := task.TaskStepPhasePending
	running := task.TaskStepPhaseRunning
	succeeded := task.TaskStepPhaseSucceeded
	failed := task.TaskStepPhaseFailed
	start, end := &stepStart, &stepEnd

	tests := []struct {
		name  string
		steps []task.TaskStep
		phase task.TaskStepPhase
		want  []task.TaskStep
	}{
		{
			name:  "running step succeeds",
			steps: []task.TaskStep{step("UpgradeTalos", succeeded, start, start), step("ApplyConfig", running, start, nil)},
			phase: succeeded,
			want:  []task.TaskStep{step("UpgradeTalos", succeeded, start, start), step("ApplyConfig", succeeded, start, end)},
		},
		{
			// Steps after the failed one never started.
			name:  "running step fails",
			steps: []task.TaskStep{step("UpgradeTalos", running, start, nil), step("ApplyConfig", pending, nil, nil)},
			phase: failed,
			want:  []task.TaskStep{step("UpgradeTalos", failed, start, end), step("ApplyConfig", pending, nil, nil)},
		},
		{
			name:  "nothing running",
			steps: []task.TaskStep{step("ApplyConfig", pending, nil, nil)},
			phase: failed,
			want:  []task.TaskStep{step("ApplyConfig", pending, nil, nil)},
		},
		{name: "no steps", phase: succeeded},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := task.SettleSteps(test.steps, test.phase, stepEnd)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("SettleSteps() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestPendingSteps(t *testing.T) {
	t.Parallel()

	got := task.PendingSteps([]task.TaskStep{step("ApplyConfig", task.TaskStepPhaseSucceeded, &stepStart, &stepEnd)})

	want := []task.TaskStep{step("ApplyConfig", task.TaskStepPhasePending, nil, nil)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PendingSteps() = %+v, want %+v", got, want)
	}

	if got := task.PendingSteps(nil); got != nil {
		t.Fatalf("PendingSteps(nil) = %+v, want nil", got)
	}
}

// withRecordedTest is a task rebuilt from its workflow and the steps it
// shows with the steps of its record.
type withRecordedTest struct {
	name      string
	task      task.TaskStatus
	wantSteps []task.TaskStep
}

// recordedSteps are the steps of the record of withRecordedTests.
func recordedSteps() []task.TaskStep {
	return []task.TaskStep{
		step("UpgradeTalos", task.TaskStepPhaseSucceeded, &stepStart, &stepStart),
		step("ApplyConfig", task.TaskStepPhaseRunning, &stepStart, nil),
	}
}

func withRecordedTests() []withRecordedTest {
	start, end := &stepStart, &stepEnd
	running := task.TaskStepPhaseRunning
	upgraded := step("UpgradeTalos", task.TaskStepPhaseSucceeded, start, start)

	return []withRecordedTest{
		{
			name:      "running",
			task:      task.TaskStatus{Phase: task.TaskPhaseRunning, UpdatedAt: stepEnd},
			wantSteps: recordedSteps(),
		},
		{
			name:      "completed",
			task:      task.TaskStatus{Phase: task.TaskPhaseCompleted, UpdatedAt: stepEnd},
			wantSteps: []task.TaskStep{upgraded, step("ApplyConfig", task.TaskStepPhaseSucceeded, start, end)},
		},
		{
			name:      "failed",
			task:      task.TaskStatus{Phase: task.TaskPhaseFailed, Message: errExecute.Error(), UpdatedAt: stepEnd},
			wantSteps: []task.TaskStep{upgraded, step("ApplyConfig", task.TaskStepPhaseFailed, start, end)},
		},
		{
			name: "own steps",
			task: task.TaskStatus{
				Phase: task.TaskPhaseRunning, UpdatedAt: stepEnd,
				Steps: []task.TaskStep{step("ApplyConfig", running, end, nil)},
			},
			wantSteps: []task.TaskStep{step("ApplyConfig", running, end, nil)},
		},
	}
}

func TestWithRecorded(t *testing.T) {
	t.Parallel()

	commit := plannedCommit

	for _, test := range withRecordedTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			before := task.NewTask("1", talosSpec(), task.TaskStatus{
				Phase: task.TaskPhaseRunning, Commit: &commit, Steps: recordedSteps(), UpdatedAt: stepStart,
				Upgrades: []task.TaskUpgrade{task.TaskUpgradeKubernetes},
			})

			got := task.WithRecorded(task.NewTask("1", talosSpec(), test.task), before)
			if got.Status.Commit == nil || *got.Status.Commit != commit {
				t.Fatalf("got commit %+v, want %+v", got.Status.Commit, commit)
			}

			if !slices.Equal(got.Status.Upgrades, before.Status.Upgrades) {
				t.Fatalf("got upgrades %q, want %q", got.Status.Upgrades, before.Status.Upgrades)
			}

			if !reflect.DeepEqual(got.Status.Steps, test.wantSteps) {
				t.Fatalf("got steps %+v, want %+v", got.Status.Steps, test.wantSteps)
			}

			if got.Status.Phase != test.task.Phase || got.Status.Message != test.task.Message {
				t.Fatalf("got status %+v, want the phase and message of %+v", got.Status, test.task)
			}
		})
	}
}

// patchContext runs the steps of a workflow right away and records their
// names. It takes the patches named in patches.
type patchContext struct {
	context.Context //nolint:containedctx // A workflow.Context is a context.

	patches []string
	steps   []string
}

func (*patchContext) ID() string               { return "test" }
func (*patchContext) Trace() map[string]string { return nil }
func (c *patchContext) Patched(name string) (bool, error) {
	return slices.Contains(c.patches, name), nil
}
func (*patchContext) DeprecatePatch(string) error { return nil }

func (c *patchContext) Step(name string, fn workflow.StepFunc) (json.RawMessage, error) {
	c.steps = append(c.steps, name)

	return fn(c.Context)
}

// stepsPatchTest is a workflow of an executed task that took patches.
type stepsPatchTest struct {
	name          string
	patches       []string
	wantWorkflow  []string
	wantStepCount int
}

// stepsPatchTests are the workflows that took the patches of the steps,
// newest first.
func stepsPatchTests() []stepsPatchTest {
	steps := []string{
		"plan", "record-planned", "record-step/0", "upgrade", "record-step/1", "execute", "publish-completed",
	}

	return []stepsPatchTest{
		{
			name:          "patched",
			patches:       []string{"task-plan-step", "task-steps"},
			wantWorkflow:  append([]string{"record-planning"}, steps...),
			wantStepCount: 3,
		},
		{
			name:          "planned before the plan step",
			patches:       []string{"task-steps"},
			wantWorkflow:  steps,
			wantStepCount: 2,
		},
		{
			name: "planned before the patch",
			wantWorkflow: slices.DeleteFunc(slices.Clone(steps), func(step string) bool {
				return strings.HasPrefix(step, "record-step/")
			}),
		},
	}
}

// TestExecuteStepsPatch checks that only workflows that take the patches of
// the steps record them, so that workflows that recorded other steps before
// them resume with the steps they recorded.
func TestExecuteStepsPatch(t *testing.T) {
	t.Parallel()

	for _, test := range stepsPatchTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			service := newService(t, &fakeStore{}, fakeDriver{})
			ctx := &patchContext{Context: t.Context(), patches: test.patches}
			running := task.NewTask("1", talosSpec(), task.TaskStatus{Phase: task.TaskPhaseRunning})

			err := service.Execute(ctx, running, &fakeExecutor{plan: json.RawMessage(executedPlan)})
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(ctx.steps, test.wantWorkflow) {
				t.Fatalf("got workflow steps %q, want %q", ctx.steps, test.wantWorkflow)
			}

			got, err := service.Get(t.Context(), "1")
			if err != nil {
				t.Fatal(err)
			}

			if got.Status.Phase != task.TaskPhaseCompleted || len(got.Status.Steps) != test.wantStepCount {
				t.Fatalf("got status %+v, want completed with %d steps", got.Status, test.wantStepCount)
			}

			for _, step := range got.Status.Steps {
				if step.Phase != task.TaskStepPhaseSucceeded {
					t.Fatalf("got steps %+v, want all succeeded", got.Status.Steps)
				}
			}
		})
	}
}
