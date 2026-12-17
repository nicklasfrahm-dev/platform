package task

import (
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// SetClock replaces the clock of the service.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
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
