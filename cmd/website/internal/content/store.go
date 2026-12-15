package content

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
)

var (
	// ErrNotFound is returned for files that do not exist.
	ErrNotFound = errors.New("not found")
	// ErrReadOnly is returned by stores that cannot save changes, such as a
	// Git repository without credentials.
	ErrReadOnly = errors.New("content is read-only")
	// ErrUnknownStore is returned for a store without a driver.
	ErrUnknownStore = errors.New("unknown content store")
)

// Snapshot is the published content at one revision.
type Snapshot struct {
	// FS holds the files of the content directory.
	FS fs.FS
	// Revision identifies the content, such as a commit. The parsed content
	// is cached until it changes.
	Revision string
}

// Author is the person who changes the content.
type Author struct {
	Name  string
	Email string
}

// Change changes the files of one entry, such as a post.
type Change struct {
	// Entry identifies what is changed, such as posts/hello-world. Changes
	// of the same entry are proposed together.
	Entry string
	// Message describes the change, such as in a commit message.
	Message string
	Author  Author
	// Files maps paths in the content directory to their new content. A nil
	// content deletes the file.
	Files map[string][]byte
}

// Proposal is a change that is published once it is reviewed, such as a
// pull request.
type Proposal struct {
	// Entry is the entry that the proposal changes.
	Entry string
	// Number identifies the proposal, such as the number of a pull request.
	Number int
	// URL is where the proposal is reviewed.
	URL string
	// Ref is the revision that holds the proposed content, such as a branch.
	Ref string
}

// Store provides the content and saves changes to it. Stores either publish
// changes right away, like a local directory, or propose them for review,
// like a Git repository with a protected branch.
type Store interface {
	// Name is the name of the driver of the store.
	Name() string
	// Ready reports whether the content can be served.
	Ready() bool
	// Writable reports whether Save may succeed.
	Writable() bool
	// Snapshot returns the published content.
	Snapshot(ctx context.Context) (Snapshot, error)
	// Proposals returns the open proposals, at most one per entry.
	Proposals(ctx context.Context) ([]Proposal, error)
	// ReadProposal returns a file of a proposal, or an error wrapping
	// ErrNotFound if the proposal deletes it.
	ReadProposal(ctx context.Context, proposal Proposal, name string) ([]byte, error)
	// Save publishes or proposes a change. It returns the proposal, or nil
	// if the change was published.
	Save(ctx context.Context, change Change) (*Proposal, error)
}

// Factory creates a store from the configuration that getenv looks up.
type Factory func(getenv func(string) string, logger *slog.Logger) (Store, error)

// Registry registers the driver of every store by name.
type Registry map[string]Factory

// New creates the store called name.
//
//nolint:ireturn // Stores are pluggable.
func (r Registry) New(name string, getenv func(string) string, logger *slog.Logger) (Store, error) {
	factory, ok := r[name]
	if !ok {
		names := make([]string, 0, len(r))
		for registered := range r {
			names = append(names, registered)
		}

		slices.Sort(names)

		return nil, fmt.Errorf("%w %q, expected one of %s", ErrUnknownStore, name, strings.Join(names, ", "))
	}

	store, err := factory(getenv, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to configure content store %s: %w", name, err)
	}

	return store, nil
}

// ProposalOf returns the proposal of the entry, if any.
func ProposalOf(proposals []Proposal, entry string) (Proposal, bool) {
	index := slices.IndexFunc(proposals, func(proposal Proposal) bool { return proposal.Entry == entry })
	if index < 0 {
		return Proposal{}, false
	}

	return proposals[index], true
}
