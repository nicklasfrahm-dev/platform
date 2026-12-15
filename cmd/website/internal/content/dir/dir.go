// Package dir provides a content store in a local directory, such as the
// content of the website in a checkout of the repository during development.
// Changes are published right away.
package dir

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
)

const (
	// Name is the name of the driver.
	Name = "dir"
	// DefaultPath is the content of the website, relative to the root of the
	// repository.
	DefaultPath = "cmd/website/content"

	dirMode  = 0o750
	fileMode = 0o644
	// revisionLength is the number of hex digits of revisions.
	revisionLength = 12
)

var errInvalidPath = errors.New("invalid path")

// Store reads and writes the files of a directory.
type Store struct {
	root string
	// mu serializes changes.
	mu sync.Mutex
}

// Factory creates a store for the directory in WEBSITE_CONTENT_DIR,
// DefaultPath by default.
//
//nolint:ireturn // Stores are pluggable.
func Factory(getenv func(string) string, _ *slog.Logger) (content.Store, error) {
	return New(cmp.Or(getenv("WEBSITE_CONTENT_DIR"), DefaultPath))
}

// New creates a store for the directory root, which must exist.
func New(root string) (*Store, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("failed to open content directory: %w", err)
	}

	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", errInvalidPath, root)
	}

	return &Store{root: root}, nil
}

// Name implements content.Store.
func (s *Store) Name() string {
	return Name
}

// Ready implements content.Store.
func (s *Store) Ready() bool {
	return true
}

// Writable implements content.Store.
func (s *Store) Writable() bool {
	return true
}

// Snapshot implements content.Store. The revision is a hash of the names,
// sizes and modification times of the files, so that edits outside of the
// editor are noticed, too.
func (s *Store) Snapshot(_ context.Context) (content.Snapshot, error) {
	files := os.DirFS(s.root)
	hash := sha256.New()

	err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("failed to stat %s: %w", name, err)
		}

		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00%d\n", name, info.Size(), info.ModTime().UnixNano())

		return nil
	})
	if err != nil {
		return content.Snapshot{}, fmt.Errorf("failed to read content directory: %w", err)
	}

	return content.Snapshot{FS: files, Revision: hex.EncodeToString(hash.Sum(nil))[:revisionLength]}, nil
}

// Proposals implements content.Store. Changes are published right away, so
// there are none.
func (s *Store) Proposals(_ context.Context) ([]content.Proposal, error) {
	return nil, nil
}

// ReadProposal implements content.Store.
func (s *Store) ReadProposal(_ context.Context, proposal content.Proposal, name string) ([]byte, error) {
	return nil, fmt.Errorf("%w: %s of proposal %s", content.ErrNotFound, name, strconv.Itoa(proposal.Number))
}

// Save implements content.Store. Files are replaced atomically.
func (s *Store) Save(_ context.Context, change content.Change) (*content.Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for name, data := range change.Files {
		if !fs.ValidPath(name) || name == "." {
			return nil, fmt.Errorf("%w: %q", errInvalidPath, name)
		}

		target := filepath.Join(s.root, filepath.FromSlash(name))

		if data == nil {
			err := os.Remove(target)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("failed to delete %s: %w", name, err)
			}

			continue
		}

		err := writeFile(target, data)
		if err != nil {
			return nil, fmt.Errorf("failed to write %s: %w", name, err)
		}
	}

	return nil, nil //nolint:nilnil // Changes are published, so there is no proposal.
}

// writeFile writes data to a temporary file next to target and renames it,
// so that readers never see a partial file.
func writeFile(target string, data []byte) error {
	err := os.MkdirAll(filepath.Dir(target), dirMode)
	if err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	temp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*")
	if err != nil {
		return fmt.Errorf("failed to create temporary file: %w", err)
	}

	defer func() { _ = os.Remove(temp.Name()) }()

	_, err = temp.Write(data)
	if err == nil {
		err = temp.Chmod(fileMode)
	}

	closeErr := temp.Close()

	err = cmp.Or(err, closeErr)
	if err != nil {
		return fmt.Errorf("failed to write temporary file: %w", err)
	}

	err = os.Rename(temp.Name(), target)
	if err != nil {
		return fmt.Errorf("failed to replace file: %w", err)
	}

	return nil
}
