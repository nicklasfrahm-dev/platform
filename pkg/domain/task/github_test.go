package task_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	repositoryURL = "https://github.com/nicklasfrahm-dev/platform.git"
	taskID        = "019af5d2-3c4e-7a1b-9c2d-3e4f5a6b7c8d"
	mergedID      = "019af5d2-3c4e-7a1b-9c2d-000000000006"
	closedID      = "019af5d2-3c4e-7a1b-9c2d-000000000005"
	marker        = `<!-- up:task {"id":"` + taskID + `","type":"ChartUpgrade","target":"cert-manager"} -->`
)

type staticToken struct{}

func (staticToken) Token(context.Context) (string, error) { return "token", nil }

// repoPath is the API path of the test repository.
const repoPath = "/repos/nicklasfrahm-dev/platform/"

// response is a canned response of the fake GitHub API.
type response struct {
	status int
	body   string
}

// fakeGitHub records requests and answers them like the GitHub API.
type fakeGitHub struct {
	mu       sync.Mutex
	requests []string
	bodies   map[string]map[string]any
	routes   map[string]response
}

func newFakeGitHub() *fakeGitHub {
	other := func(id string) string { return quote(strings.ReplaceAll(marker, taskID, id)) }

	return &fakeGitHub{
		bodies: make(map[string]map[string]any),
		routes: map[string]response{
			"GET " + repoPath + "git/commits/" + baseCommit:            {body: `{"tree":{"sha":"tree0"}}`},
			"POST " + repoPath + "git/trees":                           {body: `{"sha":"tree1"}`},
			"POST " + repoPath + "git/commits":                         {body: `{"sha":"commit1"}`},
			"POST " + repoPath + "git/refs":                            {status: http.StatusCreated},
			"POST " + repoPath + "issues/7/labels":                     {status: http.StatusCreated},
			"DELETE " + repoPath + "git/refs/heads/up/tasks/" + taskID: {status: http.StatusNoContent},
			"POST " + repoPath + "pulls": {
				status: http.StatusCreated,
				body:   `{"number":7,"title":"t","state":"open","html_url":"https://github.com/pr/7"}`,
			},
			"GET " + repoPath + "issues": {body: `[
				{"number":7,"state":"open","body":"x\n\n` + quote(marker) + `","pull_request":{"merged_at":null}},
				{"number":6,"state":"closed","body":"` + other(mergedID) + `",
					"pull_request":{"merged_at":"2026-01-01T00:00:00Z"}},
				{"number":5,"state":"closed","body":"` + other(closedID) + `","pull_request":{"merged_at":null}},
				{"number":4,"state":"open","body":"no marker","pull_request":{}},
				{"number":3,"state":"open","body":"` + quote(marker) + `"}
			]`},
			"GET " + repoPath + "pulls?head=nicklasfrahm-dev:up/tasks/" + taskID: {
				body: `[{"number":7,"state":"open","body":"` + quote(marker) + `"}]`,
			},
			"GET " + repoPath + "pulls": {body: `[]`},
		},
	}
}

func (f *fakeGitHub) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if req.Header.Get("Authorization") != "Bearer token" {
		writer.WriteHeader(http.StatusUnauthorized)

		return
	}

	key := req.Method + " " + req.URL.Path
	f.requests = append(f.requests, key)

	var body map[string]any

	_ = json.NewDecoder(req.Body).Decode(&body)
	f.bodies[key] = body

	resp, ok := f.routes[key+"?head="+req.URL.Query().Get("head")]
	if !ok {
		resp, ok = f.routes[key]
	}

	if !ok {
		writer.WriteHeader(http.StatusNotFound)

		return
	}

	writer.WriteHeader(cmp.Or(resp.status, http.StatusOK))
	_, _ = writer.Write([]byte(resp.body))
}

// quote escapes s for a JSON string, without the quotes.
func quote(s string) string {
	return strings.Trim(strconv.Quote(s), `"`)
}

func newGitHub(t *testing.T) (*task.GitHub, *fakeGitHub) {
	t.Helper()

	fake := newFakeGitHub()

	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	store, err := task.NewGitHub(server.URL, repositoryURL, "main", staticToken{})
	if err != nil {
		t.Fatal(err)
	}

	return store, fake
}

func newTestTask() task.Task {
	return task.Task{Spec: task.TaskSpec{Type: task.ChartUpgrade, Target: target}, Metadata: meta.ObjectMeta{Name: taskID}}
}

func TestGitHubOpen(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)

	pullRequest, err := store.Open(t.Context(), newTestTask(), task.Change{
		Title:       "feat(charts): upgrade dependencies of cert-manager",
		Description: "Upgrades.",
		Base:        baseCommit,
		Files:       map[string][]byte{"charts/cert-manager/Chart.yaml": []byte("version: 1.0.1\n")},
	})
	if err != nil {
		t.Fatal(err)
	}

	want := task.PullRequest{
		Number: 7,
		Url:    "https://github.com/pr/7",
		Title:  "t",
		Branch: "up/tasks/" + taskID,
		State:  task.PullRequestStateOpen,
	}
	if pullRequest != want {
		t.Fatalf("got %+v, want %+v", pullRequest, want)
	}

	wantRequests := []string{
		"GET " + repoPath + "git/commits/" + baseCommit,
		"POST " + repoPath + "git/trees",
		"POST " + repoPath + "git/commits",
		"POST " + repoPath + "git/refs",
		"POST " + repoPath + "pulls",
		"POST " + repoPath + "issues/7/labels",
	}
	if strings.Join(fake.requests, "\n") != strings.Join(wantRequests, "\n") {
		t.Fatalf("got requests:\n%s\nwant:\n%s", strings.Join(fake.requests, "\n"), strings.Join(wantRequests, "\n"))
	}

	ref := fake.bodies["POST "+repoPath+"git/refs"]
	if ref["ref"] != "refs/heads/up/tasks/"+taskID || ref["sha"] != "commit1" {
		t.Fatalf("got ref %v, want the task branch at commit1", ref)
	}

	pull := fake.bodies["POST "+repoPath+"pulls"]
	if body, _ := pull["body"].(string); !strings.Contains(body, marker) || pull["base"] != "main" {
		t.Fatalf("got pull request %v, want the marker and base main", pull)
	}
}

func TestGitHubOpenDeletesBranchOnFailure(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)
	fake.routes["POST "+repoPath+"pulls"] = response{
		status: http.StatusUnprocessableEntity,
		body:   `{"message":"Validation Failed"}`,
	}

	_, err := store.Open(t.Context(), newTestTask(), task.Change{Title: "t", Base: baseCommit})
	if !errors.Is(err, task.ErrGitHub) || !strings.Contains(err.Error(), "Validation Failed") {
		t.Fatalf("got %v, want %v with the message of GitHub", err, task.ErrGitHub)
	}

	last := fake.requests[len(fake.requests)-1]
	if last != "DELETE "+repoPath+"git/refs/heads/up/tasks/"+taskID {
		t.Fatalf("got last request %s, want the branch to be deleted", last)
	}
}

func TestGitHubList(t *testing.T) {
	t.Parallel()

	store, _ := newGitHub(t)

	tasks, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	want := []struct {
		id    string
		phase task.TaskPhase
		state task.PullRequestState
	}{
		{id: taskID, phase: task.TaskPhaseRunning, state: task.PullRequestStateOpen},
		{id: mergedID, phase: task.TaskPhaseCompleted, state: task.PullRequestStateMerged},
		{id: closedID, phase: task.TaskPhaseFailed, state: task.PullRequestStateClosed},
	}

	if len(tasks) != len(want) {
		t.Fatalf("got %d tasks, want %d: %+v", len(tasks), len(want), tasks)
	}

	for i, w := range want {
		got := tasks[i]
		if got.Metadata.Name != w.id || got.Status.Phase != w.phase || got.Status.PullRequest.State != w.state {
			t.Errorf("got %s %s %s, want %s %s %s", got.Metadata.Name, got.Status.Phase,
				got.Status.PullRequest.State, w.id, w.phase, w.state)
		}

		if got.Spec.Type != task.ChartUpgrade || got.Spec.Target != target {
			t.Errorf("got spec %+v, want a ChartUpgrade of %s", got.Spec, target)
		}
	}
}

func TestGitHubGet(t *testing.T) {
	t.Parallel()

	store, _ := newGitHub(t)

	got, err := store.Get(t.Context(), taskID)
	if err != nil || got.Status.PullRequest.Number != 7 {
		t.Fatalf("got %+v, %v, want pull request 7", got, err)
	}

	_, err = store.Get(t.Context(), "019af5d2-3c4e-7a1b-9c2d-000000000000")
	if !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("got %v, want %v", err, task.ErrNotFound)
	}
}

func TestNewGitHubRepositoryURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		url string
		err error
	}{
		{url: "https://github.com/nicklasfrahm-dev/platform.git"},
		{url: "https://github.com/nicklasfrahm-dev/platform"},
		{url: "https://github.example.com/org/repo.git/"},
		{url: "https://github.com/nicklasfrahm-dev", err: task.ErrInvalidRepository},
		{url: "platform.git", err: task.ErrInvalidRepository},
		{url: "https://github.com/a/b/c", err: task.ErrInvalidRepository},
	}

	for _, testCase := range tests {
		_, err := task.NewGitHub("https://api.github.com", testCase.url, "main", staticToken{})
		if !errors.Is(err, testCase.err) {
			t.Errorf("got %v for %s, want %v", err, testCase.url, testCase.err)
		}
	}
}
