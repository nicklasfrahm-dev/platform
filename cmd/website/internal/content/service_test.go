package content_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
)

// memoryStore serves files from memory at a fixed revision.
type memoryStore struct {
	files    fstest.MapFS
	revision string
}

func (s *memoryStore) Name() string   { return "memory" }
func (s *memoryStore) Ready() bool    { return true }
func (s *memoryStore) Writable() bool { return false }

func (s *memoryStore) Snapshot(context.Context) (content.Snapshot, error) {
	return content.Snapshot{FS: s.files, Revision: s.revision}, nil
}

func (s *memoryStore) Proposals(context.Context) ([]content.Proposal, error) {
	return nil, nil
}

func (s *memoryStore) ReadProposal(context.Context, content.Proposal, string) ([]byte, error) {
	return nil, content.ErrNotFound
}

func (s *memoryStore) Save(context.Context, content.Change) (*content.Proposal, error) {
	return nil, content.ErrReadOnly
}

const (
	firstRevision = "one"
	newerSlug     = "newer"
)

func post(title, date string, extra string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("---\ntitle: " + title + "\ndate: " + date + "\n" + extra + "---\nBody\n")}
}

func newSite(t *testing.T, store *memoryStore) (*content.Service, *content.Site) {
	t.Helper()

	service := content.NewService(store, slog.New(slog.DiscardHandler))

	site, err := service.Site(t.Context())
	if err != nil {
		t.Fatalf("failed to load site: %v", err)
	}

	return service, site
}

func TestServiceSite(t *testing.T) {
	t.Parallel()

	store := &memoryStore{revision: firstRevision, files: fstest.MapFS{
		content.HomeFile:            {Data: []byte("---\nname: Jane\n---\nHello\n")},
		content.LinksFile:           {Data: []byte("references:\n  - title: Docs\n    url: https://example.com\n")},
		"posts/older.md":            post("Older", "2026-01-01", "tags: [go]\n"),
		"posts/newer.md":            post("Newer", "2026-02-01", "tags: [go, k8s]\n"),
		"posts/draft.md":            post("Draft", "2026-03-01", "draft: true\n"),
		"posts/broken.md":           {Data: []byte("no front matter")},
		"posts/notes.txt":           {Data: []byte("ignored")},
		"posts/Invalid Slug.md":     post("Invalid", "2026-01-01", ""),
		"posts/nested/ignored.md":   post("Nested", "2026-01-01", ""),
		"posts/same-day-a.md":       post("Same day A", "2025-01-01", ""),
		"posts/same-day-b.md":       post("Same day B", "2025-01-01", ""),
		"posts/older.md.orig":       {Data: []byte("ignored")},
		"unrelated/file.md":         {Data: []byte("ignored")},
		"posts/.hidden-but-text.md": {Data: []byte("---\n---\n")},
	}}

	_, site := newSite(t, store)

	if site.Home.Name != "Jane" || site.Home.HTML != "<p>Hello</p>\n" {
		t.Fatalf("got home %+v", site.Home)
	}

	if len(site.Links.References) != 1 {
		t.Fatalf("got %d references, want 1", len(site.Links.References))
	}

	if len(site.Problems) != 3 {
		t.Fatalf("got problems %+v, want the broken, invalid and hidden posts", site.Problems)
	}

	assertPosts(t, site)
}

// assertPosts checks the posts of the site of TestServiceSite.
func assertPosts(t *testing.T, site *content.Site) {
	t.Helper()

	slugs := make([]string, 0, len(site.Posts))
	for _, p := range site.Posts {
		slugs = append(slugs, p.Slug)
	}

	want := []string{draftSlug, newerSlug, "older", "same-day-a", "same-day-b"}
	if !slices.Equal(slugs, want) {
		t.Fatalf("got posts %v, want %v", slugs, want)
	}

	if published := site.Published(); len(published) != 4 || published[0].Slug != newerSlug {
		t.Fatalf("got published posts %+v", published)
	}

	if tagged := site.Tagged("k8s"); len(tagged) != 1 || tagged[0].Slug != newerSlug {
		t.Fatalf("got tagged posts %+v", tagged)
	}

	if _, ok := site.Post(draftSlug); !ok {
		t.Fatal("draft post not found")
	}
}

func TestServiceSiteCachesRevision(t *testing.T) {
	t.Parallel()

	store := &memoryStore{revision: firstRevision, files: fstest.MapFS{
		content.HomeFile: {Data: []byte("---\nname: Jane\n---\n")},
	}}

	service, first := newSite(t, store)

	second, err := service.Site(t.Context())
	if err != nil {
		t.Fatalf("failed to load site: %v", err)
	}

	if first != second {
		t.Fatal("site was parsed again for the same revision")
	}

	store.revision = "two"

	third, err := service.Site(t.Context())
	if err != nil {
		t.Fatalf("failed to load site: %v", err)
	}

	if third == first || third.Revision != "two" {
		t.Fatal("site was not parsed again for a new revision")
	}
}

func TestServiceSiteReportsMissingHome(t *testing.T) {
	t.Parallel()

	_, site := newSite(t, &memoryStore{revision: firstRevision, files: fstest.MapFS{}})

	if len(site.Problems) != 1 || site.Problems[0].File != content.HomeFile {
		t.Fatalf("got problems %+v, want a missing home page", site.Problems)
	}
}
