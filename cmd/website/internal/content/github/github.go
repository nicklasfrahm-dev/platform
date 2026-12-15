// Package github provides a content store in a GitHub repository, like the
// GitHub backend of Decap CMS with its editorial workflow. The published
// content is read from a branch, which is cloned into memory and revalidated
// periodically. Changes are proposed as pull requests, one per entry, which
// publish the change once they are merged. This respects branch protection,
// and reviews happen where the rest of the repository is reviewed.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// Name is the name of the driver.
	Name = "github"
	// BranchPrefix is the prefix of the branches of proposals, which is
	// followed by the entry, such as website/content/posts/hello-world.
	BranchPrefix = "website/content/"

	// requestTimeout bounds a single request to the GitHub API.
	requestTimeout = 30 * time.Second
	// regularFile is the Git mode of a regular file.
	regularFile = "100644"
	// errorBodyLimit bounds how much of an error response is read.
	errorBodyLimit = 4096
	// maxFileSize bounds the files read from proposals.
	maxFileSize = 4 << 20
	// listLimit is the number of open pull requests that are listed.
	listLimit = 100
	// keySHA is the field of the GitHub API holding a hash.
	keySHA = "sha"
)

var (
	errInvalidRepository = errors.New("invalid GitHub repository URL")
	errInvalidEntry      = errors.New("invalid entry")
	errGitHub            = errors.New("GitHub API request failed")

	entryPattern = regexp.MustCompile(`^[a-z0-9]+(?:[/-][a-z0-9]+)*$`)
)

// tokenSource provides tokens for the GitHub API.
type tokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Store reads the content from a GitHub repository and proposes changes as
// pull requests.
type Store struct {
	cfg    Config
	owner  string
	repo   string
	git    *configuration.Service
	tokens tokenSource
	client *http.Client
	// mu serializes saves, which move the branches of proposals.
	mu sync.Mutex
}

// Factory creates a store from the WEBSITE_GIT_* and WEBSITE_GITHUB_*
// variables.
//
//nolint:ireturn // Stores are pluggable.
func Factory(getenv func(string) string, logger *slog.Logger) (content.Store, error) {
	cfg, err := loadConfig(getenv)
	if err != nil {
		return nil, err
	}

	return New(cfg, logger)
}

// New creates a store. Without a GitHub App, it is read-only.
func New(cfg Config, logger *slog.Logger) (*Store, error) {
	owner, repo, err := parseRepository(cfg.GitURL)
	if err != nil {
		return nil, err
	}

	// Before the first fetch, as the HTTP client of Git is process-wide.
	configuration.TraceGitRequests()

	var auth configuration.Authenticator = configuration.Anonymous{}

	store := &Store{
		cfg:    cfg,
		owner:  owner,
		repo:   repo,
		client: telemetry.NewHTTPClient(requestTimeout),
	}

	if cfg.App != nil {
		auth, store.tokens = cfg.App, cfg.App
	}

	store.git = configuration.NewService(configuration.NewGitRepository(cfg.GitURL, cfg.Branch, auth), logger, cfg.MaxAge)

	return store, nil
}

// Name implements content.Store.
func (s *Store) Name() string {
	return Name
}

// Ready implements content.Store. The content is ready once the repository
// was fetched.
func (s *Store) Ready() bool {
	return s.git.Ready()
}

// Writable implements content.Store. Changes need a GitHub App.
func (s *Store) Writable() bool {
	return s.tokens != nil
}

// Warm fetches the repository, so that the first request is fast and the
// store becomes ready.
func (s *Store) Warm(ctx context.Context) error {
	err := s.git.Warm(ctx)
	if err != nil {
		return fmt.Errorf("failed to fetch content: %w", err)
	}

	return nil
}

// Snapshot implements content.Store. The revision is the commit.
func (s *Store) Snapshot(ctx context.Context) (content.Snapshot, error) {
	snapshot, err := s.git.Snapshot(ctx)
	if err != nil {
		return content.Snapshot{}, fmt.Errorf("failed to fetch content: %w", err)
	}

	files, err := fs.Sub(snapshot.FS, s.cfg.Path)
	if err != nil {
		return content.Snapshot{}, fmt.Errorf("invalid content path %q: %w", s.cfg.Path, err)
	}

	return content.Snapshot{FS: files, Revision: snapshot.Revision.Commit}, nil
}

// pullRequest holds the fields of a pull request of the GitHub API.
type pullRequest struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"` //nolint:tagliatelle // Defined by the GitHub API.
	Head    struct {
		Ref  string `json:"ref"`
		Repo *struct {
			FullName string `json:"full_name"` //nolint:tagliatelle // Defined by the GitHub API.
		} `json:"repo"`
	} `json:"head"`
}

// Proposals implements content.Store. The proposals are the open pull
// requests from the branches of entries in the repository itself, not from
// forks. Without a GitHub App, there are none.
func (s *Store) Proposals(ctx context.Context) ([]content.Proposal, error) {
	if s.tokens == nil {
		return nil, nil
	}

	query := url.Values{
		"state":    {"open"},
		"base":     {s.cfg.Branch},
		"per_page": {strconv.Itoa(listLimit)},
	}

	var pulls []pullRequest

	err := s.do(ctx, http.MethodGet, s.repoPath("pulls")+"?"+query.Encode(), nil, &pulls)
	if err != nil {
		return nil, fmt.Errorf("failed to list pull requests: %w", err)
	}

	proposals := make([]content.Proposal, 0, len(pulls))

	for _, pull := range pulls {
		entry, ok := strings.CutPrefix(pull.Head.Ref, BranchPrefix)
		if !ok || pull.Head.Repo == nil || pull.Head.Repo.FullName != s.owner+"/"+s.repo {
			continue
		}

		proposals = append(proposals, content.Proposal{
			Entry:  entry,
			Number: pull.Number,
			URL:    pull.HTMLURL,
			Ref:    pull.Head.Ref,
		})
	}

	return proposals, nil
}

// ReadProposal implements content.Store.
func (s *Store) ReadProposal(ctx context.Context, proposal content.Proposal, name string) ([]byte, error) {
	if s.tokens == nil {
		return nil, content.ErrReadOnly
	}

	query := url.Values{"ref": {proposal.Ref}}
	endpoint := s.repoPath("contents", path.Join(s.cfg.Path, name)) + "?" + query.Encode()

	req, err := s.newRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/vnd.github.raw+json")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s in %s", content.ErrNotFound, name, proposal.Ref)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, apiError(resp, http.MethodGet, endpoint)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFileSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", name, err)
	}

	return data, nil
}

// Save implements content.Store. The change is committed to the branch of
// its entry. If the entry has an open pull request, the commit is added to
// it. Otherwise, the branch is reset to the head of the published branch and
// a pull request is opened.
func (s *Store) Save(ctx context.Context, change content.Change) (*content.Proposal, error) {
	if s.tokens == nil {
		return nil, content.ErrReadOnly
	}

	if !entryPattern.MatchString(change.Entry) {
		return nil, fmt.Errorf("%w: %q", errInvalidEntry, change.Entry)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	branch := BranchPrefix + change.Entry

	proposals, err := s.Proposals(ctx)
	if err != nil {
		return nil, err
	}

	proposal, open := content.ProposalOf(proposals, change.Entry)

	parent, err := s.head(ctx, s.cfg.Branch)
	if open {
		parent, err = s.head(ctx, branch)
	}

	if err != nil {
		return nil, err
	}

	commit, err := s.commit(ctx, parent, change)
	if err != nil {
		return nil, err
	}

	if open {
		err = s.do(ctx, http.MethodPatch, s.repoPath("git/refs/heads", branch), map[string]any{keySHA: commit}, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to update branch %s: %w", branch, err)
		}

		return &proposal, nil
	}

	err = s.resetBranch(ctx, branch, commit)
	if err != nil {
		return nil, err
	}

	return s.open(ctx, change, branch)
}

// head returns the commit that a branch points to.
func (s *Store) head(ctx context.Context, branch string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}

	err := s.do(ctx, http.MethodGet, s.repoPath("git/ref/heads", branch), nil, &ref)
	if err != nil {
		return "", fmt.Errorf("failed to read branch %s: %w", branch, err)
	}

	return ref.Object.SHA, nil
}

// commit creates a commit with the change on top of parent and returns its
// hash. The editor is the author, the GitHub App the committer.
func (s *Store) commit(ctx context.Context, parent string, change content.Change) (string, error) {
	var base struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}

	err := s.do(ctx, http.MethodGet, s.repoPath("git/commits", parent), nil, &base)
	if err != nil {
		return "", fmt.Errorf("failed to read commit %s: %w", parent, err)
	}

	entries := make([]map[string]any, 0, len(change.Files))

	for name, data := range change.Files {
		entry := map[string]any{"path": path.Join(s.cfg.Path, name), "mode": regularFile, "type": "blob"}
		if data == nil {
			// A null SHA deletes the file.
			entry[keySHA] = nil
		} else {
			entry["content"] = string(data)
		}

		entries = append(entries, entry)
	}

	slices.SortFunc(entries, func(a, b map[string]any) int {
		return strings.Compare(a["path"].(string), b["path"].(string)) //nolint:forcetypeassert // Set above.
	})

	var tree struct {
		SHA string `json:"sha"`
	}

	err = s.do(ctx, http.MethodPost, s.repoPath("git/trees"), map[string]any{
		"base_tree": base.Tree.SHA,
		"tree":      entries,
	}, &tree)
	if err != nil {
		return "", fmt.Errorf("failed to create tree: %w", err)
	}

	payload := map[string]any{"message": change.Message, "tree": tree.SHA, "parents": []string{parent}}
	if change.Author.Email != "" {
		name := change.Author.Name
		if name == "" {
			name = change.Author.Email
		}

		payload["author"] = map[string]string{"name": name, "email": change.Author.Email}
	}

	var commit struct {
		SHA string `json:"sha"`
	}

	err = s.do(ctx, http.MethodPost, s.repoPath("git/commits"), payload, &commit)
	if err != nil {
		return "", fmt.Errorf("failed to create commit: %w", err)
	}

	return commit.SHA, nil
}

// resetBranch points branch to commit, creating it if it does not exist. An
// existing branch is left over from a merged or closed proposal, so it is
// overwritten.
func (s *Store) resetBranch(ctx context.Context, branch, commit string) error {
	err := s.do(ctx, http.MethodPost, s.repoPath("git/refs"), map[string]string{
		"ref":  "refs/heads/" + branch,
		keySHA: commit,
	}, nil)

	var status *statusError
	if errors.As(err, &status) && status.code == http.StatusUnprocessableEntity {
		err = s.do(ctx, http.MethodPatch, s.repoPath("git/refs/heads", branch), map[string]any{
			keySHA:  commit,
			"force": true,
		}, nil)
	}

	if err != nil {
		return fmt.Errorf("failed to create branch %s: %w", branch, err)
	}

	return nil
}

// open opens the pull request of a change.
func (s *Store) open(ctx context.Context, change content.Change, branch string) (*content.Proposal, error) {
	editor := change.Author.Name
	if editor == "" {
		editor = "an editor"
	}

	var created pullRequest

	err := s.do(ctx, http.MethodPost, s.repoPath("pulls"), map[string]string{
		"title": change.Message,
		"head":  branch,
		"base":  s.cfg.Branch,
		"body": "Proposed by " + editor + " in the editor of the website. Merging it publishes `" +
			change.Entry + "`; later changes to it are added here.",
	}, &created)
	if err != nil {
		return nil, fmt.Errorf("failed to open pull request: %w", err)
	}

	return &content.Proposal{Entry: change.Entry, Number: created.Number, URL: created.HTMLURL, Ref: branch}, nil
}

// parseRepository returns the owner and name of a repository from its URL,
// such as https://github.com/nicklasfrahm-dev/platform.git.
func parseRepository(repositoryURL string) (string, string, error) {
	parsed, err := url.Parse(repositoryURL)
	if err != nil || parsed.Host == "" {
		return "", "", fmt.Errorf("%w: %q", errInvalidRepository, repositoryURL)
	}

	segments := strings.Split(strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git"), "/")
	if len(segments) != 2 || segments[0] == "" || segments[1] == "" {
		return "", "", fmt.Errorf("%w: %q", errInvalidRepository, repositoryURL)
	}

	return segments[0], segments[1], nil
}

// escapePath escapes every segment of a slash-separated path.
func escapePath(name string) string {
	segments := strings.Split(name, "/")
	for index, segment := range segments {
		segments[index] = url.PathEscape(segment)
	}

	return strings.Join(segments, "/")
}

// repoPath returns the API path of a resource of the repository. Branches
// may contain slashes, so the last element is escaped segment by segment.
func (s *Store) repoPath(elem ...string) string {
	return "/repos/" + url.PathEscape(s.owner) + "/" + url.PathEscape(s.repo) + "/" + escapePath(strings.Join(elem, "/"))
}

// statusError is a response of the GitHub API with an error status.
type statusError struct {
	code    int
	message string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.code, http.StatusText(e.code), e.message)
}

func (e *statusError) Unwrap() error {
	return errGitHub
}

// apiError reads the error of a response.
func apiError(resp *http.Response, method, endpoint string) error {
	var problem struct {
		Message string `json:"message"`
	}

	_ = json.NewDecoder(io.LimitReader(resp.Body, errorBodyLimit)).Decode(&problem)
	endpoint, _, _ = strings.Cut(endpoint, "?")

	return fmt.Errorf("%s %s: %w", method, endpoint, &statusError{code: resp.StatusCode, message: problem.Message})
}

// do sends a request to the GitHub API, encoding payload as JSON and decoding
// the response into out, unless they are nil.
func (s *Store) do(ctx context.Context, method, endpoint string, payload, out any) error {
	req, err := s.newRequest(ctx, method, endpoint, payload)
	if err != nil {
		return err
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send request: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return apiError(resp, method, endpoint)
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
func (s *Store) newRequest(ctx context.Context, method, endpoint string, payload any) (*http.Request, error) {
	token, err := s.tokens.Token(ctx)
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

	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(s.cfg.APIURL, "/")+endpoint, body)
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
