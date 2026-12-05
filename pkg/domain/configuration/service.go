// Package configuration implements the configuration domain: read access to
// the platform GitOps repository.
package configuration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
)

// fetchTimeout bounds a single refresh of the snapshot.
const fetchTimeout = 2 * time.Minute

var (
	// ErrUnavailable is returned if no snapshot has been loaded yet.
	ErrUnavailable = errors.New("configuration unavailable")
	// ErrNotFound is returned if a path does not exist.
	ErrNotFound = errors.New("not found")
	// ErrInvalidPath is returned if a path is malformed or has the wrong type.
	ErrInvalidPath = errors.New("invalid path")
)

// Service serves the configuration repository with stale-while-revalidate
// semantics: a snapshot younger than maxAge is served as is; an older one is
// still served while it is revalidated in the background. Only the very
// first read has to wait for the remote.
type Service struct {
	repo   Repository
	logger *slog.Logger
	maxAge time.Duration
	now    func() time.Time
	events *pubsub.Broker[Revision]

	current atomic.Pointer[Snapshot]

	mu          sync.Mutex
	inflight    *refresh
	lastAttempt time.Time
}

// refresh is a revalidation that concurrent callers can wait for.
type refresh struct {
	done     chan struct{}
	snapshot *Snapshot
	err      error
}

// NewService creates a service that considers snapshots fresh for maxAge.
func NewService(repo Repository, logger *slog.Logger, maxAge time.Duration) *Service {
	return &Service{
		repo:   repo,
		logger: logger,
		maxAge: maxAge,
		now:    time.Now,
		events: pubsub.NewBroker[Revision](),
	}
}

// Warm loads the initial snapshot. It is called on startup so that the first
// request does not have to wait for the remote.
func (s *Service) Warm(ctx context.Context) error {
	_, err := s.wait(ctx, s.start(ctx))

	return err
}

// Ready reports whether a snapshot has been loaded.
func (s *Service) Ready() bool {
	return s.current.Load() != nil
}

// Subscribe notifies the subscriber whenever a new commit has been loaded.
// The returned function cancels the subscription.
func (s *Service) Subscribe() (<-chan Revision, func()) {
	return s.events.Subscribe()
}

// Snapshot returns the current snapshot, triggering a background
// revalidation if it is stale.
func (s *Service) Snapshot(ctx context.Context) (*Snapshot, error) {
	snapshot := s.current.Load()
	if snapshot == nil {
		snapshot, err := s.wait(ctx, s.start(ctx))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}

		return snapshot, nil
	}

	if s.now().Sub(snapshot.Revision.FetchedAt) >= s.maxAge {
		s.revalidate(ctx)
	}

	return snapshot, nil
}

// Revision returns the revision of the current snapshot.
func (s *Service) Revision(ctx context.Context) (Revision, error) {
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return Revision{}, err
	}

	return snapshot.Revision, nil
}

// List returns the files and folders of a directory. An empty path denotes
// the repository root.
func (s *Service) List(ctx context.Context, dir string) ([]Entry, error) {
	name, err := cleanPath(dir)
	if err != nil {
		return nil, err
	}

	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}

	info, err := fs.Stat(snapshot.FS, name)
	if err != nil {
		return nil, pathError(name, err)
	}

	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, name)
	}

	dirEntries, err := fs.ReadDir(snapshot.FS, name)
	if err != nil {
		return nil, pathError(name, err)
	}

	entries := make([]Entry, 0, len(dirEntries))

	for _, dirEntry := range dirEntries {
		info, err := dirEntry.Info()
		if err != nil {
			return nil, pathError(name, err)
		}

		entry := Entry{Name: dirEntry.Name(), Path: path.Join(name, dirEntry.Name()), Type: File, Size: info.Size()}
		if dirEntry.IsDir() {
			entry.Type, entry.Size = Directory, 0
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

// ReadFile returns the content of a file.
func (s *Service) ReadFile(ctx context.Context, file string) ([]byte, error) {
	name, err := cleanPath(file)
	if err != nil {
		return nil, err
	}

	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}

	info, err := fs.Stat(snapshot.FS, name)
	if err != nil {
		return nil, pathError(name, err)
	}

	if info.IsDir() {
		return nil, fmt.Errorf("%w: %s is a directory", ErrInvalidPath, name)
	}

	data, err := fs.ReadFile(snapshot.FS, name)
	if err != nil {
		return nil, pathError(name, err)
	}

	return data, nil
}

// revalidate starts a background refresh unless one is in flight or the
// last attempt was too recent, which limits retries while the remote fails.
func (s *Service) revalidate(ctx context.Context) {
	s.mu.Lock()
	recent := s.now().Sub(s.lastAttempt) < s.maxAge
	s.mu.Unlock()

	if !recent {
		s.start(ctx)
	}
}

// start begins a refresh or joins the one in flight. The refresh is detached
// from ctx so that a cancelled request does not abort it for other callers.
func (s *Service) start(ctx context.Context) *refresh {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.inflight != nil {
		return s.inflight
	}

	call := &refresh{done: make(chan struct{})}
	s.inflight = call
	s.lastAttempt = s.now()

	go func() {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()

		call.snapshot, call.err = s.refresh(fetchCtx)
		if call.err != nil {
			s.logger.WarnContext(fetchCtx, "Failed to refresh configuration", slog.Any("error", call.err))
		}

		s.mu.Lock()
		s.inflight = nil
		s.mu.Unlock()

		close(call.done)
	}()

	return call
}

func (s *Service) wait(ctx context.Context, call *refresh) (*Snapshot, error) {
	select {
	case <-call.done:
		return call.snapshot, call.err
	case <-ctx.Done():
		return nil, fmt.Errorf("failed to wait for configuration: %w", ctx.Err())
	}
}

// refresh revalidates the current snapshot against the remote and fetches
// the new commit if the branch moved. Only one refresh runs at a time.
func (s *Service) refresh(ctx context.Context) (*Snapshot, error) {
	now := s.now()

	if current := s.current.Load(); current != nil {
		head, err := s.repo.Head(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve head: %w", err)
		}

		if head == current.Revision.Commit {
			next := *current
			next.Revision.FetchedAt = now
			s.current.Store(&next)

			return &next, nil
		}
	}

	snapshot, err := s.repo.Fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch snapshot: %w", err)
	}

	snapshot.Revision.FetchedAt = now
	s.current.Store(snapshot)
	s.events.Publish(snapshot.Revision)

	s.logger.InfoContext(ctx, "Loaded configuration",
		slog.String("repository", snapshot.Revision.Repository),
		slog.String("branch", snapshot.Revision.Branch),
		slog.String("commit", snapshot.Revision.Commit),
	)

	return snapshot, nil
}

// cleanPath converts an API path into an fs.FS path.
func cleanPath(name string) (string, error) {
	name = strings.Trim(name, "/")
	if name == "" {
		return ".", nil
	}

	if !fs.ValidPath(name) {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, name)
	}

	return name, nil
}

// pathError maps file system errors to domain errors.
func pathError(name string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	case errors.Is(err, fs.ErrInvalid), errors.Is(err, errIsDirectory):
		return fmt.Errorf("%w: %s has the wrong type", ErrInvalidPath, name)
	default:
		return fmt.Errorf("failed to read %s: %w", name, err)
	}
}
