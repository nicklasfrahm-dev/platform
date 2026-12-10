package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// Label marks the pull requests opened by tasks.
	Label = "up-task"
	// BranchPrefix is the prefix of the branches of tasks.
	BranchPrefix = "up/tasks/"

	// requestTimeout bounds a single request to the GitHub API.
	requestTimeout = 30 * time.Second
	// listLimit is the number of most recent tasks that are listed.
	listLimit = 100
	// regularFile is the Git mode of a regular file.
	regularFile = "100644"
	// errorBodyLimit bounds how much of an error response is read.
	errorBodyLimit = 4096
)

var (
	// ErrInvalidRepository is returned if a repository URL does not name a
	// GitHub repository.
	ErrInvalidRepository = errors.New("invalid GitHub repository URL")
	// ErrGitHub is returned if the GitHub API rejects a request.
	ErrGitHub = errors.New("GitHub API request failed")

	// markerPattern finds the marker of a task in a pull request description.
	markerPattern = regexp.MustCompile(`<!-- up:task (\{[^\n]*?\}) -->`)
)

// TokenSource provides tokens for the GitHub API.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// GitHub stores tasks as pull requests of a GitHub repository. The pull
// requests are labelled with Label and carry the spec of their task in a
// hidden marker in their description.
type GitHub struct {
	apiURL string
	owner  string
	repo   string
	base   string
	tokens TokenSource
	client *http.Client
}

// NewGitHub creates a store for the repository at repositoryURL, such as
// https://github.com/nicklasfrahm-dev/platform.git, whose pull requests
// target the base branch.
func NewGitHub(apiURL, repositoryURL, base string, tokens TokenSource) (*GitHub, error) {
	owner, repo, err := parseRepository(repositoryURL)
	if err != nil {
		return nil, err
	}

	return &GitHub{
		apiURL: strings.TrimSuffix(apiURL, "/"),
		owner:  owner,
		repo:   repo,
		base:   base,
		tokens: tokens,
		client: &http.Client{Timeout: requestTimeout},
	}, nil
}

// parseRepository returns the owner and name of a repository from its URL.
func parseRepository(repositoryURL string) (string, string, error) {
	parsed, err := url.Parse(repositoryURL)
	if err != nil || parsed.Host == "" {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidRepository, repositoryURL)
	}

	segments := strings.Split(strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git"), "/")
	if len(segments) != 2 || segments[0] == "" || segments[1] == "" {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidRepository, repositoryURL)
	}

	return segments[0], segments[1], nil
}

// marker identifies the task of a pull request.
type marker struct {
	ID     string   `json:"id"`
	Type   TaskType `json:"type"`
	Target string   `json:"target"`
}

// pullRequest holds the fields shared by GitHub's issue and pull request
// resources.
type pullRequest struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	HTMLURL   string     `json:"html_url"` //nolint:tagliatelle // Defined by the GitHub API.
	Body      string     `json:"body"`
	CreatedAt time.Time  `json:"created_at"` //nolint:tagliatelle // Defined by the GitHub API.
	UpdatedAt time.Time  `json:"updated_at"` //nolint:tagliatelle // Defined by the GitHub API.
	MergedAt  *time.Time `json:"merged_at"`  //nolint:tagliatelle // Defined by the GitHub API.
}

// issue is a GitHub issue, which may be a pull request.
type issue struct {
	pullRequest

	PullRequest *struct {
		MergedAt *time.Time `json:"merged_at"` //nolint:tagliatelle // Defined by the GitHub API.
	} `json:"pull_request"` //nolint:tagliatelle // Defined by the GitHub API.
}

// List implements Store. It lists the most recent pull requests with Label.
func (g *GitHub) List(ctx context.Context) ([]Task, error) {
	query := url.Values{
		"labels":    {Label},
		"state":     {"all"},
		"sort":      {"created"},
		"direction": {"desc"},
		"per_page":  {strconv.Itoa(listLimit)},
	}

	var issues []issue

	err := g.do(ctx, http.MethodGet, g.repoPath("issues")+"?"+query.Encode(), nil, &issues)
	if err != nil {
		return nil, err
	}

	tasks := make([]Task, 0, len(issues))

	for _, item := range issues {
		if item.PullRequest == nil {
			continue
		}

		item.MergedAt = item.PullRequest.MergedAt

		if task, ok := toTask(item.pullRequest); ok {
			tasks = append(tasks, task)
		}
	}

	return tasks, nil
}

// Get implements Store. It looks up the pull request of the task's branch.
func (g *GitHub) Get(ctx context.Context, name string) (Task, error) {
	query := url.Values{
		"head":  {g.owner + ":" + BranchPrefix + name},
		"state": {"all"},
	}

	var pulls []pullRequest

	err := g.do(ctx, http.MethodGet, g.repoPath("pulls")+"?"+query.Encode(), nil, &pulls)
	if err != nil {
		return Task{}, err
	}

	for _, pull := range pulls {
		if task, ok := toTask(pull); ok && task.Metadata.Name == name {
			return task, nil
		}
	}

	return Task{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Open implements Store. It commits the change on top of its base commit to
// the task's branch, opens a pull request and labels it. The branch is
// deleted again if the pull request cannot be opened.
func (g *GitHub) Open(ctx context.Context, task Task, change Change) (PullRequest, error) {
	branch := BranchPrefix + task.Metadata.Name

	commit, err := g.commit(ctx, change)
	if err != nil {
		return PullRequest{}, err
	}

	err = g.do(ctx, http.MethodPost, g.repoPath("git/refs"), map[string]string{
		"ref": "refs/heads/" + branch,
		"sha": commit,
	}, nil)
	if err != nil {
		return PullRequest{}, fmt.Errorf("failed to create branch %s: %w", branch, err)
	}

	body, err := description(task, change)
	if err != nil {
		return PullRequest{}, err
	}

	var created pullRequest

	err = g.do(ctx, http.MethodPost, g.repoPath("pulls"), map[string]string{
		"title": change.Title,
		"head":  branch,
		"base":  g.base,
		"body":  body,
	}, &created)
	if err != nil {
		g.deleteBranch(ctx, branch)

		// Opening the pull request is what Open does, which its callers
		// already name, and the error names the request that failed.
		return PullRequest{}, err
	}

	err = g.do(ctx, http.MethodPost, g.repoPath("issues", strconv.Itoa(created.Number), "labels"), map[string][]string{
		"labels": {Label},
	}, nil)
	if err != nil {
		return PullRequest{}, fmt.Errorf("failed to label pull request %s: %w", created.HTMLURL, err)
	}

	return PullRequest{
		Number: created.Number,
		Url:    created.HTMLURL,
		Title:  created.Title,
		Branch: branch,
		State:  PullRequestStateOpen,
	}, nil
}

// commit creates a commit with the change on top of its base and returns
// its hash.
func (g *GitHub) commit(ctx context.Context, change Change) (string, error) {
	var base struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}

	err := g.do(ctx, http.MethodGet, g.repoPath("git/commits", change.Base), nil, &base)
	if err != nil {
		return "", fmt.Errorf("failed to read base commit %s: %w", change.Base, err)
	}

	type entry struct {
		Path    string `json:"path"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Content string `json:"content"`
	}

	entries := make([]entry, 0, len(change.Files))
	for path, content := range change.Files {
		entries = append(entries, entry{Path: path, Mode: regularFile, Type: "blob", Content: string(content)})
	}

	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.Path, b.Path) })

	var tree struct {
		SHA string `json:"sha"`
	}

	err = g.do(ctx, http.MethodPost, g.repoPath("git/trees"), map[string]any{
		"base_tree": base.Tree.SHA,
		"tree":      entries,
	}, &tree)
	if err != nil {
		return "", fmt.Errorf("failed to create tree: %w", err)
	}

	var commit struct {
		SHA string `json:"sha"`
	}

	err = g.do(ctx, http.MethodPost, g.repoPath("git/commits"), map[string]any{
		"message": change.Title,
		"tree":    tree.SHA,
		"parents": []string{change.Base},
	}, &commit)
	if err != nil {
		return "", fmt.Errorf("failed to create commit: %w", err)
	}

	return commit.SHA, nil
}

// deleteBranch deletes a branch on a best-effort basis.
func (g *GitHub) deleteBranch(ctx context.Context, branch string) {
	_ = g.do(ctx, http.MethodDelete, g.repoPath("git/refs/heads/"+branch), nil, nil)
}

// description appends the marker of the task to the change's description.
func description(task Task, change Change) (string, error) {
	data, err := json.Marshal(marker{ID: task.Metadata.Name, Type: task.Spec.Type, Target: task.Spec.Target})
	if err != nil {
		return "", fmt.Errorf("failed to encode task marker: %w", err)
	}

	return strings.TrimSpace(change.Description) + "\n\n<!-- up:task " + string(data) + " -->\n", nil
}

// toTask reads the task of a pull request from its marker. Pull requests
// without a marker are not tasks.
func toTask(pull pullRequest) (Task, bool) {
	match := markerPattern.FindStringSubmatch(pull.Body)
	if match == nil {
		return Task{}, false
	}

	var mark marker

	err := json.Unmarshal([]byte(match[1]), &mark)
	if err != nil || !validID(mark.ID) {
		return Task{}, false
	}

	status := TaskStatus{
		Phase:     TaskPhaseRunning,
		CreatedAt: pull.CreatedAt,
		UpdatedAt: pull.UpdatedAt,
		PullRequest: &PullRequest{
			Number: pull.Number,
			Url:    pull.HTMLURL,
			Title:  pull.Title,
			Branch: BranchPrefix + mark.ID,
			State:  PullRequestStateOpen,
		},
	}

	switch {
	case pull.MergedAt != nil:
		status.Phase, status.PullRequest.State = TaskPhaseCompleted, PullRequestStateMerged
	case pull.State == "closed":
		status.Phase, status.PullRequest.State = TaskPhaseFailed, PullRequestStateClosed
		status.Message = "The pull request was closed without merging."
	}

	return newTask(mark.ID, TaskSpec{Type: mark.Type, Target: mark.Target}, status), true
}

// repoPath returns the API path of a resource of the repository.
func (g *GitHub) repoPath(elem ...string) string {
	return "/repos/" + url.PathEscape(g.owner) + "/" + url.PathEscape(g.repo) + "/" + strings.Join(elem, "/")
}

// do sends a request to the GitHub API, encoding payload as JSON and decoding
// the response into out, unless they are nil.
func (g *GitHub) do(ctx context.Context, method, path string, payload, out any) error {
	req, err := g.newRequest(ctx, method, path, payload)
	if err != nil {
		return err
	}

	resp, err := g.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var problem struct {
			Message string `json:"message"`
		}

		_ = json.NewDecoder(io.LimitReader(resp.Body, errorBodyLimit)).Decode(&problem)
		endpoint, _, _ := strings.Cut(path, "?")

		return fmt.Errorf("%w: %s %s: %s: %s", ErrGitHub, method, endpoint, resp.Status, problem.Message)
	}

	if out == nil {
		return nil
	}

	err = json.NewDecoder(resp.Body).Decode(out)
	if err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	return nil
}

// newRequest creates an authenticated request to the GitHub API with payload
// as its JSON body, unless it is nil.
func (g *GitHub) newRequest(ctx context.Context, method, path string, payload any) (*http.Request, error) {
	token, err := g.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get GitHub token: %w", err)
	}

	var body io.Reader

	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("failed to encode request: %w", err)
		}

		body = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, g.apiURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Github-Api-Version", "2022-11-28")

	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	return req, nil
}
