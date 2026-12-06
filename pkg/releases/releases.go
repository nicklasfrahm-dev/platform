// Package releases lists the released versions of projects from the tags of
// their Git repositories, which avoids the rate limits of hosting APIs.
package releases

import (
	"context"
	"fmt"
	"sync"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/storage/memory"
	"golang.org/x/sync/singleflight"
)

// DefaultTTL is how long the tags of a repository are cached.
const DefaultTTL = 6 * time.Hour

// Lister lists the tags of a Git repository.
type Lister func(ctx context.Context, repository string) ([]string, error)

type cacheEntry struct {
	tags      []string
	fetchedAt time.Time
}

// Tags lists and caches the tags of Git repositories.
type Tags struct {
	list  Lister
	ttl   time.Duration
	now   func() time.Time
	group singleflight.Group

	mu    sync.Mutex
	cache map[string]cacheEntry
}

// NewTags creates a source that lists tags with git ls-remote.
func NewTags(ttl time.Duration) *Tags {
	return NewTagsWithLister(ListRemoteTags, ttl)
}

// NewTagsWithLister creates a source that lists tags with list.
func NewTagsWithLister(list Lister, ttl time.Duration) *Tags {
	return &Tags{list: list, ttl: ttl, now: time.Now, cache: make(map[string]cacheEntry)}
}

// Versions returns the tags of a repository. If a refresh fails, the
// previously listed tags are returned instead of the error.
func (t *Tags) Versions(ctx context.Context, repository string) ([]string, error) {
	t.mu.Lock()
	entry, cached := t.cache[repository]
	t.mu.Unlock()

	if cached && t.now().Sub(entry.fetchedAt) < t.ttl {
		return entry.tags, nil
	}

	value, err, _ := t.group.Do(repository, func() (any, error) {
		return t.list(ctx, repository)
	})
	if err != nil {
		if cached {
			return entry.tags, nil
		}

		return nil, err //nolint:wrapcheck // The lister describes the failure.
	}

	tags, _ := value.([]string)

	t.mu.Lock()
	t.cache[repository] = cacheEntry{tags: tags, fetchedAt: t.now()}
	t.mu.Unlock()

	return tags, nil
}

// ListRemoteTags lists the tags of a remote repository like git ls-remote.
func ListRemoteTags(ctx context.Context, repository string) ([]string, error) {
	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{
		Name: git.DefaultRemoteName,
		URLs: []string{repository},
	})

	refs, err := remote.ListContext(ctx, &git.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list tags of %s: %w", repository, err)
	}

	tags := make([]string, 0, len(refs))

	for _, ref := range refs {
		if ref.Name().IsTag() {
			tags = append(tags, ref.Name().Short())
		}
	}

	return tags, nil
}
