package task_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

const (
	// headSHA is the head commit of the pull request that is updated.
	headSHA = "head1"
	// outdatedURL is the web page of the pull request that is updated.
	outdatedURL = "https://github.com/pr/9"
	// behindJSON compares a pull request that is behind the base branch.
	behindJSON = `{"behind_by":2}`
	// rebaseConflictJSON is the answer of the GraphQL API to a rebase that
	// failed.
	rebaseConflictJSON = `{"errors":[{"message":"rebase conflict"}]}`
)

// The requests of updating the branch of pull request #9.
const (
	listPulls     = "GET " + repoPath + "pulls"
	compareHead   = "GET " + repoPath + "compare/main..." + headSHA
	rebaseRequest = "POST /graphql"
	mergeRequest  = "PUT " + repoPath + "pulls/9/update-branch"
	labelRequest  = "POST " + repoPath + "issues/9/labels"
	unlabel       = "DELETE " + repoPath + "issues/9/labels/" + task.LabelOutdated
)

// openPullJSON returns the list of open pull requests with #9, which is
// merged automatically unless autoMerge is false.
func openPullJSON(autoMerge bool, labels ...string) string {
	merge := "null"
	if autoMerge {
		merge = `{"merge_method":"squash"}`
	}

	names := make([]string, 0, len(labels))
	for _, name := range labels {
		names = append(names, `{"name":"`+name+`"}`)
	}

	return `[{"number":9,"title":"feat(up): add x","state":"open","html_url":"` + outdatedURL + `",
		"node_id":"PR_9","head":{"ref":"feature","sha":"` + headSHA + `"},
		"auto_merge":` + merge + `,"labels":[` + strings.Join(names, ",") + `]}]`
}

// updateTest is an open pull request #9, the responses to updating it and
// the requests and result that they must lead to.
type updateTest struct {
	name         string
	pulls        string
	routes       map[string]response
	wantRequests []string
	wantOutdated bool
	wantErr      bool
}

//nolint:funlen // A table of test cases.
func updateTests() []updateTest {
	rejectedGraphQL := response{body: rebaseConflictJSON}
	conflict := response{status: http.StatusUnprocessableEntity, body: `{"message":"merge conflict"}`}
	accepted := response{status: http.StatusAccepted}
	behind := response{body: behindJSON}

	return []updateTest{
		{
			name:         "up to date",
			pulls:        openPullJSON(true),
			routes:       map[string]response{compareHead: {body: `{"behind_by":0}`}},
			wantRequests: []string{listPulls, compareHead},
		},
		{
			name:         "up to date again",
			pulls:        openPullJSON(true, task.LabelOutdated),
			routes:       map[string]response{compareHead: {body: `{"behind_by":0}`}, unlabel: {}},
			wantRequests: []string{listPulls, compareHead, unlabel},
		},
		{
			name:         "rebased",
			pulls:        openPullJSON(true),
			routes:       map[string]response{compareHead: behind, rebaseRequest: {body: `{"data":{}}`}},
			wantRequests: []string{listPulls, compareHead, rebaseRequest},
		},
		{
			name:  "merged after failed rebase",
			pulls: openPullJSON(true, task.LabelOutdated),
			routes: map[string]response{
				compareHead: behind, rebaseRequest: rejectedGraphQL, mergeRequest: accepted, unlabel: {},
			},
			wantRequests: []string{listPulls, compareHead, rebaseRequest, mergeRequest, unlabel},
		},
		{
			name:         "outdated",
			pulls:        openPullJSON(true),
			routes:       map[string]response{compareHead: behind, rebaseRequest: rejectedGraphQL, mergeRequest: conflict},
			wantRequests: []string{listPulls, compareHead, rebaseRequest, mergeRequest, labelRequest},
			wantOutdated: true,
		},
		{
			name:         "still outdated",
			pulls:        openPullJSON(true, task.LabelOutdated),
			routes:       map[string]response{compareHead: behind, rebaseRequest: rejectedGraphQL, mergeRequest: conflict},
			wantRequests: []string{listPulls, compareHead, rebaseRequest, mergeRequest},
			wantOutdated: true,
		},
		{
			name:  "unavailable",
			pulls: openPullJSON(true),
			routes: map[string]response{
				compareHead: behind, rebaseRequest: {status: http.StatusBadGateway}, mergeRequest: accepted,
			},
			wantRequests: []string{listPulls, compareHead, rebaseRequest},
			wantErr:      true,
		},
		{
			name:         "without auto-merge",
			pulls:        openPullJSON(false, task.LabelOutdated),
			routes:       map[string]response{unlabel: {}},
			wantRequests: []string{listPulls, unlabel},
		},
	}
}

func TestGitHubUpdatePullRequests(t *testing.T) {
	t.Parallel()

	for _, testCase := range updateTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store, fake := newGitHub(t)
			fake.routes[listPulls] = response{body: testCase.pulls}
			fake.routes[labelRequest] = response{status: http.StatusOK}

			maps.Copy(fake.routes, testCase.routes)

			outdated, err := store.UpdatePullRequests(t.Context())
			if (err != nil) != testCase.wantErr {
				t.Fatalf("got error %v, want error %v", err, testCase.wantErr)
			}

			if !slices.Equal(fake.requests, testCase.wantRequests) {
				t.Fatalf("got requests:\n%s\nwant:\n%s",
					strings.Join(fake.requests, "\n"), strings.Join(testCase.wantRequests, "\n"))
			}

			if got := len(outdated) == 1 && outdated[0].Url == outdatedURL; got != testCase.wantOutdated {
				t.Fatalf("got outdated %+v, want #9 outdated %v", outdated, testCase.wantOutdated)
			}
		})
	}
}

func TestGitHubUpdatePullRequestsRequests(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)
	fake.routes[listPulls] = response{body: openPullJSON(true)}
	fake.routes[compareHead] = response{body: behindJSON}
	fake.routes[rebaseRequest] = response{body: rebaseConflictJSON}
	fake.routes[mergeRequest] = response{status: http.StatusUnprocessableEntity}
	fake.routes[labelRequest] = response{}

	_, err := store.UpdatePullRequests(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	variables, _ := fake.bodies[rebaseRequest]["variables"].(map[string]any)
	if variables["id"] != "PR_9" || variables["head"] != headSHA {
		t.Fatalf("got rebase variables %v, want the node and head of #9", variables)
	}

	if sha := fake.bodies[mergeRequest]["expected_head_sha"]; sha != headSHA {
		t.Fatalf("got expected head %v, want %s", sha, headSHA)
	}

	labels, _ := fake.bodies[labelRequest]["labels"].([]any)
	if len(labels) != 1 || labels[0] != task.LabelOutdated {
		t.Fatalf("got labels %v, want %s", labels, task.LabelOutdated)
	}
}

func TestGitHubOutdated(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		pulls        string
		behindBy     string
		wantOutdated int
	}{
		{name: "labelled and behind", pulls: openPullJSON(true, task.LabelOutdated), behindBy: "2", wantOutdated: 1},
		{name: "updated by hand", pulls: openPullJSON(true, task.LabelOutdated), behindBy: "0"},
		{name: "unlabelled", pulls: openPullJSON(true), behindBy: "2"},
		{name: "without auto-merge", pulls: openPullJSON(false, task.LabelOutdated), behindBy: "2"},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			store, fake := newGitHub(t)
			fake.routes[listPulls] = response{body: testCase.pulls}
			fake.routes[compareHead] = response{body: `{"behind_by":` + testCase.behindBy + `}`}

			outdated, err := store.Outdated(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(outdated) != testCase.wantOutdated {
				t.Fatalf("got outdated %+v, want %d", outdated, testCase.wantOutdated)
			}

			if testCase.wantOutdated > 0 && (outdated[0].Branch != "feature" || !outdated[0].AutoMerge) {
				t.Fatalf("got outdated %+v, want the pull request of branch feature", outdated[0])
			}
		})
	}
}

func TestGraphQLURL(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"https://api.github.com":         "https://api.github.com/graphql",
		"https://github.example/api/v3":  "https://github.example/api/graphql",
		"https://github.example/api/v3/": "https://github.example/api/graphql",
		"http://127.0.0.1:8080/github":   "http://127.0.0.1:8080/github/graphql",
	}

	for apiURL, want := range tests {
		store, err := task.NewGitHub(apiURL, repositoryURL, "main", staticToken{})
		if err != nil {
			t.Fatal(err)
		}

		if got := store.GraphQLURL(); got != want {
			t.Errorf("got %s for %s, want %s", got, apiURL, want)
		}
	}
}
