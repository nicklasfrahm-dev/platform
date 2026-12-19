package task_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

// autoMergePayload returns a pull_request delivery of #9 with action, state,
// base branch and repository.
func autoMergePayload(action, state, base, repository string) string {
	return `{"action":"` + action + `","repository":{"full_name":"` + repository + `"},
		"pull_request":{"number":9,"title":"feat(up): add x","state":"` + state + `",
			"html_url":"` + outdatedURL + `","head":{"ref":"feature","sha":"` + headSHA + `"},
			"base":{"ref":"` + base + `"},"auto_merge":{"merge_method":"squash"}}}`
}

func TestAutoMergeConverter(t *testing.T) {
	t.Parallel()

	const repository = "nicklasfrahm-dev/platform"

	tests := []struct {
		name    string
		payload string
		want    bool
	}{
		{name: "enabled", payload: autoMergePayload("auto_merge_enabled", "open", "main", repository), want: true},
		{
			name:    "other repository case",
			payload: autoMergePayload("auto_merge_enabled", "open", "main", "NicklasFrahm-Dev/Platform"),
			want:    true,
		},
		{name: "disabled", payload: autoMergePayload("auto_merge_disabled", "open", "main", repository)},
		{name: "synchronized", payload: autoMergePayload("synchronize", "open", "main", repository)},
		{
			name:    "closed pull request",
			payload: autoMergePayload("auto_merge_enabled", string(task.PullRequestStateClosed), "main", repository),
		},
		{name: "other base", payload: autoMergePayload("auto_merge_enabled", "open", "release", repository)},
		{name: "other repository", payload: autoMergePayload("auto_merge_enabled", "open", "main", "someone/else")},
	}

	convert, err := task.AutoMergeConverter(repositoryURL, "main")
	if err != nil {
		t.Fatal(err)
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			events, err := convert(t.Context(), webhook.Delivery{
				ID: "delivery-1", Event: "pull_request", Payload: []byte(testCase.payload),
			})
			if err != nil {
				t.Fatal(err)
			}

			if got := len(events) == 1; got != testCase.want || len(events) > 1 {
				t.Fatalf("got %d events, want an event %v", len(events), testCase.want)
			}

			if testCase.want {
				checkAutoMergeEvent(t, events[0])
			}
		})
	}
}

// checkAutoMergeEvent checks that evt reports that auto-merge was enabled
// on #9.
func checkAutoMergeEvent(t *testing.T, evt event.Event) {
	t.Helper()

	if evt.Type() != task.EventAutoMergeEnabled || evt.ID() != "9:delivery-1" || evt.Subject() != "9" {
		t.Fatalf("got event %s %s about %s, want %s 9:delivery-1 about 9",
			evt.Type(), evt.ID(), evt.Subject(), task.EventAutoMergeEnabled)
	}

	pull, err := task.PullRequestFromEvent(evt)
	if err != nil {
		t.Fatal(err)
	}

	if pull != outdatedPull() {
		t.Fatalf("got pull request %+v, want %+v", pull, outdatedPull())
	}
}

func TestGitHubUpdatePullRequest(t *testing.T) {
	t.Parallel()

	getPull := "GET " + repoPath + "pulls/9"

	tests := []struct {
		name         string
		pull         string
		wantRequests []string
		wantUpdated  bool
	}{
		{
			name:         "outdated",
			pull:         `"state":"open","base":{"ref":"main"}`,
			wantRequests: []string{getPull, compareHead, rebaseRequest, mergeRequest, labelRequest},
		},
		{
			name: "closed pull request", pull: `"state":"closed","base":{"ref":"main"}`,
			wantRequests: []string{getPull}, wantUpdated: true,
		},
		{
			name: "other base", pull: `"state":"open","base":{"ref":"release"}`,
			wantRequests: []string{getPull}, wantUpdated: true,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store, fake := newGitHub(t)
			fake.routes[getPull] = response{body: `{"number":9,"html_url":"` + outdatedURL + `","node_id":"PR_9",
				"head":{"ref":"feature","sha":"` + headSHA + `"},"auto_merge":{},` + testCase.pull + `}`}
			fake.routes[compareHead] = response{body: behindJSON}
			fake.routes[rebaseRequest] = response{body: rebaseConflictJSON}
			fake.routes[mergeRequest] = response{status: http.StatusUnprocessableEntity}
			fake.routes[labelRequest] = response{}

			updated, err := store.UpdatePullRequest(t.Context(), 9)
			if err != nil {
				t.Fatal(err)
			}

			if updated != testCase.wantUpdated {
				t.Fatalf("got updated %v, want %v", updated, testCase.wantUpdated)
			}

			if !slices.Equal(fake.requests, testCase.wantRequests) {
				t.Fatalf("got requests:\n%s\nwant:\n%s",
					strings.Join(fake.requests, "\n"), strings.Join(testCase.wantRequests, "\n"))
			}
		})
	}
}
