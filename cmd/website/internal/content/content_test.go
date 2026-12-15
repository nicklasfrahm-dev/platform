package content_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
)

const (
	helloSlug = "hello-world"
	draftSlug = "draft"
	emptySlug = "empty"
	postSlug  = "post"
)

const validPost = `---
title: Hello, World!
date: 2026-12-15
description: The first post.
tags: [go, htmx]
---

Some *Markdown*.
`

// parsePostTest is a post to parse and its expected outcome.
type parsePostTest struct {
	name    string
	slug    string
	data    string
	wantErr bool
	want    content.Post
}

func parsePostTests() []parsePostTest {
	return []parsePostTest{
		{
			name: "valid post",
			slug: helloSlug,
			data: validPost,
			want: content.Post{
				PostMeta: content.PostMeta{
					Title:       "Hello, World!",
					Description: "The first post.",
					Tags:        []string{"go", "htmx"},
				},
				Slug:        helloSlug,
				Body:        "Some *Markdown*.\n",
				ReadingTime: 1,
			},
		},
		{
			name: "windows line endings and draft",
			slug: draftSlug,
			data: "---\r\ntitle: Draft\r\ndate: 2026-01-02T10:00:00Z\r\ndraft: true\r\n---\r\nBody\r\n",
			want: content.Post{
				PostMeta: content.PostMeta{Title: "Draft", Draft: true},
				Slug:     draftSlug, Body: "Body\n", ReadingTime: 1,
			},
		},
		{
			name: "empty body",
			slug: emptySlug,
			data: "---\ntitle: Empty\ndate: 2026-01-02\n---\n",
			want: content.Post{PostMeta: content.PostMeta{Title: "Empty"}, Slug: emptySlug, ReadingTime: 1},
		},
		{name: "missing front matter", slug: postSlug, data: "# Title\n", wantErr: true},
		{name: "unclosed front matter", slug: postSlug, data: "---\ntitle: Post\n", wantErr: true},
		{name: "missing title", slug: postSlug, data: "---\ndate: 2026-01-02\n---\n", wantErr: true},
		{name: "missing date", slug: postSlug, data: "---\ntitle: Post\n---\n", wantErr: true},
		{name: "invalid date", slug: postSlug, data: "---\ntitle: Post\ndate: tomorrow\n---\n", wantErr: true},
		{name: "invalid slug", slug: "Hello World", data: validPost, wantErr: true},
		{name: "invalid YAML", slug: postSlug, data: "---\ntitle: [\n---\n", wantErr: true},
	}
}

func TestParsePost(t *testing.T) {
	t.Parallel()

	tests := parsePostTests()

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := content.ParsePost(test.slug, []byte(test.data))
			if test.wantErr {
				if !errors.Is(err, content.ErrInvalid) {
					t.Fatalf("got error %v, want %v", err, content.ErrInvalid)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			assertPost(t, got, test.want)
		})
	}
}

// assertPost compares a parsed post with the expected one, apart from its
// date, which must be set.
func assertPost(t *testing.T, got, want content.Post) {
	t.Helper()

	if got.Title != want.Title || got.Slug != want.Slug || got.Body != want.Body ||
		got.Description != want.Description || got.Draft != want.Draft ||
		got.ReadingTime != want.ReadingTime || !slices.Equal(got.Tags, want.Tags) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	if got.Date.IsZero() {
		t.Fatal("got zero date")
	}
}

func TestEncodeMarkdownRoundTrip(t *testing.T) {
	t.Parallel()

	post, err := content.ParsePost(helloSlug, []byte(validPost))
	if err != nil {
		t.Fatalf("failed to parse post: %v", err)
	}

	data, err := content.EncodeMarkdown(post.PostMeta, post.Body)
	if err != nil {
		t.Fatalf("failed to encode post: %v", err)
	}

	want := "---\ntitle: Hello, World!\ndate: 2026-12-15\ndescription: The first post.\ntags:\n  - go\n  - htmx\n---\n\n" +
		"Some *Markdown*.\n"
	if string(data) != want {
		t.Fatalf("got\n%s\nwant\n%s", data, want)
	}

	again, err := content.ParsePost(helloSlug, data)
	if err != nil {
		t.Fatalf("failed to parse encoded post: %v", err)
	}

	if again.Title != post.Title || !again.Date.Equal(post.Date.Time) || again.Body != post.Body {
		t.Fatalf("got %+v, want %+v", again, post)
	}
}

func TestParseHome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		data    string
		wantErr bool
	}{
		{
			name: "valid home",
			data: "---\nname: Jane\nrole: Engineer\nskills: [Go]\navatar: https://example.com/a.png\n---\nHi\n",
		},
		{name: "missing name", data: "---\nrole: Engineer\n---\n", wantErr: true},
		{name: "invalid avatar", data: "---\nname: Jane\navatar: javascript:alert(1)\n---\n", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := content.ParseHome([]byte(test.data))
			if (err != nil) != test.wantErr {
				t.Fatalf("got error %v, want error %t", err, test.wantErr)
			}
		})
	}
}

func TestParseLinks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		data           string
		wantErr        bool
		wantProfiles   int
		wantReferences int
	}{
		{
			name: "valid links",
			data: "profiles:\n  - name: GitHub\n    url: https://github.com/octocat\n    icon: github\n" +
				"  - name: Mail\n    url: mailto:octocat@example.com\n" +
				"references:\n  - title: Twelve-Factor App\n    url: https://12factor.net/\n",
			wantProfiles:   2,
			wantReferences: 1,
		},
		{name: "empty file", data: ""},
		{name: "comments only", data: "# Nothing yet.\n"},
		{name: "unknown field", data: "profiles:\n  - name: GitHub\n    href: https://github.com\n", wantErr: true},
		{name: "unknown icon", data: "profiles:\n  - name: X\n    url: https://x.com\n    icon: x\n", wantErr: true},
		{name: "unsafe URL", data: "references:\n  - title: Bad\n    url: javascript:alert(1)\n", wantErr: true},
		{name: "relative URL", data: "references:\n  - title: Bad\n    url: /blog/\n", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			links, err := content.ParseLinks([]byte(test.data))
			if test.wantErr {
				if !errors.Is(err, content.ErrInvalid) {
					t.Fatalf("got error %v, want %v", err, content.ErrInvalid)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(links.Profiles) != test.wantProfiles || len(links.References) != test.wantReferences {
				t.Fatalf("got %d profiles and %d references, want %d and %d",
					len(links.Profiles), len(links.References), test.wantProfiles, test.wantReferences)
			}
		})
	}
}

func TestSlugify(t *testing.T) {
	t.Parallel()

	tests := []struct {
		title string
		want  string
	}{
		{title: "Hello, World!", want: "hello-world"},
		{title: "  Go 1.27 -- what's new?  ", want: "go-1-27-what-s-new"},
		{title: "Grüße aus Köln", want: "gr-e-aus-k-ln"},
		{title: "!!!", want: ""},
	}

	for _, test := range tests {
		t.Run(test.title, func(t *testing.T) {
			t.Parallel()

			got := content.Slugify(test.title)
			if got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}

			if got != "" && !content.ValidSlug(got) {
				t.Fatalf("slug %q is not valid", got)
			}
		})
	}
}

func TestRendererDropsUnsafeHTML(t *testing.T) {
	t.Parallel()

	source := "<script>alert(1)</script>\n\n[x](javascript:alert(1))\n\n```go\nfunc main() {}\n```\n"

	html, err := content.NewRenderer().Render(source)
	if err != nil {
		t.Fatalf("failed to render: %v", err)
	}

	for _, unwanted := range []string{"<script>", "javascript:"} {
		if strings.Contains(html, unwanted) {
			t.Fatalf("rendered %q, which contains %q", html, unwanted)
		}
	}

	if !strings.Contains(html, `class="chroma"`) {
		t.Fatalf("rendered %q without highlighting", html)
	}
}
