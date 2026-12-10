package configuration_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

const (
	repositoryURL = "https://github.com/nicklasfrahm-dev/platform.git"
	branch        = "main"
)

func TestSync(t *testing.T) {
	t.Parallel()

	repo := &fakeRepository{commit: "a"}
	svc, _ := newTestService(t, repo)
	configuration.SetSyncDelay(svc, time.Millisecond)

	err := svc.Warm(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// The snapshot is fresh, so only Sync looks for the new commit.
	repo.set("b", nil)

	revision, err := svc.Sync(t.Context(), configuration.Revision{Commit: "b"})
	if err != nil {
		t.Fatal(err)
	}

	if revision.Commit != "b" {
		t.Fatalf("got commit %s, want b", revision.Commit)
	}

	// The served commit is not fetched again.
	_, fetches := repo.counts()

	_, err = svc.Sync(t.Context(), configuration.Revision{Commit: "b"})
	if err != nil {
		t.Fatal(err)
	}

	if _, got := repo.counts(); got != fetches {
		t.Fatalf("got %d fetches, want %d", got, fetches)
	}
}

func TestSyncNotServed(t *testing.T) {
	t.Parallel()

	repo := &fakeRepository{commit: "a"}
	svc, _ := newTestService(t, repo)
	configuration.SetSyncDelay(svc, time.Millisecond)

	err := svc.Warm(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// The remote does not serve the announced commit yet.
	_, err = svc.Sync(t.Context(), configuration.Revision{Commit: "b", CommittedAt: time.Now()})
	if !errors.Is(err, configuration.ErrNotSynced) {
		t.Fatalf("got error %v, want %v", err, configuration.ErrNotSynced)
	}
}

func TestRevisionAtLeast(t *testing.T) {
	t.Parallel()

	now := time.Now()
	current := configuration.Revision{Commit: "b", CommittedAt: now}

	tests := []struct {
		name   string
		target configuration.Revision
		want   bool
	}{
		{name: "same commit", target: configuration.Revision{Commit: "b", CommittedAt: now}, want: true},
		{name: "older commit", target: configuration.Revision{Commit: "a", CommittedAt: now.Add(-time.Hour)}, want: true},
		{name: "newer commit", target: configuration.Revision{Commit: "c", CommittedAt: now.Add(time.Hour)}, want: false},
	}

	for _, testCase := range tests {
		if got := current.AtLeast(testCase.target); got != testCase.want {
			t.Errorf("%s: got %v, want %v", testCase.name, got, testCase.want)
		}
	}
}

func TestRevisionEvent(t *testing.T) {
	t.Parallel()

	revision := configuration.Revision{
		Repository:  repositoryURL,
		Branch:      branch,
		Commit:      "abc",
		CommittedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		FetchedAt:   time.Date(2026, 12, 10, 12, 1, 0, 0, time.UTC),
	}

	evt, err := configuration.RevisionEvent(revision)
	if err != nil {
		t.Fatal(err)
	}

	if evt.Type() != configuration.EventRevisionUpdated || evt.ID() != "main@abc" || evt.Subject() != branch ||
		evt.Source() != "https://github.com/nicklasfrahm-dev/platform" {
		t.Fatalf("got event %s", evt)
	}

	got, err := configuration.RevisionFromEvent(evt)
	if err != nil {
		t.Fatal(err)
	}

	if got.Commit != revision.Commit || !got.CommittedAt.Equal(revision.CommittedAt) || got.Branch != branch {
		t.Fatalf("got revision %+v, want %+v", got, revision)
	}
}

// pushPayload returns the payload of a push of commit def.
func pushPayload(ref, repository string, deleted bool) string {
	return fmt.Sprintf(`{"ref":%q,"after":"def","deleted":%t,"repository":{"html_url":%q},
		"head_commit":{"id":"def","timestamp":"2026-12-10T12:00:00+01:00"}}`, ref, deleted, repository)
}

func TestPushConverter(t *testing.T) {
	t.Parallel()

	convert := configuration.PushConverter(repositoryURL, branch)

	const webURL = "https://github.com/nicklasfrahm-dev/platform"

	tests := []struct {
		name    string
		payload string
		wantID  string
	}{
		{name: "push to the branch", payload: pushPayload("refs/heads/main", webURL, false), wantID: "main@def"},
		{name: "push to another branch", payload: pushPayload("refs/heads/up/tasks/1", webURL, false)},
		{name: "push to another repository", payload: pushPayload("refs/heads/main", webURL+"-other", false)},
		{name: "deleted branch", payload: pushPayload("refs/heads/main", webURL, true)},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			events, err := convert(t.Context(), webhook.Delivery{Event: "push", Payload: []byte(testCase.payload)})
			if err != nil {
				t.Fatal(err)
			}

			if testCase.wantID == "" {
				if len(events) != 0 {
					t.Fatalf("got %d events, want none", len(events))
				}

				return
			}

			if len(events) != 1 || events[0].ID() != testCase.wantID {
				t.Fatalf("got events %v, want one with ID %s", events, testCase.wantID)
			}

			// A poll of the same commit must yield the same event, so that
			// it is only delivered once.
			polled, err := configuration.RevisionEvent(configuration.Revision{
				Repository: repositoryURL, Branch: branch, Commit: "def",
			})
			if err != nil {
				t.Fatal(err)
			}

			if polled.Source() != events[0].Source() || polled.ID() != events[0].ID() {
				t.Fatalf("got %s/%s from the webhook and %s/%s from a poll",
					events[0].Source(), events[0].ID(), polled.Source(), polled.ID())
			}
		})
	}
}
