package task

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

// The events of tasks. Their data is the Task resource after the change and
// their subject is the ID of the task.
const (
	// EventCreated is published once the pull request of a task is open.
	EventCreated = eventbus.TypePrefix + "task.created.v1"
	// EventUpdated is published when the pull request of a running task
	// changed, such as when it was rebased onto a new commit of the base
	// branch, reopened or auto-merge was enabled or disabled on it.
	EventUpdated = eventbus.TypePrefix + "task.updated.v1"
	// EventCompleted is published when the pull request of a task was merged.
	EventCompleted = eventbus.TypePrefix + "task.completed.v1"
	// EventFailed is published when a task could not open its pull request
	// or it was closed without merging.
	EventFailed = eventbus.TypePrefix + "task.failed.v1"
	// EventCanceled is published when a task was superseded by its base
	// branch and its pull request was closed.
	EventCanceled = eventbus.TypePrefix + "task.canceled.v1"
	// EventDeleted is published when a task that ended was deleted, so that
	// it is no longer listed.
	EventDeleted = eventbus.TypePrefix + "task.deleted.v1"

	// EventSource is the source of all task events.
	EventSource = "/api/v1/tasks"

	// canceledMessage explains the phase of canceled tasks.
	canceledMessage = "The base branch already contains the change, so the pull request was closed."

	// actionClosed, actionReopened and the auto-merge actions are the
	// actions of GitHub's pull_request events that change tasks.
	actionClosed            = "closed"
	actionReopened          = "reopened"
	actionAutoMergeEnabled  = "auto_merge_enabled"
	actionAutoMergeDisabled = "auto_merge_disabled"
)

// EventTypes are the types of all task events.
//
//nolint:gochecknoglobals // A fixed list, like the constants it holds.
var EventTypes = []string{EventCreated, EventUpdated, EventCompleted, EventFailed, EventCanceled, EventDeleted}

// NewEvent creates an event of a task. Its ID is derived from the task and
// the type, so that every producer publishes a transition with the same ID,
// such as the webhook and the replica that noticed it. Occurrence tells
// apart repeated events of the same type, such as rebases, and is empty for
// the transitions that happen once.
func NewEvent(eventType string, task Task, occurrence string) (event.Event, error) {
	verb := strings.TrimSuffix(strings.TrimPrefix(eventType, eventbus.TypePrefix+"task."), ".v1")

	id := task.Metadata.Name + ":" + verb
	if occurrence != "" {
		id += ":" + occurrence
	}

	evt, err := eventbus.New(eventType, EventSource, id, task.Metadata.Name, task.Status.UpdatedAt, task)
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create task event: %w", err)
	}

	return evt, nil
}

// FromEvent returns the task an event reports, as it was after the change.
func FromEvent(evt event.Event) (Task, error) {
	var task Task

	err := evt.DataAs(&task)
	if err != nil {
		return Task{}, fmt.Errorf("failed to decode task event %s: %w", evt.ID(), err)
	}

	if !validID(task.Metadata.Name) {
		return Task{}, fmt.Errorf("%w: event %s reports task %q", ErrInvalid, evt.ID(), task.Metadata.Name)
	}

	return task, nil
}

// terminalEvent returns the event type of a task that ended in phase, or
// false if the phase is not terminal.
func terminalEvent(phase TaskPhase) (string, bool) {
	switch phase {
	case TaskPhaseCompleted:
		return EventCompleted, true
	case TaskPhaseFailed:
		return EventFailed, true
	case TaskPhaseCanceled:
		return EventCanceled, true
	case TaskPhaseOpen, TaskPhaseRunning:
		return "", false
	default:
		return "", false
	}
}

// PullRequestConverter converts GitHub's pull_request events of the pull
// requests of tasks in the repository at repositoryURL into task events:
// closing one completes, fails or cancels its task and reopening one updates
// it, as does enabling or disabling auto-merge. Other pull requests,
// repositories and actions are ignored.
func PullRequestConverter(repositoryURL string) (webhook.Converter, error) {
	owner, repo, err := parseRepository(repositoryURL)
	if err != nil {
		return nil, err
	}

	return func(_ context.Context, delivery webhook.Delivery) ([]event.Event, error) {
		var payload struct {
			Action      string      `json:"action"`
			PullRequest pullRequest `json:"pull_request"` //nolint:tagliatelle // Defined by the GitHub API.
			Repository  struct {
				FullName string `json:"full_name"` //nolint:tagliatelle // Defined by the GitHub API.
			} `json:"repository"`
		}

		err := json.Unmarshal(delivery.Payload, &payload)
		if err != nil {
			return nil, fmt.Errorf("failed to decode pull request: %w", err)
		}

		if !strings.EqualFold(payload.Repository.FullName, owner+"/"+repo) || !payload.PullRequest.hasLabel(Label) {
			return nil, nil
		}

		task, ok := toTask(payload.PullRequest)
		if !ok {
			return nil, nil
		}

		return pullRequestEvents(payload.Action, task, delivery.ID)
	}, nil
}

// pullRequestEvents returns the events of a task whose pull request
// changed by action.
func pullRequestEvents(action string, task Task, deliveryID string) ([]event.Event, error) {
	var (
		evt event.Event
		err error
	)

	switch action {
	case actionClosed:
		eventType, terminal := terminalEvent(task.Status.Phase)
		if !terminal {
			return nil, nil
		}

		evt, err = NewEvent(eventType, task, "")
	case actionReopened:
		evt, err = NewEvent(EventUpdated, task, "reopened:"+deliveryID)
	case actionAutoMergeEnabled, actionAutoMergeDisabled:
		evt, err = NewEvent(EventUpdated, task, "auto-merge:"+deliveryID)
	default:
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return []event.Event{evt}, nil
}
