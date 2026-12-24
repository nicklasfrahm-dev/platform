package task

import (
	"net/http"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// SetClock replaces the clock of the service.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
}

// SetClient replaces the HTTP client of the store.
func (g *GitHub) SetClient(client *http.Client) {
	g.client = client
}

// GraphQLURL returns the endpoint of the GraphQL API of the store.
func (g *GitHub) GraphQLURL() string {
	return g.graphqlURL
}

// Marker is the marker of a task in the description of its pull request.
type Marker = marker

// Spec returns the spec of the task of the marker.
func (m marker) Spec() TaskSpec {
	return m.spec()
}

// ToWorkflowTask returns the task of the status of a workflow.
func ToWorkflowTask(status workflow.Status) (Task, bool, error) {
	return toWorkflowTask(status)
}

// Execute runs the workflow of a task of executor in ctx.
func (s *Service) Execute(ctx workflow.Context, task Task, executor Executor) error {
	_, err := s.execute(ctx, task, executor)

	return err
}

// NewTask returns a task.
func NewTask(id string, spec TaskSpec, status TaskStatus) Task {
	return newTask(id, spec, status)
}

// PendingSteps returns steps as not started yet.
func PendingSteps(steps []TaskStep) []TaskStep {
	return pendingSteps(steps)
}

// StartStep returns steps with the step at index running since at.
func StartStep(steps []TaskStep, index int, at time.Time) []TaskStep {
	return startStep(steps, index, at)
}

// SettleSteps returns steps with the running steps ended in phase at at.
func SettleSteps(steps []TaskStep, phase TaskStepPhase, at time.Time) []TaskStep {
	return settleSteps(steps, phase, at)
}

// WithRecorded returns task with the commit and steps of its record before.
func WithRecorded(task, before Task) Task {
	return withRecorded(task, before)
}

// CheckRun is a check run of a commit.
type CheckRun = checkRun

// ChecksState sums up the check runs of a commit.
func ChecksState(runs []CheckRun) PullRequestChecks {
	return checksState(runs)
}
