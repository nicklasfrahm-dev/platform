package components_test

import (
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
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
				steps = append(steps, task.TaskStep{Name: "ApplyConfig", Target: "nuc-0001", Phase: phase})
			}

			rollout := task.Task{
				Metadata: meta.ObjectMeta{Name: "01a289f2-8dab-78bb-818c-3d92a722c43c"},
				Spec:     task.TaskSpec{Type: task.TalosRollout, Application: "prd-cph02"},
				Status:   task.TaskStatus{Phase: task.TaskPhaseRunning, Steps: steps},
			}

			var html strings.Builder

			err := components.TaskDetail(rollout).Render(t.Context(), &html)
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
