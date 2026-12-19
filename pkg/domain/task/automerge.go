package task

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

// EventAutoMergeEnabled is published when auto-merge was enabled on an open
// pull request of the base branch, which is then brought up to date with it.
// Its subject is the number of the pull request and its data is the
// PullRequest.
const EventAutoMergeEnabled = eventbus.TypePrefix + "automerge.enabled.v1"

// AutoMergeConverter converts GitHub's pull_request events that enabled
// auto-merge on an open pull request of the base branch of the repository at
// repositoryURL into EventAutoMergeEnabled, for the pull requests of tasks
// and all others alike. Other pull requests, repositories and actions are
// ignored.
func AutoMergeConverter(repositoryURL, base string) (webhook.Converter, error) {
	owner, repo, err := parseRepository(repositoryURL)
	if err != nil {
		return nil, err
	}

	return func(_ context.Context, delivery webhook.Delivery) ([]event.Event, error) {
		var payload struct {
			Action      string   `json:"action"`
			PullRequest openPull `json:"pull_request"` //nolint:tagliatelle // Defined by the GitHub API.
			Repository  struct {
				FullName string `json:"full_name"` //nolint:tagliatelle // Defined by the GitHub API.
			} `json:"repository"`
		}

		err := json.Unmarshal(delivery.Payload, &payload)
		if err != nil {
			return nil, fmt.Errorf("failed to decode pull request: %w", err)
		}

		pull := payload.PullRequest
		if payload.Action != actionAutoMergeEnabled || pull.State != stateOpen || pull.Base.Ref != base ||
			!strings.EqualFold(payload.Repository.FullName, owner+"/"+repo) {
			return nil, nil
		}

		// Redeliveries keep the ID of the delivery, so they are delivered once.
		evt, err := eventbus.New(EventAutoMergeEnabled, configuration.RepositorySource(repositoryURL),
			strconv.Itoa(pull.Number)+":"+delivery.ID, strconv.Itoa(pull.Number), delivery.ReceivedAt,
			toOpenPullRequest(pull))
		if err != nil {
			return nil, fmt.Errorf("failed to create auto-merge event: %w", err)
		}

		return []event.Event{evt}, nil
	}, nil
}

// PullRequestFromEvent returns the pull request that EventAutoMergeEnabled
// reports.
func PullRequestFromEvent(evt event.Event) (PullRequest, error) {
	var pull PullRequest

	err := evt.DataAs(&pull)
	if err != nil {
		return PullRequest{}, fmt.Errorf("failed to decode pull request event %s: %w", evt.ID(), err)
	}

	if pull.Number <= 0 {
		return PullRequest{}, fmt.Errorf("%w: event %s reports pull request %d", ErrInvalid, evt.ID(), pull.Number)
	}

	return pull, nil
}
