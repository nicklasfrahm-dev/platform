package web_test

import (
	"encoding/xml"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content/dir"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/web"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
)

const (
	publishedSlug  = "published-post"
	publishedTitle = "Published post"
	draftSlug      = "secret-draft"
	draftTitle     = "Secret draft"
	adminPostsPath = "/admin/posts/"
	bodyField      = "body"
)

// files are the content of the website in the tests.
//
//nolint:gochecknoglobals // Fixtures.
var files = map[string]string{
	content.HomeFile: "---\nname: Jane Doe\nrole: Engineer\nskills: [Go]\n---\nHello there.\n",
	content.LinksFile: "profiles:\n  - name: GitHub\n    url: https://github.com/octocat\n    icon: github\n" +
		"references:\n  - title: Twelve-Factor App\n    url: https://12factor.net/\n",
	content.PostFile(publishedSlug): "---\ntitle: Published post\ndate: 2026-12-01\ntags: [go]\n---\n\n" +
		"## Section\n\nText.\n",
	content.PostFile(draftSlug): "---\ntitle: Secret draft\ndate: 2026-12-02\ndraft: true\n---\n\nNot yet.\n",
}

// newServer serves the website and the editor, signed in as an editor, from
// a temporary directory, which is returned.
func newServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()

	root := t.TempDir()

	for name, data := range files {
		path := filepath.Join(root, filepath.FromSlash(name))

		err := os.MkdirAll(filepath.Dir(path), 0o750)
		if err == nil {
			err = os.WriteFile(path, []byte(data), 0o600)
		}

		if err != nil {
			t.Fatalf("failed to write %s: %v", name, err)
		}
	}

	store, err := dir.New(root)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	logger := slog.New(slog.DiscardHandler)

	server, err := web.New(content.NewService(store, logger), "https://example.com", logger)
	if err != nil {
		t.Fatalf("failed to create server: %v", err)
	}

	mux := http.NewServeMux()

	err = server.Register(mux)
	if err != nil {
		t.Fatalf("failed to register routes: %v", err)
	}

	mux.Handle(web.AdminPath, server.AdminAs(auth.Identity{Name: "Jane Doe", Email: "jane@example.com"}))

	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)

	return httpServer, root
}

// client does not follow redirects, so that tests can check them.
//
//nolint:gochecknoglobals // A shared client without state.
var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

type response struct {
	status int
	header http.Header
	body   string
}

func do(t *testing.T, req *http.Request) response {
	t.Helper()

	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("failed to send request: %v", err)
	}

	defer func() { _ = res.Body.Close() }()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("failed to read response: %v", err)
	}

	return response{status: res.StatusCode, header: res.Header, body: string(body)}
}

func get(t *testing.T, target string) response {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("failed to create request: %v", err)
	}

	return do(t, req)
}

func post(t *testing.T, target string, form url.Values) response {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("failed to create request: %v", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return do(t, req)
}

// publicPageTest is a request to a public page and what it must answer.
type publicPageTest struct {
	name       string
	path       string
	status     int
	contains   []string
	notContain []string
}

func publicPageTests() []publicPageTest {
	return []publicPageTest{
		{
			name:       "landing page",
			path:       "/",
			status:     http.StatusOK,
			contains:   []string{"Jane Doe", "Engineer", "Hello there.", "#go", "Twelve-Factor App", publishedTitle},
			notContain: []string{draftTitle, "/admin"},
		},
		{
			name:       "blog",
			path:       "/blog/",
			status:     http.StatusOK,
			contains:   []string{publishedTitle, `href="/blog/tags/go"`},
			notContain: []string{draftTitle, "/admin"},
		},
		{name: "blog without slash", path: "/blog", status: http.StatusMovedPermanently},
		{name: "tag", path: "/blog/tags/go", status: http.StatusOK, contains: []string{publishedTitle}},
		{name: "unknown tag", path: "/blog/tags/rust", status: http.StatusNotFound},
		{
			name:     "post",
			path:     "/blog/" + publishedSlug,
			status:   http.StatusOK,
			contains: []string{"<h1 class=\"article-title\">Published post</h1>", `<h2 id="section">Section</h2>`},
		},
		{name: "draft", path: "/blog/" + draftSlug, status: http.StatusNotFound},
		{name: "missing page", path: "/nope", status: http.StatusNotFound, contains: []string{"take me home"}},
		{name: "favicon", path: "/favicon.ico", status: http.StatusMovedPermanently},
		{name: "readiness", path: "/readyz", status: http.StatusOK},
	}
}

func TestPublicPages(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t)

	tests := publicPageTests()

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			res := get(t, server.URL+test.path)
			if res.status != test.status {
				t.Fatalf("got status %d, want %d", res.status, test.status)
			}

			for _, want := range test.contains {
				if !strings.Contains(res.body, want) {
					t.Errorf("body does not contain %q", want)
				}
			}

			for _, unwanted := range test.notContain {
				if strings.Contains(res.body, unwanted) {
					t.Errorf("body contains %q", unwanted)
				}
			}
		})
	}
}

func TestFeed(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t)

	res := get(t, server.URL+"/feed.xml")
	if res.status != http.StatusOK || !strings.HasPrefix(res.header.Get("Content-Type"), "application/atom+xml") {
		t.Fatalf("got status %d and type %q", res.status, res.header.Get("Content-Type"))
	}

	var feed struct {
		Entries []struct {
			Title string `xml:"title"`
			ID    string `xml:"id"`
		} `xml:"entry"`
	}

	err := xml.Unmarshal([]byte(res.body), &feed)
	if err != nil {
		t.Fatalf("failed to parse feed: %v", err)
	}

	if len(feed.Entries) != 1 || feed.Entries[0].ID != "https://example.com/blog/"+publishedSlug {
		t.Fatalf("got entries %+v, want only the published post", feed.Entries)
	}
}

func TestStaticFilesAreRevalidated(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t)

	for _, path := range []string{"/static/website.css", "/static/highlight.css"} {
		res := get(t, server.URL+path)
		if res.status != http.StatusOK || res.header.Get("ETag") == "" {
			t.Fatalf("%s: got status %d and ETag %q", path, res.status, res.header.Get("ETag"))
		}

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatalf("failed to create request: %v", err)
		}

		req.Header.Set("If-None-Match", res.header.Get("ETag"))

		if again := do(t, req); again.status != http.StatusNotModified {
			t.Fatalf("%s: got status %d, want %d", path, again.status, http.StatusNotModified)
		}
	}

	vendored := get(t, server.URL+"/static/vendor/htmx-2.0.4.min.js")
	if !strings.Contains(vendored.header.Get("Cache-Control"), "immutable") {
		t.Fatalf("got Cache-Control %q for a vendored file", vendored.header.Get("Cache-Control"))
	}
}

func TestEditorPages(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t)

	tests := []struct {
		path     string
		status   int
		contains string
	}{
		{path: "/admin/", status: http.StatusOK, contains: "Overview"},
		{path: adminPostsPath, status: http.StatusOK, contains: draftTitle},
		{path: "/admin/posts/new", status: http.StatusOK, contains: "New post"},
		{path: adminPostsPath + draftSlug, status: http.StatusOK, contains: "Not yet."},
		{path: "/admin/posts/missing", status: http.StatusNotFound},
		{path: "/admin/home", status: http.StatusOK, contains: "Hello there."},
		{path: "/admin/links", status: http.StatusOK, contains: "Twelve-Factor App"},
		{path: "/admin/signin", status: http.StatusFound},
		{path: "/admin/nope", status: http.StatusNotFound},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			t.Parallel()

			res := get(t, server.URL+test.path)
			if res.status != test.status || !strings.Contains(res.body, test.contains) {
				t.Fatalf("got status %d, want %d with %q", res.status, test.status, test.contains)
			}
		})
	}
}

func postForm(title, slug string) url.Values {
	return url.Values{
		"title":       {title},
		"slug":        {slug},
		"date":        {"2026-12-15"},
		"tags":        {"Go, go, htmx"},
		"description": {"A new post."},
		bodyField:     {"Hello, **world**!"},
	}
}

func TestEditorCreatesPost(t *testing.T) {
	t.Parallel()

	server, root := newServer(t)

	res := post(t, server.URL+adminPostsPath, postForm("New post", "new-post"))
	if res.status != http.StatusSeeOther || res.header.Get("Location") != "/admin/posts/new-post?done=saved" {
		t.Fatalf("got status %d and location %q", res.status, res.header.Get("Location"))
	}

	data, err := fs.ReadFile(os.DirFS(root), "posts/new-post.md")
	if err != nil {
		t.Fatalf("failed to read post: %v", err)
	}

	want := "---\ntitle: New post\ndate: 2026-12-15\ndescription: A new post.\ntags:\n  - go\n  - htmx\n---\n\n" +
		"Hello, **world**!\n"
	if string(data) != want {
		t.Fatalf("got\n%s\nwant\n%s", data, want)
	}

	if page := get(t, server.URL+"/blog/new-post"); page.status != http.StatusOK {
		t.Fatalf("got status %d for the new post", page.status)
	}
}

func TestEditorRejectsInvalidPosts(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t)

	tests := []struct {
		name   string
		target string
		form   url.Values
	}{
		{name: "existing slug", target: "/admin/posts/", form: postForm("Again", publishedSlug)},
		{name: "invalid slug", target: "/admin/posts/", form: postForm("Bad", "Bad Slug")},
		{name: "missing title", target: adminPostsPath + publishedSlug, form: postForm("", publishedSlug)},
		{name: "invalid date", target: adminPostsPath + publishedSlug, form: url.Values{"title": {"T"}, "date": {"x"}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			res := post(t, server.URL+test.target, test.form)
			if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.body, `role="alert"`) {
				t.Fatalf("got status %d, want %d with an alert", res.status, http.StatusUnprocessableEntity)
			}
		})
	}
}

func TestEditorUpdatesAndDeletesPost(t *testing.T) {
	t.Parallel()

	server, root := newServer(t)
	file := filepath.Join(root, "posts", draftSlug+".md")

	form := postForm("Secret draft, published", "ignored")
	form.Set("draft", "")

	res := post(t, server.URL+adminPostsPath+draftSlug, form)
	if res.status != http.StatusSeeOther {
		t.Fatalf("got status %d, want %d", res.status, http.StatusSeeOther)
	}

	if page := get(t, server.URL+"/blog/"+draftSlug); page.status != http.StatusOK {
		t.Fatalf("got status %d for the published draft", page.status)
	}

	res = post(t, server.URL+adminPostsPath+draftSlug+"/delete", nil)
	if res.status != http.StatusSeeOther || res.header.Get("Location") != "/admin/posts/?done=deleted" {
		t.Fatalf("got status %d and location %q", res.status, res.header.Get("Location"))
	}

	_, err := os.Stat(file)
	if !os.IsNotExist(err) {
		t.Fatalf("got error %v, want the post deleted", err)
	}
}

func TestEditorSavesHomeAndLinks(t *testing.T) {
	t.Parallel()

	server, root := newServer(t)

	res := post(t, server.URL+"/admin/home", url.Values{"name": {"John Doe"}, "skills": {"Go, Rust"}, bodyField: {"Hi."}})
	if res.status != http.StatusSeeOther {
		t.Fatalf("got status %d for the home page", res.status)
	}

	if page := get(t, server.URL+"/"); !strings.Contains(page.body, "John Doe") || !strings.Contains(page.body, "#rust") {
		t.Fatal("landing page does not show the new home page")
	}

	res = post(t, server.URL+"/admin/home", url.Values{"name": {""}})
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("got status %d for a home page without a name", res.status)
	}

	res = post(t, server.URL+"/admin/links", url.Values{"yaml": {"references:\n  - title: Bad\n    url: javascript:x\n"}})
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("got status %d for invalid links", res.status)
	}

	links := "# Comments are kept.\nreferences:\n  - title: Go\n    url: https://go.dev/\n"

	res = post(t, server.URL+"/admin/links", url.Values{"yaml": {links}})
	if res.status != http.StatusSeeOther {
		t.Fatalf("got status %d for valid links", res.status)
	}

	data, err := fs.ReadFile(os.DirFS(root), content.LinksFile)
	if err != nil || string(data) != links {
		t.Fatalf("got %q and error %v, want the links as entered", data, err)
	}
}

func TestEditorPreview(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t)

	res := post(t, server.URL+"/admin/preview", url.Values{bodyField: {"# Hi\n\n<script>alert(1)</script>"}})
	if res.status != http.StatusOK || !strings.Contains(res.body, `<h1 id="hi">Hi</h1>`) {
		t.Fatalf("got status %d and body %q", res.status, res.body)
	}

	if strings.Contains(res.body, "<script>") {
		t.Fatal("preview contains raw HTML")
	}
}
