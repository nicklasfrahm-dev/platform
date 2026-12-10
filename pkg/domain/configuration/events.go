package configuration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

// EventRevisionUpdated is published when the served branch moved to a new
// commit. Its data is the RevisionResource of the new commit.
const EventRevisionUpdated = eventbus.TypePrefix + "revision.updated.v1"

const (
	// syncAttempts is how often Sync refreshes the snapshot before it gives
	// up, as the remote may not serve a pushed commit right away.
	syncAttempts = 3
	// defaultSyncDelay is the delay between the attempts of Sync,
	// multiplied by the attempt.
	defaultSyncDelay = 2 * time.Second
)

// ErrNotSynced is returned if the remote does not serve a commit yet.
var ErrNotSynced = errors.New("commit not served yet")

// AtLeast reports whether r is the target revision or a newer one.
func (r Revision) AtLeast(target Revision) bool {
	return r.Commit == target.Commit || r.CommittedAt.After(target.CommittedAt)
}

// Sync refreshes the snapshot, regardless of its age, until it serves the
// target revision or a newer one. It is called when a new commit is
// announced, by another replica or by a webhook, so that all replicas serve
// it right away.
func (s *Service) Sync(ctx context.Context, target Revision) (Revision, error) {
	for attempt := 0; ; attempt++ {
		if current := s.current.Load(); current != nil && current.Revision.AtLeast(target) {
			return current.Revision, nil
		}

		if attempt == syncAttempts {
			return Revision{}, fmt.Errorf("%w: %s", ErrNotSynced, target.Commit)
		}

		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Revision{}, fmt.Errorf("failed to sync configuration: %w", ctx.Err())
			case <-time.After(time.Duration(attempt) * s.syncDelay):
			}
		}

		// A refresh in flight may have resolved the head before the target
		// was pushed, in which case the next attempt starts another one.
		_, err := s.wait(ctx, s.start(ctx))
		if err != nil {
			return Revision{}, err
		}
	}
}

// RevisionEvent creates the event announcing a revision. Its ID is derived
// from the branch and commit, so that all replicas and the webhook announce
// the same commit with the same event.
func RevisionEvent(revision Revision) (event.Event, error) {
	resource := RevisionResource{
		APIVersion: meta.APIVersion,
		Kind:       KindRevision,
		Metadata:   meta.Object(revision.Branch, revision.Commit),
		Spec:       RevisionSpec{Repository: revision.Repository, Branch: revision.Branch},
		Status: RevisionStatus{
			Commit:      revision.Commit,
			CommittedAt: revision.CommittedAt,
			FetchedAt:   revision.FetchedAt,
		},
	}

	evt, err := eventbus.New(
		EventRevisionUpdated,
		RepositorySource(revision.Repository),
		revision.Branch+"@"+revision.Commit,
		revision.Branch,
		revision.CommittedAt,
		resource,
	)
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create revision event: %w", err)
	}

	return evt, nil
}

// RevisionFromEvent returns the revision announced by an event.
func RevisionFromEvent(evt event.Event) (Revision, error) {
	var resource RevisionResource

	err := evt.DataAs(&resource)
	if err != nil {
		return Revision{}, fmt.Errorf("failed to decode revision event %s: %w", evt.ID(), err)
	}

	return Revision{
		Repository:  resource.Spec.Repository,
		Branch:      resource.Spec.Branch,
		Commit:      resource.Status.Commit,
		CommittedAt: resource.Status.CommittedAt,
		FetchedAt:   resource.Status.FetchedAt,
	}, nil
}

// RepositorySource returns the CloudEvents source of a repository: its URL
// without the .git suffix, so that webhooks, which report the web URL, and
// replicas, which know the clone URL, agree on it.
func RepositorySource(repositoryURL string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(repositoryURL, "/"), ".git"))
}

// pushPayload holds the fields of GitHub's push event that announce a new
// commit.
type pushPayload struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		HTMLURL string `json:"html_url"` //nolint:tagliatelle // Defined by the GitHub API.
	} `json:"repository"`
	HeadCommit *struct {
		ID        string    `json:"id"`
		Timestamp time.Time `json:"timestamp"`
	} `json:"head_commit"` //nolint:tagliatelle // Defined by the GitHub API.
}

// PushConverter converts GitHub's push events of the branch of the
// repository at repositoryURL into revision events. Pushes to other branches
// or repositories are ignored.
func PushConverter(repositoryURL, branch string) webhook.Converter {
	return func(_ context.Context, delivery webhook.Delivery) ([]event.Event, error) {
		var push pushPayload

		err := json.Unmarshal(delivery.Payload, &push)
		if err != nil {
			return nil, fmt.Errorf("failed to decode push: %w", err)
		}

		if push.Deleted || push.HeadCommit == nil || push.Ref != "refs/heads/"+branch ||
			RepositorySource(push.Repository.HTMLURL) != RepositorySource(repositoryURL) {
			return nil, nil
		}

		evt, err := RevisionEvent(Revision{
			Repository:  repositoryURL,
			Branch:      branch,
			Commit:      push.After,
			CommittedAt: push.HeadCommit.Timestamp,
			FetchedAt:   delivery.ReceivedAt,
		})
		if err != nil {
			return nil, err
		}

		return []event.Event{evt}, nil
	}
}
