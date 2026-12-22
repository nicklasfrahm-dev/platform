package components_test

import (
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

// Strings that the tests of steps repeat.
const (
	firstNode   = "nuc-0001"
	applyConfig = "ApplyConfig"
	firstStep   = `id="step-0"`
	secondStep  = `id="step-1"`
	firstGroup  = `id="step-group-0"`
	secondGroup = `id="step-group-3"`
	anyGroup    = "step-group"
	// rolledCluster is the cluster that the tasks roll out.
	rolledCluster = "prd-cph02"
	// retryLabel is the label of the button that retries a task.
	retryLabel = ">Retry<"
)

// stepsProgressTest is a task with steps in phases and what its progress
// shows.
type stepsProgressTest struct {
	name   string
	phases []task.TaskStepPhase
	want   []string
}

func stepsProgressTests() []stepsProgressTest {
	pending := task.TaskStepPhasePending
	running := task.TaskStepPhaseRunning
	succeeded := task.TaskStepPhaseSucceeded
	failed := task.TaskStepPhaseFailed

	return []stepsProgressTest{
		{
			name:   "not started",
			phases: []task.TaskStepPhase{pending, pending, pending},
			want:   []string{`aria-valuenow="0"`, "width: 0%", ">0%<", "steps-progress-info"},
		},
		{
			// The percentage rounds down, so it never shows more progress.
			name:   "running",
			phases: []task.TaskStepPhase{succeeded, succeeded, running},
			want:   []string{`aria-valuenow="66"`, "width: 66%", ">66%<", "steps-progress-info"},
		},
		{
			name:   "succeeded",
			phases: []task.TaskStepPhase{succeeded, succeeded, succeeded},
			want:   []string{`aria-valuenow="100"`, "width: 100%", ">100%<", "steps-progress-success"},
		},
		{
			name:   "failed",
			phases: []task.TaskStepPhase{succeeded, failed, pending},
			want:   []string{`aria-valuenow="33"`, "width: 33%", ">33%<", "steps-progress-danger"},
		},
	}
}

func TestTaskDetailStepsProgress(t *testing.T) {
	t.Parallel()

	for _, test := range stepsProgressTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			steps := make([]task.TaskStep, 0, len(test.phases))
			for _, phase := range test.phases {
				steps = append(steps, task.TaskStep{Name: applyConfig, Target: firstNode, Phase: phase})
			}

			rollout := task.Task{
				Metadata: meta.ObjectMeta{Name: "01a289f2-8dab-78bb-818c-3d92a722c43c"},
				Spec:     task.TaskSpec{Type: task.TalosRollout, Application: rolledCluster},
				Status:   task.TaskStatus{Phase: task.TaskPhaseRunning, Steps: steps},
			}

			var html strings.Builder

			err := components.TaskDetail(rollout, true).Render(t.Context(), &html)
			if err != nil {
				t.Fatal(err)
			}

			for _, want := range append(test.want, `role="progressbar"`) {
				if !strings.Contains(html.String(), want) {
					t.Errorf("task does not contain %q:\n%s", want, html.String())
				}
			}
		})
	}
}

// stepGroupsTest is a task with steps in phases and which of them the log
// collapses into groups.
type stepGroupsTest struct {
	name  string
	steps []task.TaskStep
	want  []string
	// unwanted are strings that the task must not contain.
	unwanted []string
	// before are strings that the task contains in this order.
	before []string
}

// rolloutSteps returns the steps of a rollout that upgrades nuc-0001 and
// applies nuc-0002 and nuc-0003, in phases.
func rolloutSteps(phases ...task.TaskStepPhase) []task.TaskStep {
	steps := []task.TaskStep{
		{Name: "UpgradeTalos", Target: firstNode},
		{Name: "WaitForUpgrade", Target: firstNode},
		{Name: applyConfig, Target: firstNode},
		{Name: applyConfig, Target: "nuc-0002"},
		{Name: applyConfig, Target: "nuc-0003"},
	}

	for i := range steps {
		steps[i].Phase = phases[i]
	}

	return steps
}

func stepGroupsTests() []stepGroupsTest {
	pending := task.TaskStepPhasePending
	running := task.TaskStepPhaseRunning
	succeeded := task.TaskStepPhaseSucceeded
	failed := task.TaskStepPhaseFailed

	started := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC)
	completed := started.Add(4*time.Minute + 12*time.Second)

	timed := rolloutSteps(succeeded, succeeded, succeeded, running, pending)
	timed[0].StartedAt = &started
	timed[2].CompletedAt = &completed

	return []stepGroupsTest{
		{
			name:     "running node",
			steps:    rolloutSteps(succeeded, running, pending, pending, pending),
			want:     []string{firstStep, secondStep},
			unwanted: []string{anyGroup},
			before:   []string{secondStep, firstStep, `id="steps-pending"`},
		},
		{
			name:     "node done",
			steps:    timed,
			want:     []string{firstGroup, "3 steps", "4m12s", firstStep},
			unwanted: []string{secondGroup},
			before:   []string{`id="step-3"`, firstGroup, firstStep},
		},
		{
			name:     "node failed",
			steps:    rolloutSteps(succeeded, succeeded, failed, pending, pending),
			want:     []string{`id="step-2"`},
			unwanted: []string{anyGroup},
		},
		{
			name:   "all nodes done",
			steps:  rolloutSteps(succeeded, succeeded, succeeded, succeeded, succeeded),
			want:   []string{firstGroup, secondGroup, `id="step-group-4"`, "1 step"},
			before: []string{`id="step-group-4"`, secondGroup, firstGroup},
		},
		{
			name: "no target",
			steps: []task.TaskStep{
				{Name: applyConfig, Phase: succeeded},
				{Name: applyConfig, Phase: succeeded},
			},
			want:     []string{firstStep, secondStep},
			unwanted: []string{anyGroup},
		},
	}
}

func TestTaskDetailStepGroups(t *testing.T) {
	t.Parallel()

	for _, test := range stepGroupsTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			rollout := task.Task{
				Metadata: meta.ObjectMeta{Name: "01a289f2-8dab-78bb-818c-3d92a722c43c"},
				Spec:     task.TaskSpec{Type: task.TalosRollout, Application: rolledCluster},
				Status:   task.TaskStatus{Phase: task.TaskPhaseRunning, Steps: test.steps},
			}

			var html strings.Builder

			err := components.TaskDetail(rollout, true).Render(t.Context(), &html)
			if err != nil {
				t.Fatal(err)
			}

			for _, want := range test.want {
				if !strings.Contains(html.String(), want) {
					t.Errorf("task does not contain %q:\n%s", want, html.String())
				}
			}

			for _, unwanted := range test.unwanted {
				if strings.Contains(html.String(), unwanted) {
					t.Errorf("task contains %q:\n%s", unwanted, html.String())
				}
			}

			last := -1

			for _, want := range test.before {
				at := strings.Index(html.String(), want)
				if at < 0 || at < last {
					t.Errorf("task contains %q out of order:\n%s", want, html.String())
				}

				last = at
			}
		})
	}
}

// TestTaskDetailRetry checks that only failed tasks offer to retry them, and
// that the button is disabled without a GitHub App.
func TestTaskDetailRetry(t *testing.T) {
	t.Parallel()

	const (
		taskID = "01a289f2-8dab-78bb-818c-3d92a722c43c"
		action = `hx-post="/app/tasks/` + taskID + `/retry"`
	)

	tests := []struct {
		name    string
		phase   task.TaskPhase
		enabled bool
		want    []string
		notWant []string
	}{
		{name: "failed", phase: task.TaskPhaseFailed, enabled: true, want: []string{action, retryLabel}},
		{
			name:    "failed without GitHub App",
			phase:   task.TaskPhaseFailed,
			want:    []string{retryLabel, `disabled title="Tasks require a GitHub App."`},
			notWant: []string{action},
		},
		{name: "canceled", phase: task.TaskPhaseCanceled, enabled: true, notWant: []string{retryLabel}},
		{name: "running", phase: task.TaskPhaseRunning, enabled: true, notWant: []string{retryLabel}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			rollout := task.Task{
				Metadata: meta.ObjectMeta{Name: taskID},
				Spec:     task.TaskSpec{Type: task.TalosRollout, Application: rolledCluster},
				Status:   task.TaskStatus{Phase: test.phase, Message: "failed to upgrade alpaca"},
			}

			var html strings.Builder

			err := components.TaskDetail(rollout, test.enabled).Render(t.Context(), &html)
			if err != nil {
				t.Fatal(err)
			}

			for _, want := range test.want {
				if !strings.Contains(html.String(), want) {
					t.Errorf("task does not contain %q:\n%s", want, html.String())
				}
			}

			for _, notWant := range test.notWant {
				if strings.Contains(html.String(), notWant) {
					t.Errorf("task contains %q:\n%s", notWant, html.String())
				}
			}
		})
	}
}

func TestPlainTitle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		title string
		want  string
	}{
		{title: "feat(charts): upgrade dependencies of dex", want: "Upgrade dependencies of dex"},
		{title: "fix!: drop support for v1", want: "Drop support for v1"},
		{title: "feat(config): upgrade prd-cph02 to talos v1.14.8 (#623)", want: "Upgrade prd-cph02 to talos v1.14.8 (#623)"},
		{title: "Roll out prd-cph02", want: "Roll out prd-cph02"},
		{title: "Merge branch main: update", want: "Merge branch main: update"},
		{title: "feat: ", want: "feat: "},
	}

	for _, test := range tests {
		if got := components.PlainTitle(test.title); got != test.want {
			t.Errorf("PlainTitle(%q) = %q, want %q", test.title, got, test.want)
		}
	}
}

func TestTaskDetailPatchUpgrade(t *testing.T) {
	t.Parallel()

	upgrade := task.Task{
		Metadata: meta.ObjectMeta{Name: "01a289f2-8dab-78bb-818c-3d92a722c43d"},
		Spec:     task.TaskSpec{Type: task.PatchUpgrade, Application: "nicklasfrahm-dev"},
		Status:   task.TaskStatus{Phase: task.TaskPhaseOpen},
	}

	var html strings.Builder

	// The title of a task without a pull request is its summary.
	for _, component := range []templ.Component{components.TaskTitle(upgrade), components.TaskDetail(upgrade, true)} {
		err := component.Render(t.Context(), &html)
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, want := range []string{"Upgrade Talos of the nicklasfrahm-dev patches", "patches/nicklasfrahm-dev"} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("task does not contain %q:\n%s", want, html.String())
		}
	}
}
