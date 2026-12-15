package content

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
)

// Problem is a file that could not be read and is left out of the site.
type Problem struct {
	// File is the path of the file in the content directory.
	File string
	// Message explains what is wrong.
	Message string
}

// Site is the parsed content at one revision.
type Site struct {
	Revision string
	Home     Home
	Links    Links
	// Posts are all posts, newest first, including drafts.
	Posts []Post
	// Problems are the files that could not be read.
	Problems []Problem
}

// Published returns the posts that are not drafts, newest first.
func (s *Site) Published() []Post {
	return slices.DeleteFunc(slices.Clone(s.Posts), func(post Post) bool { return post.Draft })
}

// Post returns the post with the slug, including drafts.
func (s *Site) Post(slug string) (Post, bool) {
	index := slices.IndexFunc(s.Posts, func(post Post) bool { return post.Slug == slug })
	if index < 0 {
		return Post{}, false
	}

	return s.Posts[index], true
}

// Tagged returns the published posts with the tag, newest first.
func (s *Site) Tagged(tag string) []Post {
	return slices.DeleteFunc(s.Published(), func(post Post) bool { return !slices.Contains(post.Tags, tag) })
}

// Service serves the parsed content of a store.
type Service struct {
	store    Store
	renderer *Renderer
	logger   *slog.Logger

	// mu serializes loading, so that concurrent requests parse a new
	// revision only once.
	mu     sync.Mutex
	cached *Site
}

// NewService creates a service for the content of store.
func NewService(store Store, logger *slog.Logger) *Service {
	return &Service{store: store, renderer: NewRenderer(), logger: logger}
}

// Store returns the store of the content.
//
//nolint:ireturn // Stores are pluggable.
func (s *Service) Store() Store {
	return s.store
}

// Render renders Markdown, such as for the preview of the editor.
func (s *Service) Render(source string) (string, error) {
	return s.renderer.Render(source)
}

// Site returns the parsed content of the current snapshot. It is parsed again
// when the revision changes, or on every call if the store has no revision.
func (s *Service) Site(ctx context.Context) (*Site, error) {
	snapshot, err := s.store.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read content: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cached != nil && snapshot.Revision != "" && s.cached.Revision == snapshot.Revision {
		return s.cached, nil
	}

	site := s.load(snapshot)
	for _, problem := range site.Problems {
		s.logger.WarnContext(ctx, "Failed to read content",
			slog.String("file", problem.File), slog.String("error", problem.Message))
	}

	s.cached = site

	return site, nil
}

// ReadFile returns a published file.
func (s *Service) ReadFile(ctx context.Context, name string) ([]byte, error) {
	snapshot, err := s.store.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read content: %w", err)
	}

	data, err := fs.ReadFile(snapshot.FS, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", name, err)
	}

	return data, nil
}

// load parses the snapshot. Files that cannot be read are reported as
// problems instead of failing the whole site.
func (s *Service) load(snapshot Snapshot) *Site {
	site := &Site{Revision: snapshot.Revision}

	report := func(file string, err error) {
		site.Problems = append(site.Problems, Problem{File: file, Message: err.Error()})
	}

	data, err := fs.ReadFile(snapshot.FS, HomeFile)
	if err == nil {
		site.Home, err = s.home(data)
	}

	if err != nil {
		report(HomeFile, err)
	}

	data, err = fs.ReadFile(snapshot.FS, LinksFile)
	if err == nil {
		site.Links, err = ParseLinks(data)
	}

	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		report(LinksFile, err)
	}

	site.Posts = s.posts(snapshot.FS, report)

	return site
}

// posts reads, parses and renders the posts, newest first, and reports the
// files that cannot be read.
func (s *Service) posts(files fs.FS, report func(file string, err error)) []Post {
	entries, err := fs.ReadDir(files, PostsDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		report(PostsDir, err)
	}

	posts := make([]Post, 0, len(entries))

	for _, entry := range entries {
		slug, ok := strings.CutSuffix(entry.Name(), markdownExt)
		if entry.IsDir() || !ok {
			continue
		}

		file := path.Join(PostsDir, entry.Name())

		post, err := s.post(files, slug, file)
		if err != nil {
			report(file, err)

			continue
		}

		posts = append(posts, post)
	}

	slices.SortStableFunc(posts, func(a, b Post) int {
		return cmp.Or(b.Date.Compare(a.Date.Time), strings.Compare(a.Slug, b.Slug))
	})

	return posts
}

// home parses and renders the home page.
func (s *Service) home(data []byte) (Home, error) {
	home, err := ParseHome(data)
	if err != nil {
		return Home{}, err
	}

	home.HTML, err = s.renderer.Render(home.Body)
	if err != nil {
		return Home{}, err
	}

	return home, nil
}

// post reads, parses and renders a post.
func (s *Service) post(files fs.FS, slug, file string) (Post, error) {
	data, err := fs.ReadFile(files, file)
	if err != nil {
		return Post{}, fmt.Errorf("failed to read post: %w", err)
	}

	post, err := ParsePost(slug, data)
	if err != nil {
		return Post{}, err
	}

	post.HTML, err = s.renderer.Render(post.Body)
	if err != nil {
		return Post{}, err
	}

	return post, nil
}
