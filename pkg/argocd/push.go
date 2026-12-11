// Package argocd notifies the ArgoCD instances of the clusters about pushes
// to the configuration repository, so that they refresh the affected
// applications right away instead of with their next poll.
package argocd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

const (
	// EventPushReceived is published when the served branch was pushed to.
	// Its subject is the branch and its data is the Push.
	EventPushReceived = eventbus.TypePrefix + "push.received.v1"

	// maxCommits is how many commits GitHub lists in a push event at most.
	maxCommits = 20
	// refPrefix prefixes the branch in the ref of a push.
	refPrefix = "refs/heads/"
)

// Push is a push to the served branch.
type Push struct {
	// Repository is the web URL of the repository.
	Repository string `json:"repository"`
	// Branch is the branch that was pushed to.
	Branch string `json:"branch"`
	// DefaultBranch is the default branch of the repository, which ArgoCD
	// applications tracking HEAD follow.
	DefaultBranch string `json:"defaultBranch"`
	// Before is the commit the branch pointed to before the push.
	Before string `json:"before"`
	// After is the commit the branch points to after the push.
	After string `json:"after"`
	// CommittedAt is when the head commit was made.
	CommittedAt time.Time `json:"committedAt"`
	// Files are the paths that the push added, modified or removed, relative
	// to the root of the repository, sorted and without duplicates.
	Files []string `json:"files"`
	// Truncated reports that GitHub did not list all commits of the push,
	// so that Files may miss changes.
	Truncated bool `json:"truncated"`
}

// gitHubPush holds the fields of GitHub's push event that ArgoCD reads. It
// is decoded from the deliveries of GitHub and sent to ArgoCD.
type gitHubPush struct {
	Ref        string `json:"ref"`
	Before     string `json:"before"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		HTMLURL       string `json:"html_url"`       //nolint:tagliatelle // Defined by the GitHub API.
		DefaultBranch string `json:"default_branch"` //nolint:tagliatelle // Defined by the GitHub API.
	} `json:"repository"`
	HeadCommit *struct {
		Timestamp time.Time `json:"timestamp"`
	} `json:"head_commit,omitempty"` //nolint:tagliatelle // Defined by the GitHub API.
	Commits []gitHubCommit `json:"commits"`
}

// gitHubCommit holds the changed files of a commit in GitHub's push event.
type gitHubCommit struct {
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
}

// PushConverter converts GitHub's push events of the branch of the
// repository at repositoryURL into push events. Pushes to other branches or
// repositories and deleted branches are ignored.
func PushConverter(repositoryURL, branch string) webhook.Converter {
	return func(_ context.Context, delivery webhook.Delivery) ([]event.Event, error) {
		var payload gitHubPush

		err := json.Unmarshal(delivery.Payload, &payload)
		if err != nil {
			return nil, fmt.Errorf("failed to decode push: %w", err)
		}

		if payload.Deleted || payload.HeadCommit == nil || payload.Ref != refPrefix+branch ||
			configuration.RepositorySource(payload.Repository.HTMLURL) != configuration.RepositorySource(repositoryURL) {
			return nil, nil
		}

		var files []string
		for _, commit := range payload.Commits {
			files = slices.Concat(files, commit.Added, commit.Modified, commit.Removed)
		}

		slices.Sort(files)

		evt, err := PushEvent(Push{
			Repository:    payload.Repository.HTMLURL,
			Branch:        branch,
			DefaultBranch: payload.Repository.DefaultBranch,
			Before:        payload.Before,
			After:         payload.After,
			CommittedAt:   payload.HeadCommit.Timestamp,
			Files:         slices.Compact(files),
			Truncated:     len(payload.Commits) >= maxCommits,
		})
		if err != nil {
			return nil, err
		}

		return []event.Event{evt}, nil
	}
}

// PushEvent creates the event announcing a push. Its ID is derived from the
// branch and the commits before and after the push, so that a redelivery
// yields the same event, which differs from the revision event of the same
// commit.
func PushEvent(push Push) (event.Event, error) {
	evt, err := eventbus.New(
		EventPushReceived,
		configuration.RepositorySource(push.Repository),
		push.Branch+"@"+push.Before+".."+push.After,
		push.Branch,
		push.CommittedAt,
		push,
	)
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create push event: %w", err)
	}

	return evt, nil
}

// PushFromEvent returns the push announced by an event.
func PushFromEvent(evt event.Event) (Push, error) {
	var push Push

	err := evt.DataAs(&push)
	if err != nil {
		return Push{}, fmt.Errorf("failed to decode push event %s: %w", evt.ID(), err)
	}

	return push, nil
}

// gitHubPayload returns the push as GitHub's push event, which the webhooks
// of ArgoCD accept. The changed files are reported as a single commit, as
// ArgoCD only reads their union. If GitHub did not list all files, no
// commits are reported, which makes ArgoCD refresh all applications of the
// branch.
func gitHubPayload(push Push) gitHubPush {
	payload := gitHubPush{Ref: refPrefix + push.Branch, Before: push.Before, After: push.After}
	payload.Repository.HTMLURL = push.Repository
	payload.Repository.DefaultBranch = push.DefaultBranch

	if !push.Truncated {
		payload.Commits = []gitHubCommit{{Modified: push.Files}}
	}

	return payload
}
