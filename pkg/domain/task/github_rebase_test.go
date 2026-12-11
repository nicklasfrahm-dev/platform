package task_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

const (
	// newBase is the commit of the base branch tasks are rebased onto.
	newBase = "def"
	// upgradeTitle is the title of the change of the test task.
	upgradeTitle = "feat(charts): upgrade dependencies of cert-manager"
	// upgradeFile is the file the test task changes.
	upgradeFile = "charts/cert-manager/Chart.yaml"
)

func newRunningTask() task.Task {
	running := newTestTask()
	running.Status = task.TaskStatus{
		Phase: task.TaskPhaseRunning,
		PullRequest: &task.PullRequest{
			Number: 7,
			Url:    "https://github.com/pr/7",
			Branch: task.BranchPrefix + taskID,
			State:  task.PullRequestStateOpen,
		},
	}

	return running
}

func newRebaseGitHub(t *testing.T, comparison string) (*task.GitHub, *fakeGitHub) {
	t.Helper()

	store, fake := newGitHub(t)
	fake.routes["GET "+repoPath+"compare/"+newBase+"...up/tasks/"+taskID] = response{body: comparison}
	fake.routes["GET "+repoPath+"git/commits/"+newBase] = response{body: `{"tree":{"sha":"tree0"}}`}
	fake.routes["PATCH "+repoPath+"git/refs/heads/up/tasks/"+taskID] = response{}
	fake.routes["PATCH "+repoPath+"pulls/7"] = response{}

	return store, fake
}

func rebaseChange() task.Change {
	return task.Change{
		Title:       upgradeTitle,
		Description: "Upgrades.",
		Base:        newBase,
		Files:       map[string][]byte{upgradeFile: []byte("version: 1.0.2\n")},
	}
}

func TestGitHubRebase(t *testing.T) {
	t.Parallel()

	store, fake := newRebaseGitHub(t, `{"ahead_by":1,"behind_by":3}`)

	rebased, err := store.Rebase(t.Context(), newRunningTask(), rebaseChange())
	if err != nil || !rebased {
		t.Fatalf("got %v, %v, want the task to be rebased", rebased, err)
	}

	wantRequests := []string{
		"GET " + repoPath + "compare/" + newBase + "...up/tasks/" + taskID,
		"GET " + repoPath + "git/commits/" + newBase,
		"POST " + repoPath + "git/trees",
		"POST " + repoPath + "git/commits",
		"PATCH " + repoPath + "git/refs/heads/up/tasks/" + taskID,
		"PATCH " + repoPath + "pulls/7",
	}
	if strings.Join(fake.requests, "\n") != strings.Join(wantRequests, "\n") {
		t.Fatalf("got requests:\n%s\nwant:\n%s", strings.Join(fake.requests, "\n"), strings.Join(wantRequests, "\n"))
	}

	commit := fake.bodies["POST "+repoPath+"git/commits"]
	if parents, _ := commit["parents"].([]any); len(parents) != 1 || parents[0] != newBase {
		t.Fatalf("got commit %v, want it on top of %s", commit, newBase)
	}

	ref := fake.bodies["PATCH "+repoPath+"git/refs/heads/up/tasks/"+taskID]
	if ref["sha"] != newCommit || ref["force"] != true {
		t.Fatalf("got ref update %v, want a forced update to commit1", ref)
	}

	pull := fake.bodies["PATCH "+repoPath+"pulls/7"]
	if body, _ := pull["body"].(string); !strings.Contains(body, marker) || pull["title"] != rebaseChange().Title {
		t.Fatalf("got pull request update %v, want the new title and the marker", pull)
	}
}

func TestGitHubRebaseUpToDate(t *testing.T) {
	t.Parallel()

	store, fake := newRebaseGitHub(t, `{"ahead_by":1,"behind_by":0}`)

	rebased, err := store.Rebase(t.Context(), newRunningTask(), rebaseChange())
	if err != nil || rebased {
		t.Fatalf("got %v, %v, want the task to be left alone", rebased, err)
	}

	if len(fake.requests) != 1 {
		t.Fatalf("got requests %v, want only the comparison", fake.requests)
	}
}

func TestGitHubRebaseDiverged(t *testing.T) {
	t.Parallel()

	store, fake := newRebaseGitHub(t, `{"ahead_by":2,"behind_by":3}`)

	_, err := store.Rebase(t.Context(), newRunningTask(), rebaseChange())
	if !errors.Is(err, task.ErrDiverged) {
		t.Fatalf("got %v, want %v", err, task.ErrDiverged)
	}

	if len(fake.requests) != 1 {
		t.Fatalf("got requests %v, want only the comparison", fake.requests)
	}
}

func TestGitHubRebaseWithoutPullRequest(t *testing.T) {
	t.Parallel()

	store, _ := newGitHub(t)

	_, err := store.Rebase(t.Context(), newTestTask(), rebaseChange())
	if !errors.Is(err, task.ErrNoPullRequest) {
		t.Fatalf("got %v, want %v", err, task.ErrNoPullRequest)
	}
}

func TestGitHubCancel(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)
	fake.routes["POST "+repoPath+"issues/7/comments"] = response{}
	fake.routes["PATCH "+repoPath+"pulls/7"] = response{}

	err := store.Cancel(t.Context(), newRunningTask(), "Superseded.")
	if err != nil {
		t.Fatal(err)
	}

	// The label is added before closing, so that the webhook of the closing
	// already reports the task as canceled.
	wantRequests := []string{
		"POST " + repoPath + "issues/7/labels",
		"POST " + repoPath + "issues/7/comments",
		"PATCH " + repoPath + "pulls/7",
		"DELETE " + repoPath + "git/refs/heads/up/tasks/" + taskID,
	}
	if strings.Join(fake.requests, "\n") != strings.Join(wantRequests, "\n") {
		t.Fatalf("got requests:\n%s\nwant:\n%s", strings.Join(fake.requests, "\n"), strings.Join(wantRequests, "\n"))
	}

	labels, _ := fake.bodies["POST "+repoPath+"issues/7/labels"]["labels"].([]any)
	if len(labels) != 1 || labels[0] != task.LabelCanceled {
		t.Fatalf("got labels %v, want %s", labels, task.LabelCanceled)
	}

	if state := fake.bodies["PATCH "+repoPath+"pulls/7"]["state"]; state != "closed" {
		t.Fatalf("got state %v, want closed", state)
	}
}

func TestGitHubListCanceled(t *testing.T) {
	t.Parallel()

	store, fake := newGitHub(t)
	fake.routes["GET "+repoPath+"issues"] = response{body: `[
		{"number":7,"state":"closed","body":"` + quote(marker) + `","pull_request":{"merged_at":null},
			"labels":[{"name":"up-task"},{"name":"up-task-canceled"}]}
	]`}

	tasks, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(tasks) != 1 || tasks[0].Status.Phase != task.TaskPhaseCanceled ||
		tasks[0].Status.PullRequest.State != task.PullRequestStateClosed {
		t.Fatalf("got tasks %+v, want one canceled task", tasks)
	}
}
