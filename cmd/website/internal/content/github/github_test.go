package github_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/github"
)

const (
	repoPath   = "/repos/octocat/website"
	branch     = "website/content/posts/hello"
	baseSHA    = "base-sha"
	branchSHA  = "branch-sha"
	commitSHA  = "commit-sha"
	treeSHA    = "tree-sha"
	pullNumber = 7
	pullURL    = "https://github.com/octocat/website/pull/7"
	keySHA     = "sha"
)

type staticToken struct{}

func (staticToken) Token(context.Context) (string, error) { return "token", nil }

// fakeGitHub fakes the endpoints of the GitHub API that the store uses.
type fakeGitHub struct {
	// pulls are the open pull requests.
	pulls []map[string]any
	// branchExists makes creating the branch fail.
	branchExists bool

	mu       sync.Mutex
	requests []string
	tree     map[string]any
	commit   map[string]any
	refPatch map[string]any
	opened   bool
}

func (f *fakeGitHub) handler(t *testing.T) http.Handler {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+repoPath+"/pulls", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(t, writer, http.StatusOK, f.pulls)
	})
	mux.HandleFunc("GET "+repoPath+"/git/ref/heads/main", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(t, writer, http.StatusOK, map[string]any{"object": map[string]string{keySHA: baseSHA}})
	})
	mux.HandleFunc("GET "+repoPath+"/git/ref/heads/"+branch, func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(t, writer, http.StatusOK, map[string]any{"object": map[string]string{keySHA: branchSHA}})
	})
	mux.HandleFunc("GET "+repoPath+"/git/commits/{sha}", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(t, writer, http.StatusOK, map[string]any{"tree": map[string]string{keySHA: "parent-tree"}})
	})
	mux.HandleFunc("POST "+repoPath+"/git/trees", func(writer http.ResponseWriter, req *http.Request) {
		f.tree = readJSON(t, req)
		writeJSON(t, writer, http.StatusCreated, map[string]string{keySHA: treeSHA})
	})
	mux.HandleFunc("POST "+repoPath+"/git/commits", func(writer http.ResponseWriter, req *http.Request) {
		f.commit = readJSON(t, req)
		writeJSON(t, writer, http.StatusCreated, map[string]string{keySHA: commitSHA})
	})
	mux.HandleFunc("POST "+repoPath+"/git/refs", func(writer http.ResponseWriter, _ *http.Request) {
		if f.branchExists {
			writeJSON(t, writer, http.StatusUnprocessableEntity, map[string]string{"message": "Reference already exists"})

			return
		}

		writeJSON(t, writer, http.StatusCreated, map[string]string{})
	})
	mux.HandleFunc("PATCH "+repoPath+"/git/refs/heads/"+branch, func(writer http.ResponseWriter, req *http.Request) {
		f.refPatch = readJSON(t, req)
		writeJSON(t, writer, http.StatusOK, map[string]string{})
	})
	mux.HandleFunc("POST "+repoPath+"/pulls", func(writer http.ResponseWriter, _ *http.Request) {
		f.opened = true

		writeJSON(t, writer, http.StatusCreated, map[string]any{"number": pullNumber, "html_url": pullURL})
	})
	contents := "GET " + repoPath + "/contents/content/posts/hello.md"
	mux.HandleFunc(contents, func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("ref") != branch {
			http.NotFound(writer, req)

			return
		}

		_, _ = writer.Write([]byte("proposed"))
	})

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		f.requests = append(f.requests, req.Method+" "+req.URL.Path)
		mux.ServeHTTP(writer, req)
	})
}

func writeJSON(t *testing.T, writer http.ResponseWriter, status int, value any) {
	t.Helper()

	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)

	err := json.NewEncoder(writer).Encode(value)
	if err != nil {
		t.Errorf("failed to write response: %v", err)
	}
}

func readJSON(t *testing.T, req *http.Request) map[string]any {
	t.Helper()

	var value map[string]any

	data, _ := io.ReadAll(req.Body)

	err := json.Unmarshal(data, &value)
	if err != nil {
		t.Errorf("failed to read request: %v", err)
	}

	return value
}

func openPull(head, repo string) map[string]any {
	return map[string]any{
		"number":   pullNumber,
		"html_url": pullURL,
		"head":     map[string]any{"ref": head, "repo": map[string]string{"full_name": repo}},
	}
}

func newStore(t *testing.T, fake *fakeGitHub) *github.Store {
	t.Helper()

	server := httptest.NewServer(fake.handler(t))
	t.Cleanup(server.Close)

	store, err := github.NewWithTokens(github.Config{
		GitURL: "https://github.com/octocat/website.git",
		Branch: "main",
		Path:   "content",
		APIURL: server.URL,
	}, staticToken{})
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	return store
}

func newChange() content.Change {
	return content.Change{
		Entry:   "posts/hello",
		Message: "chore(website): add post hello",
		Author:  content.Author{Name: "Jane", Email: "jane@example.com"},
		Files:   map[string][]byte{"posts/hello.md": []byte("hello")},
	}
}

// assertOpened checks that a pull request was opened for the change.
func assertOpened(t *testing.T, fake *fakeGitHub, proposal *content.Proposal) {
	t.Helper()

	if !fake.opened {
		t.Fatal("no pull request was opened")
	}

	if proposal == nil || proposal.Number != pullNumber || proposal.URL != pullURL || proposal.Ref != branch {
		t.Fatalf("got proposal %+v", proposal)
	}
}

// assertCommit checks that the change was committed on top of parent as the
// author.
func assertCommit(t *testing.T, fake *fakeGitHub, parent string) {
	t.Helper()

	parents, _ := fake.commit["parents"].([]any)
	if len(parents) != 1 || parents[0] != parent {
		t.Fatalf("got parents %v, want %s", parents, parent)
	}

	author, _ := fake.commit["author"].(map[string]any)
	if author["email"] != "jane@example.com" {
		t.Fatalf("got author %v", author)
	}
}

// treeEntry returns the only entry of the tree that was created.
func treeEntry(t *testing.T, fake *fakeGitHub) map[string]any {
	t.Helper()

	entries, _ := fake.tree["tree"].([]any)
	if len(entries) != 1 {
		t.Fatalf("got tree entries %v, want one", entries)
	}

	entry, _ := entries[0].(map[string]any)

	return entry
}

func TestSaveOpensPullRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		branchExists bool
		wantPatch    map[string]any
	}{
		{name: "new branch"},
		{
			name:         "branch of a closed proposal",
			branchExists: true,
			wantPatch:    map[string]any{keySHA: commitSHA, "force": true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			fake := &fakeGitHub{branchExists: test.branchExists}

			proposal, err := newStore(t, fake).Save(t.Context(), newChange())
			if err != nil {
				t.Fatalf("failed to save: %v", err)
			}

			assertOpened(t, fake, proposal)
			assertCommit(t, fake, baseSHA)

			if entry := treeEntry(t, fake); entry["path"] != "content/posts/hello.md" || entry["content"] != "hello" {
				t.Fatalf("got tree entry %v", entry)
			}

			if test.wantPatch != nil && (fake.refPatch[keySHA] != test.wantPatch[keySHA] || fake.refPatch["force"] != true) {
				t.Fatalf("got branch update %v, want %v", fake.refPatch, test.wantPatch)
			}
		})
	}
}

func TestSaveAddsToOpenProposal(t *testing.T) {
	t.Parallel()

	fake := &fakeGitHub{pulls: []map[string]any{openPull(branch, "octocat/website")}}

	proposal, err := newStore(t, fake).Save(t.Context(), newChange())
	if err != nil {
		t.Fatalf("failed to save: %v", err)
	}

	if proposal == nil || proposal.Number != pullNumber {
		t.Fatalf("got proposal %+v, want the open pull request", proposal)
	}

	if fake.opened {
		t.Fatal("opened another pull request")
	}

	assertCommit(t, fake, branchSHA)

	if fake.refPatch[keySHA] != commitSHA || fake.refPatch["force"] != nil {
		t.Fatalf("got branch update %v, want a fast-forward", fake.refPatch)
	}
}

func TestSaveDeletesFiles(t *testing.T) {
	t.Parallel()

	fake := &fakeGitHub{}
	deletion := newChange()
	deletion.Files = map[string][]byte{"posts/hello.md": nil}

	_, err := newStore(t, fake).Save(t.Context(), deletion)
	if err != nil {
		t.Fatalf("failed to save: %v", err)
	}

	entry := treeEntry(t, fake)

	if sha, ok := entry[keySHA]; !ok || sha != nil {
		t.Fatalf("got tree entry %v, want a null SHA", entry)
	}

	if _, ok := entry["content"]; ok {
		t.Fatalf("got tree entry %v, want no content", entry)
	}
}

func TestSaveRejectsInvalidEntries(t *testing.T) {
	t.Parallel()

	for _, entry := range []string{"", "../main", "posts//x", "Posts/x", "posts/x/"} {
		invalid := newChange()
		invalid.Entry = entry

		_, err := newStore(t, &fakeGitHub{}).Save(t.Context(), invalid)
		if err == nil {
			t.Errorf("saved entry %q", entry)
		}
	}
}

func TestProposals(t *testing.T) {
	t.Parallel()

	fake := &fakeGitHub{pulls: []map[string]any{
		openPull(branch, "octocat/website"),
		openPull("website/content/posts/fork", "mallory/website"),
		openPull("feature/other", "octocat/website"),
	}}

	proposals, err := newStore(t, fake).Proposals(t.Context())
	if err != nil {
		t.Fatalf("failed to list proposals: %v", err)
	}

	if len(proposals) != 1 || proposals[0].Entry != "posts/hello" || proposals[0].Ref != branch {
		t.Fatalf("got proposals %+v, want only the entry of the repository", proposals)
	}
}

func TestReadProposal(t *testing.T) {
	t.Parallel()

	store := newStore(t, &fakeGitHub{})

	data, err := store.ReadProposal(t.Context(), content.Proposal{Ref: branch}, "posts/hello.md")
	if err != nil || string(data) != "proposed" {
		t.Fatalf("got %q and error %v, want the proposed file", data, err)
	}

	_, err = store.ReadProposal(t.Context(), content.Proposal{Ref: "website/content/posts/other"}, "posts/hello.md")
	if !errors.Is(err, content.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, content.ErrNotFound)
	}
}

func TestReadOnlyWithoutApp(t *testing.T) {
	t.Parallel()

	store, err := github.New(github.Config{GitURL: "https://github.com/octocat/website.git"},
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	if store.Writable() {
		t.Fatal("store without GitHub App is writable")
	}

	_, err = store.Save(t.Context(), newChange())
	if !errors.Is(err, content.ErrReadOnly) {
		t.Fatalf("got error %v, want %v", err, content.ErrReadOnly)
	}

	proposals, err := store.Proposals(t.Context())
	if err != nil || proposals != nil {
		t.Fatalf("got proposals %v and error %v, want none", proposals, err)
	}
}

func TestNewRejectsInvalidRepository(t *testing.T) {
	t.Parallel()

	for _, gitURL := range []string{"", "not a url", "https://github.com/octocat", "https://github.com/a/b/c"} {
		_, err := github.New(github.Config{GitURL: gitURL}, slog.New(slog.DiscardHandler))
		if err == nil {
			t.Errorf("created store for %q", gitURL)
		}
	}
}
