package task

import (
	"bytes"
	"cmp"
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

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// Label marks the pull requests opened by tasks.
	Label = "up-task"
	// LabelCanceled marks the pull requests of canceled tasks, which were
	// closed because the base branch superseded them.
	LabelCanceled = "up-task-canceled"
	// LabelOutdated marks the open pull requests with auto-merge that are
	// behind the base branch and could neither be rebased onto it nor have
	// it merged into them, so that they wait to be updated by hand.
	LabelOutdated = "up-outdated"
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
	// stateOpen and stateClosed are the states of issues and pull requests.
	stateOpen   = "open"
	stateClosed = "closed"
	// keyLabels, keyState, keyBody, keyHead, keySHA and keyPerPage are
	// fields and parameters of the GitHub API.
	keyLabels  = "labels"
	keyState   = "state"
	keyBody    = "body"
	keyHead    = "head"
	keySHA     = "sha"
	keyPerPage = "per_page"
)

var (
	// ErrInvalidRepository is returned if a repository URL does not name a
	// GitHub repository.
	ErrInvalidRepository = errors.New("invalid GitHub repository URL")
	// ErrGitHub is returned if the GitHub API rejects a request.
	ErrGitHub = errors.New("GitHub API request failed")
	// ErrDiverged is returned if the branch of a task holds commits that the
	// task did not make, which a rebase would discard.
	ErrDiverged = errors.New("branch has diverged")
	// ErrNoPullRequest is returned if a task has no pull request to change.
	ErrNoPullRequest = errors.New("task has no pull request")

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
	// graphqlURL is the endpoint of the GraphQL API, which alone rebases
	// pull requests.
	graphqlURL string
	owner      string
	repo       string
	base       string
	tokens     TokenSource
	client     *http.Client
}

// NewGitHub creates a store for the repository at repositoryURL, such as
// https://github.com/nicklasfrahm-dev/platform.git, whose pull requests
// target the base branch.
func NewGitHub(apiURL, repositoryURL, base string, tokens TokenSource) (*GitHub, error) {
	owner, repo, err := parseRepository(repositoryURL)
	if err != nil {
		return nil, err
	}

	apiURL = strings.TrimSuffix(apiURL, "/")

	return &GitHub{
		apiURL:     apiURL,
		graphqlURL: graphqlURL(apiURL),
		owner:      owner,
		repo:       repo,
		base:       base,
		tokens:     tokens,
		client:     telemetry.NewHTTPClient(requestTimeout),
	}, nil
}

// graphqlURL returns the endpoint of the GraphQL API of the REST API at
// apiURL, which is /api/graphql next to /api/v3 on GitHub Enterprise Server.
func graphqlURL(apiURL string) string {
	if server, ok := strings.CutSuffix(apiURL, "/api/v3"); ok {
		return server + "/api/graphql"
	}

	return apiURL + "/graphql"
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
	ID          string       `json:"id"`
	Type        TaskType     `json:"type"`
	Application string       `json:"application,omitempty"`
	Version     string       `json:"version,omitempty"`
	Targets     []TaskTarget `json:"targets,omitempty"`
	// Target is the chart of the markers of earlier releases, which is the
	// application now.
	Target string `json:"target,omitempty"`
}

// legacyTalosRelease is the type of the TalosRelease tasks of earlier
// releases, which the markers of their pull requests still name.
const legacyTalosRelease TaskType = "PatchUpgrade"

// spec returns the spec of the task of the marker.
func (m marker) spec() TaskSpec {
	taskType := m.Type
	if taskType == legacyTalosRelease {
		taskType = TalosRelease
	}

	return TaskSpec{
		Type:        taskType,
		Application: cmp.Or(m.Application, m.Target),
		Version:     m.Version,
		Targets:     m.Targets,
	}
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
	Labels    []label    `json:"labels"`
	// AutoMerge is set if the pull request is merged automatically. GitHub's
	// issue resources do not have it, nor the head.
	AutoMerge *struct{} `json:"auto_merge"` //nolint:tagliatelle // Defined by the GitHub API.
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// checkRun is a check run of a commit, such as a job of a workflow.
type checkRun struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// passingConclusions are the conclusions of check runs that do not keep a
// pull request from being merged.
//
//nolint:gochecknoglobals // A fixed set, like a constant.
var passingConclusions = []string{"success", "neutral", "skipped"}

// checksState sums up the check runs of a commit: failed if any failed,
// pending while any runs and passed otherwise. Without runs, it is unknown.
func checksState(runs []checkRun) PullRequestChecks {
	if len(runs) == 0 {
		return ""
	}

	state := PullRequestChecksPassed

	for _, run := range runs {
		switch {
		case run.Status != "completed":
			state = PullRequestChecksPending
		case !slices.Contains(passingConclusions, run.Conclusion):
			return PullRequestChecksFailed
		}
	}

	return state
}

// label is a label of an issue or pull request.
type label struct {
	Name string `json:"name"`
}

// hasLabel reports whether the pull request is labelled with name.
func (p pullRequest) hasLabel(name string) bool {
	return slices.ContainsFunc(p.Labels, func(l label) bool { return l.Name == name })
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
		keyLabels:   {Label},
		keyState:    {"all"},
		"sort":      {"created"},
		"direction": {"desc"},
		keyPerPage:  {strconv.Itoa(listLimit)},
	}

	var issues []issue

	err := g.do(ctx, http.MethodGet, g.repoPath("issues")+"?"+query.Encode(), nil, &issues)
	if err != nil {
		return nil, err
	}

	open, err := g.openPullRequests(ctx)
	if err != nil {
		return nil, err
	}

	tasks := make([]Task, 0, len(issues))

	for _, item := range issues {
		if item.PullRequest == nil {
			continue
		}

		item.MergedAt = item.PullRequest.MergedAt
		if pull, ok := open[item.Number]; ok {
			item.AutoMerge, item.Head = pull.AutoMerge, pull.Head
		}

		if task, ok := toTask(item.pullRequest); ok {
			tasks = append(tasks, g.withChecks(ctx, task, item.Head.SHA))
		}
	}

	return tasks, nil
}

// Get implements Store. It looks up the pull request of the task's branch.
func (g *GitHub) Get(ctx context.Context, name string) (Task, error) {
	query := url.Values{
		keyHead:  {g.owner + ":" + BranchPrefix + name},
		keyState: {"all"},
	}

	var pulls []pullRequest

	err := g.do(ctx, http.MethodGet, g.repoPath("pulls")+"?"+query.Encode(), nil, &pulls)
	if err != nil {
		return Task{}, err
	}

	for _, pull := range pulls {
		if task, ok := toTask(pull); ok && task.Metadata.Name == name {
			return g.withChecks(ctx, task, pull.Head.SHA), nil
		}
	}

	return Task{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Commit implements Store.
func (g *GitHub) Commit(ctx context.Context, change Change) (string, error) {
	return g.commit(ctx, change)
}

// Branch implements Store. A branch that already exists, such as one created
// before the workflow was interrupted, is forced to commit, as only its task
// commits to it before it has a pull request.
func (g *GitHub) Branch(ctx context.Context, task Task, commit string) error {
	branch := BranchPrefix + task.Metadata.Name

	err := g.do(ctx, http.MethodPost, g.repoPath("git/refs"), map[string]string{
		"ref":  "refs/heads/" + branch,
		keySHA: commit,
	}, nil)
	if statusOf(err) == http.StatusUnprocessableEntity {
		err = g.do(ctx, http.MethodPatch, g.repoPath("git/refs/heads/"+branch), map[string]any{
			keySHA:  commit,
			"force": true,
		}, nil)
	}

	if err != nil {
		return fmt.Errorf("failed to create branch %s: %w", branch, err)
	}

	return nil
}

// OpenPullRequest implements Store. If a pull request of the task's branch
// is already open, such as one opened before the workflow was interrupted,
// it is returned instead.
func (g *GitHub) OpenPullRequest(ctx context.Context, task Task, change Change) (PullRequest, error) {
	branch := BranchPrefix + task.Metadata.Name

	body, err := description(task, change)
	if err != nil {
		return PullRequest{}, err
	}

	var created pullRequest

	err = g.do(ctx, http.MethodPost, g.repoPath("pulls"), map[string]string{
		"title": change.Title,
		keyHead: branch,
		"base":  g.base,
		keyBody: body,
	}, &created)
	if statusOf(err) == http.StatusUnprocessableEntity {
		existing, found, findErr := g.openPullRequest(ctx, branch)
		if findErr != nil {
			return PullRequest{}, errors.Join(err, findErr)
		}

		if found {
			return toPullRequest(existing, branch), nil
		}
	}

	if err != nil {
		// Callers already wrap this as opening the pull request.
		return PullRequest{}, err
	}

	return toPullRequest(created, branch), nil
}

// Label implements Store.
func (g *GitHub) Label(ctx context.Context, pull PullRequest) error {
	err := g.do(ctx, http.MethodPost, g.repoPath("issues", strconv.Itoa(pull.Number), keyLabels), map[string][]string{
		keyLabels: {Label},
	}, nil)
	if err != nil {
		return fmt.Errorf("failed to label pull request %s: %w", pull.Url, err)
	}

	return nil
}

// DeleteBranch implements Store. A branch that does not exist is not an
// error.
func (g *GitHub) DeleteBranch(ctx context.Context, task Task) error {
	branch := BranchPrefix + task.Metadata.Name

	err := g.deleteBranch(ctx, branch)
	if status := statusOf(err); status == http.StatusNotFound || status == http.StatusUnprocessableEntity {
		return nil
	}

	if err != nil {
		return fmt.Errorf("failed to delete branch %s: %w", branch, err)
	}

	return nil
}

// toPullRequest converts an open pull request of a task's branch.
func toPullRequest(pull pullRequest, branch string) PullRequest {
	return PullRequest{
		Number: pull.Number,
		Url:    pull.HTMLURL,
		Title:  pull.Title,
		Branch: branch,
		State:  PullRequestStateOpen,
	}
}

// Rebase implements Store. It replaces the commit of the task's branch with
// the change, which is planned on top of the new head of the base branch,
// and updates the title and description of the pull request. Branches that
// already contain the change's base are left alone, as are branches holding
// more than the task's own commit, such as fixes pushed by hand.
func (g *GitHub) Rebase(ctx context.Context, task Task, change Change) (bool, error) {
	pull := task.Status.PullRequest
	if pull == nil {
		return false, fmt.Errorf("%w: %s", ErrNoPullRequest, task.Metadata.Name)
	}

	var comparison struct {
		AheadBy  int `json:"ahead_by"`  //nolint:tagliatelle // Defined by the GitHub API.
		BehindBy int `json:"behind_by"` //nolint:tagliatelle // Defined by the GitHub API.
	}

	// The branch and the commit only consist of characters that need no
	// escaping, and escaping the slashes of the branch breaks the route.
	err := g.do(ctx, http.MethodGet, g.repoPath("compare", change.Base+"..."+pull.Branch), nil, &comparison)
	if err != nil {
		return false, fmt.Errorf("failed to compare %s with %s: %w", pull.Branch, change.Base, err)
	}

	if comparison.AheadBy != 1 {
		return false, fmt.Errorf("%w: %s is %d commits ahead of %s instead of 1",
			ErrDiverged, pull.Branch, comparison.AheadBy, change.Base)
	}

	if comparison.BehindBy == 0 {
		return false, nil
	}

	commit, err := g.commit(ctx, change)
	if err != nil {
		return false, err
	}

	err = g.do(ctx, http.MethodPatch, g.repoPath("git/refs/heads/"+pull.Branch), map[string]any{
		keySHA:  commit,
		"force": true,
	}, nil)
	if err != nil {
		return false, fmt.Errorf("failed to update branch %s: %w", pull.Branch, err)
	}

	body, err := description(task, change)
	if err != nil {
		return false, err
	}

	err = g.do(ctx, http.MethodPatch, g.repoPath("pulls", strconv.Itoa(pull.Number)), map[string]string{
		"title": change.Title,
		keyBody: body,
	}, nil)
	if err != nil {
		return false, fmt.Errorf("failed to update pull request %s: %w", pull.Url, err)
	}

	return true, nil
}

// Cancel implements Store. It labels the task's pull request with
// LabelCanceled before it closes it, so that the webhook of the closing
// already sees the label, explains why in a comment and deletes the branch,
// which GitHub can restore.
func (g *GitHub) Cancel(ctx context.Context, task Task, reason string) error {
	pull := task.Status.PullRequest
	if pull == nil {
		return fmt.Errorf("%w: %s", ErrNoPullRequest, task.Metadata.Name)
	}

	number := strconv.Itoa(pull.Number)

	err := g.do(ctx, http.MethodPost, g.repoPath("issues", number, keyLabels), map[string][]string{
		keyLabels: {LabelCanceled},
	}, nil)
	if err != nil {
		return fmt.Errorf("failed to label pull request %s: %w", pull.Url, err)
	}

	err = g.do(ctx, http.MethodPost, g.repoPath("issues", number, "comments"), map[string]string{
		keyBody: reason,
	}, nil)
	if err != nil {
		return fmt.Errorf("failed to comment on pull request %s: %w", pull.Url, err)
	}

	err = g.do(ctx, http.MethodPatch, g.repoPath("pulls", number), map[string]string{keyState: stateClosed}, nil)
	if err != nil {
		return fmt.Errorf("failed to close pull request %s: %w", pull.Url, err)
	}

	// GitHub can restore the branch, so failing to delete it is ignored.
	_ = g.deleteBranch(ctx, pull.Branch)

	return nil
}

// openPullRequests returns the most recent open pull requests by their
// number, which tell whether they are merged automatically and their head,
// unlike GitHub's issue resources.
func (g *GitHub) openPullRequests(ctx context.Context) (map[int]pullRequest, error) {
	query := url.Values{
		keyState:    {stateOpen},
		"sort":      {"created"},
		"direction": {"desc"},
		keyPerPage:  {strconv.Itoa(listLimit)},
	}

	var pulls []pullRequest

	err := g.do(ctx, http.MethodGet, g.repoPath("pulls")+"?"+query.Encode(), nil, &pulls)
	if err != nil {
		return nil, fmt.Errorf("failed to list open pull requests: %w", err)
	}

	open := make(map[int]pullRequest, len(pulls))
	for _, pull := range pulls {
		open[pull.Number] = pull
	}

	return open, nil
}

// withChecks records the state of the check runs of the head of a task's
// open pull request. It stays unknown if they cannot be read, such as
// without the Checks permission of the GitHub App, as the task is shown
// without it.
func (g *GitHub) withChecks(ctx context.Context, task Task, head string) Task {
	pull := task.Status.PullRequest
	if pull == nil || pull.State != PullRequestStateOpen || head == "" {
		return task
	}

	var runs struct {
		CheckRuns []checkRun `json:"check_runs"` //nolint:tagliatelle // Defined by the GitHub API.
	}

	err := g.do(ctx, http.MethodGet, g.repoPath("commits", head, "check-runs")+"?per_page="+
		strconv.Itoa(listLimit), nil, &runs)
	if err == nil {
		pull.Checks = checksState(runs.CheckRuns)
	}

	return task
}

// openPullRequest returns the open pull request of a branch, if any.
func (g *GitHub) openPullRequest(ctx context.Context, branch string) (pullRequest, bool, error) {
	query := url.Values{
		keyHead:  {g.owner + ":" + branch},
		keyState: {stateOpen},
	}

	var pulls []pullRequest

	err := g.do(ctx, http.MethodGet, g.repoPath("pulls")+"?"+query.Encode(), nil, &pulls)
	if err != nil {
		return pullRequest{}, false, fmt.Errorf("failed to find pull request of %s: %w", branch, err)
	}

	if len(pulls) == 0 {
		return pullRequest{}, false, nil
	}

	return pulls[0], true, nil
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

// deleteBranch deletes a branch.
func (g *GitHub) deleteBranch(ctx context.Context, branch string) error {
	return g.do(ctx, http.MethodDelete, g.repoPath("git/refs/heads/"+branch), nil, nil)
}

// description appends the marker of the task to the change's description.
func description(task Task, change Change) (string, error) {
	data, err := json.Marshal(marker{
		ID:          task.Metadata.Name,
		Type:        task.Spec.Type,
		Application: task.Spec.Application,
		Version:     task.Spec.Version,
		Targets:     task.Spec.Targets,
	})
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
			Number:    pull.Number,
			Url:       pull.HTMLURL,
			Title:     pull.Title,
			Branch:    BranchPrefix + mark.ID,
			State:     PullRequestStateOpen,
			AutoMerge: pull.AutoMerge != nil,
		},
	}

	switch {
	case pull.MergedAt != nil:
		status.Phase, status.PullRequest.State = TaskPhaseCompleted, PullRequestStateMerged
	case pull.State == stateClosed && pull.hasLabel(LabelCanceled):
		status.Phase, status.PullRequest.State = TaskPhaseCanceled, PullRequestStateClosed
		status.Message = canceledMessage
	case pull.State == stateClosed:
		status.Phase, status.PullRequest.State = TaskPhaseFailed, PullRequestStateClosed
		status.Message = "The pull request was closed without merging."
	}

	return newTask(mark.ID, mark.spec(), status), true
}

// repoPath returns the API path of a resource of the repository.
func (g *GitHub) repoPath(elem ...string) string {
	return "/repos/" + url.PathEscape(g.owner) + "/" + url.PathEscape(g.repo) + "/" + strings.Join(elem, "/")
}

// do sends a request to the GitHub API, encoding payload as JSON and decoding
// the response into out, unless they are nil.
func (g *GitHub) do(ctx context.Context, method, path string, payload, out any) error {
	return g.send(ctx, method, g.apiURL+path, payload, out)
}

// send sends a request to an endpoint of the GitHub API, like do.
func (g *GitHub) send(ctx context.Context, method, endpointURL string, payload, out any) error {
	req, err := g.newRequest(ctx, method, endpointURL, payload)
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

		return &apiError{
			status:  resp.StatusCode,
			message: fmt.Sprintf("%s: %s %s: %s: %s", ErrGitHub, method, req.URL.Path, resp.Status, problem.Message),
		}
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

// apiError is an error response of the GitHub API. It matches ErrGitHub.
type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string {
	return e.message
}

func (e *apiError) Is(target error) bool {
	return target == ErrGitHub
}

// statusOf returns the status code of an error response of the GitHub API,
// or 0 for other errors.
func statusOf(err error) int {
	if apiErr, ok := errors.AsType[*apiError](err); ok {
		return apiErr.status
	}

	return 0
}

// newRequest creates an authenticated request to an endpoint of the GitHub
// API with payload as its JSON body, unless it is nil.
func (g *GitHub) newRequest(ctx context.Context, method, endpointURL string, payload any) (*http.Request, error) {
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

	req, err := http.NewRequestWithContext(ctx, method, endpointURL, body)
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
