package configuration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

// ErrBranchNotFound is returned if the remote does not have the configured branch.
var ErrBranchNotFound = errors.New("branch not found")

// Revision identifies the commit of the configuration repository a snapshot
// was taken from.
type Revision struct {
	// Repository is the URL of the Git repository.
	Repository string
	// Branch is the branch that is served.
	Branch string
	// Commit is the hash of the commit.
	Commit string
	// CommittedAt is the time of the commit.
	CommittedAt time.Time
	// Message is the message of the commit, if the snapshot was fetched.
	Message string
	// FetchedAt is the time the snapshot was last validated against the remote.
	FetchedAt time.Time
}

// Snapshot is an immutable view of the configuration repository at a single
// commit. Reading all data for an operation from one snapshot guarantees
// that the data is consistent.
type Snapshot struct {
	// FS contains the files of the repository at Revision.Commit.
	FS fs.FS
	// Revision identifies the commit the snapshot was taken from.
	Revision Revision
}

// Repository provides snapshots of the configuration repository.
type Repository interface {
	// Head resolves the commit hash the branch currently points to.
	Head(ctx context.Context) (string, error)
	// Fetch downloads the current commit of the branch.
	Fetch(ctx context.Context) (*Snapshot, error)
}

// GitRepository reads snapshots from a remote Git repository. It never
// touches the disk: commits are fetched shallowly into memory.
type GitRepository struct {
	url    string
	branch string
	auth   Authenticator
}

// TraceGitRequests makes the HTTP requests of Git operations continue the
// traces of their contexts, such as a fetch for a request, see
// telemetry.NewHTTPClient. go-git sends them with a client of the whole
// process, whose registry of protocols is not synchronized, so it must be
// called before the first Git operation. Like the default client of go-git,
// the client has no timeout, as the contexts of the operations bound them.
func TraceGitRequests() {
	transport := githttp.NewClient(telemetry.NewHTTPClient(0))

	client.InstallProtocol("http", transport)
	client.InstallProtocol("https", transport)
}

// NewGitRepository creates a repository for the branch of the Git remote at url.
func NewGitRepository(url, branch string, auth Authenticator) *GitRepository {
	return &GitRepository{url: url, branch: branch, auth: auth}
}

// Head implements Repository. It only lists the remote references, which is
// much cheaper than fetching, so it is used to check whether a snapshot is
// still current.
func (r *GitRepository) Head(ctx context.Context) (string, error) {
	auth, err := r.auth.AuthMethod(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to authenticate: %w", err)
	}

	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{
		Name: git.DefaultRemoteName,
		URLs: []string{r.url},
	})

	refs, err := remote.ListContext(ctx, &git.ListOptions{Auth: auth})
	if err != nil {
		return "", fmt.Errorf("failed to list remote references: %w", err)
	}

	name := plumbing.NewBranchReferenceName(r.branch)
	for _, ref := range refs {
		if ref.Name() == name {
			return ref.Hash().String(), nil
		}
	}

	return "", fmt.Errorf("%w: %s", ErrBranchNotFound, r.branch)
}

// Fetch implements Repository. It performs a shallow, single-branch fetch
// into memory and copies the files of the commit into an immutable file
// system, so the Git objects can be released afterwards.
func (r *GitRepository) Fetch(ctx context.Context) (*Snapshot, error) {
	auth, err := r.auth.AuthMethod(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate: %w", err)
	}

	repo, err := git.CloneContext(ctx, memory.NewStorage(), nil, &git.CloneOptions{
		URL:           r.url,
		Auth:          auth,
		ReferenceName: plumbing.NewBranchReferenceName(r.branch),
		SingleBranch:  true,
		Depth:         1,
		Tags:          git.NoTags,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch %s: %w", r.url, err)
	}

	head, err := repo.Head()
	if err != nil {
		return nil, fmt.Errorf("failed to resolve head: %w", err)
	}

	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, fmt.Errorf("failed to read commit: %w", err)
	}

	files, err := readFiles(commit)
	if err != nil {
		return nil, err
	}

	return &Snapshot{
		FS: newMemFS(files, commit.Committer.When),
		Revision: Revision{
			Repository:  r.url,
			Branch:      r.branch,
			Commit:      commit.Hash.String(),
			CommittedAt: commit.Committer.When,
			Message:     commit.Message,
		},
	}, nil
}

// readFiles reads the content of all regular files of a commit.
func readFiles(commit *object.Commit) (map[string][]byte, error) {
	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("failed to read tree: %w", err)
	}

	files := make(map[string][]byte)

	err = tree.Files().ForEach(func(file *object.File) error {
		// Symbolic links and submodules have no meaningful content here.
		if file.Mode != filemode.Regular && file.Mode != filemode.Executable {
			return nil
		}

		contents, err := file.Contents()
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", file.Name, err)
		}

		files[file.Name] = []byte(contents)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read files: %w", err)
	}

	return files, nil
}
