package task_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// The requests of enabling auto-merge on pull request #7.
const (
	getPull7      = "GET " + repoPath + "pulls/7"
	autoMergeCall = "POST /graphql"
	mergePull7    = "PUT " + repoPath + "pulls/7/merge"
	// pull7URL is the web page of pull request #7.
	pull7URL = "https://github.com/pr/7"
)

// autoMergeTest is pull request #7, the responses to enabling auto-merge on
// it and the requests and result that they must lead to.
type autoMergeTest struct {
	name         string
	routes       map[string]response
	wantRequests []string
	wantErr      bool
}

func autoMergeTests() []autoMergeTest {
	pull := response{body: `{"number":7,"state":"open","html_url":"` + pull7URL + `",
		"node_id":"PR_7","head":{"ref":"up/tasks/x","sha":"head7"}}`}

	return []autoMergeTest{
		{
			name:         "enabled",
			routes:       map[string]response{getPull7: pull, autoMergeCall: {body: `{"data":{}}`}},
			wantRequests: []string{getPull7, autoMergeCall},
		},
		{
			name: "merged as its checks passed",
			routes: map[string]response{
				getPull7:      pull,
				autoMergeCall: {body: `{"errors":[{"message":"Pull request Pull request is in clean status"}]}`},
				mergePull7:    {body: `{"merged":true}`},
			},
			wantRequests: []string{getPull7, autoMergeCall, mergePull7},
		},
		{
			name: "refused",
			routes: map[string]response{
				getPull7:      pull,
				autoMergeCall: {body: `{"errors":[{"message":"Auto merge is not allowed for this repository"}]}`},
			},
			wantRequests: []string{getPull7, autoMergeCall},
			wantErr:      true,
		},
		{
			name:         "pull request not found",
			routes:       map[string]response{getPull7: {status: http.StatusNotFound}},
			wantRequests: []string{getPull7},
			wantErr:      true,
		},
	}
}

func TestGitHubEnableAutoMerge(t *testing.T) {
	t.Parallel()

	for _, testCase := range autoMergeTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store, fake := newGitHub(t)
			fake.routes = testCase.routes

			err := store.EnableAutoMerge(t.Context(), task.PullRequest{Number: 7, Url: pull7URL})
			if (err != nil) != testCase.wantErr {
				t.Fatalf("got error %v, want error %t", err, testCase.wantErr)
			}

			fake.mu.Lock()
			defer fake.mu.Unlock()

			if !slices.Equal(fake.requests, testCase.wantRequests) {
				t.Fatalf("got requests %v, want %v", fake.requests, testCase.wantRequests)
			}

			variables, _ := fake.bodies[autoMergeCall]["variables"].(map[string]any)
			if slices.Contains(fake.requests, autoMergeCall) && variables["id"] != "PR_7" {
				t.Errorf("got GraphQL variables %v, want the node ID PR_7", variables)
			}

			if merge := fake.bodies[mergePull7]; merge != nil &&
				(merge["merge_method"] != "squash" || merge["sha"] != "head7") {
				t.Errorf("got merge %v, want a squash merge of head7", merge)
			}
		})
	}
}
