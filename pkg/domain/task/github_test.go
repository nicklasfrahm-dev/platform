package task_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	marker        = `<!-- up:task {"id":"` + taskID + `","type":"ChartUpgrade","application":"cert-manager"} -->`
	// legacyMarker is the marker of a task opened by an earlier release,
	// which had a single target.
	legacyMarker = `<!-- up:task {"id":"` + taskID + `","type":"ChartUpgrade","target":"cert-manager"} -->`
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
	other := func(id, mark string) string { return quote(strings.ReplaceAll(mark, taskID, id)) }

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
				{"number":6,"state":"closed","body":"` + other(mergedID, legacyMarker) + `",
					"pull_request":{"merged_at":"2026-01-01T00:00:00Z"}},
				{"number":5,"state":"closed","body":"` + other(closedID, marker) + `","pull_request":{"merged_at":null}},
				{"number":4,"state":"open","body":"no marker","pull_request":{}},
				{"number":3,"state":"open","body":"` + quote(marker) + `"}
			]`},
			"GET " + repoPath + "pulls?head=nicklasfrahm-dev:up/tasks/" + taskID: {
				body: `[{"number":7,"state":"open","body":"` + quote(marker) + `"}]`,
			},
			// The open pull requests, of which #7 is merged automatically.
			"GET " + repoPath + "pulls": {body: `[
				{"number":7,"state":"open","auto_merge":{"merge_method":"squash"},"head":{"sha":"head7"}},
				{"number":3,"state":"open","auto_merge":null}
			]`},
			// The checks of #7 are still running.
			"GET " + repoPath + "commits/head7/check-runs": {body: `{"check_runs":[
				{"status":"completed","conclusion":"success"},
				{"status":"in_progress","conclusion":null}
			]}`},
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

	// The server's own client keeps parallel tests off the shared default
	// transport, whose idle connections each closing server closes.
	store.SetClient(server.Client())

	return store, fake
}

func newTestTask() task.Task {
	return task.Task{Spec: upgradeSpec(target), Metadata: meta.ObjectMeta{Name: taskID}}
}

// openChange is the change the tests open a pull request for.
func openChange() task.Change {
	return task.Change{
		Title:       "feat(charts): upgrade dependencies of cert-manager",
		Description: "Upgrades.",
		Base:        baseCommit,
		Files:       map[string][]byte{"charts/cert-manager/Chart.yaml": []byte("version: 1.0.1\n")},
	}
}

// openTask opens the pull request of a task in the steps of its workflow.
func openTask(ctx context.Context, store *task.GitHub, opened task.Task, change task.Change) (task.PullRequest, error) {
	commit, err := store.Commit(ctx, change)
	if err != nil {
		return task.PullRequest{}, fmt.Errorf("failed to commit: %w", err)
	}

	err = store.Branch(ctx, opened, commit)
	if err != nil {
		return task.PullRequest{}, fmt.Errorf("failed to branch: %w", err)
	}

	pullRequest, err := store.OpenPullRequest(ctx, opened, change)
	if err != nil {
		return task.PullRequest{}, fmt.Errorf("failed to open pull request: %w", err)
	}

	err = store.Label(ctx, pullRequest)
	if err != nil {
		return task.PullRequest{}, fmt.Errorf("failed to label: %w", err)
	}

	return pullRequest, nil
}

// openedPullRequest is the pull request the fake GitHub API opens.
func openedPullRequest() task.PullRequest {
	return task.PullRequest{
		Number: 7,
		Url:    "https://github.com/pr/7",
		Title:  "t",
		Branch: "up/tasks/" + taskID,
		State:  task.PullRequestStateOpen,
	}
}

func TestGitHubOpen(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)

	pullRequest, err := openTask(t.Context(), store, newTestTask(), openChange())
	if err != nil {
		t.Fatal(err)
	}

	if want := openedPullRequest(); pullRequest != want {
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
	if ref["ref"] != "refs/heads/up/tasks/"+taskID || ref["sha"] != newCommit {
		t.Fatalf("got ref %v, want the task branch at commit1", ref)
	}

	pull := fake.bodies["POST "+repoPath+"pulls"]
	if body, _ := pull["body"].(string); !strings.Contains(body, marker) || pull["base"] != "main" {
		t.Fatalf("got pull request %v, want the marker and base main", pull)
	}
}

// unprocessable is GitHub's response to a request it cannot process, such
// as creating a branch or pull request that already exists.
func unprocessable() response {
	return response{status: http.StatusUnprocessableEntity, body: `{"message":"Validation Failed"}`}
}

func TestGitHubBranchExists(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)
	branch := "git/refs/heads/up/tasks/" + taskID
	fake.routes["POST "+repoPath+"git/refs"] = unprocessable()
	fake.routes["PATCH "+repoPath+branch] = response{}

	err := store.Branch(t.Context(), newTestTask(), newCommit)
	if err != nil {
		t.Fatal(err)
	}

	update := fake.bodies["PATCH "+repoPath+branch]
	if update["sha"] != newCommit || update["force"] != true {
		t.Fatalf("got update %v, want the existing branch forced to commit1", update)
	}
}

func TestGitHubOpenPullRequestExists(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)
	fake.routes["POST "+repoPath+"pulls"] = unprocessable()
	fake.routes["GET "+repoPath+"pulls?head=nicklasfrahm-dev:up/tasks/"+taskID] = response{
		body: `[{"number":7,"title":"t","state":"open","html_url":"https://github.com/pr/7"}]`,
	}

	pullRequest, err := store.OpenPullRequest(t.Context(), newTestTask(), openChange())
	if err != nil {
		t.Fatal(err)
	}

	if want := openedPullRequest(); pullRequest != want {
		t.Fatalf("got %+v, want the open pull request %+v", pullRequest, want)
	}
}

func TestGitHubOpenPullRequestFails(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)
	fake.routes["POST "+repoPath+"pulls"] = unprocessable()
	fake.routes["GET "+repoPath+"pulls?head=nicklasfrahm-dev:up/tasks/"+taskID] = response{body: `[]`}

	_, err := store.OpenPullRequest(t.Context(), newTestTask(), task.Change{Title: "t", Base: baseCommit})
	if !errors.Is(err, task.ErrGitHub) || !strings.Contains(err.Error(), "Validation Failed") {
		t.Fatalf("got %v, want %v with the message of GitHub", err, task.ErrGitHub)
	}
}

func TestGitHubDeleteBranch(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusNoContent, http.StatusUnprocessableEntity} {
		store, fake := newGitHub(t)
		fake.routes["DELETE "+repoPath+"git/refs/heads/up/tasks/"+taskID] = response{status: status}

		err := store.DeleteBranch(t.Context(), newTestTask())
		if err != nil {
			t.Fatalf("got %v for status %d, want the branch to be gone", err, status)
		}
	}
}

func TestGitHubList(t *testing.T) {
	t.Parallel()

	store, _ := newGitHub(t)

	tasks, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	want := []listedTask{
		{
			id: taskID, phase: task.TaskPhaseRunning, state: task.PullRequestStateOpen,
			autoMerge: true, checks: task.PullRequestChecksPending,
		},
		{id: mergedID, phase: task.TaskPhaseCompleted, state: task.PullRequestStateMerged},
		{id: closedID, phase: task.TaskPhaseFailed, state: task.PullRequestStateClosed},
	}

	if len(tasks) != len(want) {
		t.Fatalf("got %d tasks, want %d: %+v", len(tasks), len(want), tasks)
	}

	for i, wanted := range want {
		checkListed(t, tasks[i], wanted)
	}
}

// listedTask is what a task listed from the fake GitHub API must report.
type listedTask struct {
	id        string
	phase     task.TaskPhase
	state     task.PullRequestState
	checks    task.PullRequestChecks
	autoMerge bool
}

func checkListed(t *testing.T, got task.Task, want listedTask) {
	t.Helper()

	if got.Metadata.Name != want.id || got.Status.Phase != want.phase || got.Status.PullRequest.State != want.state {
		t.Errorf("got %s %s %s, want %s %s %s", got.Metadata.Name, got.Status.Phase,
			got.Status.PullRequest.State, want.id, want.phase, want.state)
	}

	if got.Status.PullRequest.Checks != want.checks {
		t.Errorf("got checks %q of %s, want %q", got.Status.PullRequest.Checks, want.id, want.checks)
	}

	if got.Status.PullRequest.AutoMerge != want.autoMerge {
		t.Errorf("got auto-merge %t of %s, want %t", got.Status.PullRequest.AutoMerge, want.id, want.autoMerge)
	}

	if got.Spec.Type != task.ChartUpgrade || got.Spec.Application != target || len(got.Spec.Targets) != 0 {
		t.Errorf("got spec %+v, want a ChartUpgrade of %s", got.Spec, target)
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

func TestChecksState(t *testing.T) {
	t.Parallel()

	const completed = "completed"

	passed := task.CheckRun{Status: completed, Conclusion: "success"}
	skipped := task.CheckRun{Status: completed, Conclusion: "skipped"}
	running := task.CheckRun{Status: "in_progress"}
	failed := task.CheckRun{Status: completed, Conclusion: "failure"}

	tests := []struct {
		name string
		runs []task.CheckRun
		want task.PullRequestChecks
	}{
		{name: "no runs"},
		{name: "passed", runs: []task.CheckRun{passed, skipped}, want: task.PullRequestChecksPassed},
		{name: "running", runs: []task.CheckRun{passed, running}, want: task.PullRequestChecksPending},
		{name: "failed while running", runs: []task.CheckRun{running, failed}, want: task.PullRequestChecksFailed},
	}

	for _, testCase := range tests {
		if got := task.ChecksState(testCase.runs); got != testCase.want {
			t.Errorf("%s: got %q, want %q", testCase.name, got, testCase.want)
		}
	}
}
