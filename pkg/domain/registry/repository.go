package registry

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
	"golang.org/x/sync/errgroup"
)

const (
	// packageType is the type of the packages in the GitHub Container Registry.
	packageType = "container"
	// pageSize is the number of versions requested, the maximum of the GitHub
	// API.
	pageSize = 100
	// lookups bounds the concurrent requests to the GitHub API.
	lookups = 8
	// maxVersionPages bounds pagination through the versions of a package.
	maxVersionPages = 20
	// requestTimeout bounds every request to the GitHub API.
	requestTimeout = 30 * time.Second
	// apiVersion is the version of the GitHub REST API the client speaks.
	apiVersion = "2022-11-28"
	// maxScanSize skips large files when looking for references to packages.
	maxScanSize = 256 << 10

	// chartsDir contains the charts published as charts/<name>.
	chartsDir = "charts"
	// cmdDir contains the services published as images/<name>.
	cmdDir = "cmd"
	// imagesDir is the namespace of the owner's container images.
	imagesDir = "images"
)

var (
	// ErrNotConfigured is returned if there are no credentials for the
	// GitHub API, which does not serve packages anonymously.
	ErrNotConfigured = errors.New("the registry requires a GitHub App, configure UP_GITHUB_APP_ID")
	// ErrRequest is returned if the GitHub API answers with an unexpected status.
	ErrRequest = errors.New("GitHub API request failed")
	// ErrDeleteRefused is returned if GitHub does not delete a version that
	// exists. It answers 404 Not Found if the GitHub App lacks admin access
	// to the package, as if the version did not exist.
	ErrDeleteRefused = errors.New("GitHub refused to delete the version")
	// errNotGitHub is returned if the configuration repository is not hosted
	// on GitHub.
	errNotGitHub = errors.New("configuration repository is not a GitHub repository")
	// errMissing is returned if the GitHub API does not know a resource.
	errMissing = errors.New("not found")
)

// ConfigurationSource provides consistent snapshots of the configuration repository.
type ConfigurationSource interface {
	Snapshot(ctx context.Context) (*configuration.Snapshot, error)
}

// TokenSource provides access tokens for the GitHub API.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Package is a container package as returned by the GitHub API.
type Package struct {
	Name       string    `json:"name"`
	Visibility string    `json:"visibility"`
	HTMLURL    string    `json:"html_url"`   //nolint:tagliatelle // Defined by the GitHub API.
	CreatedAt  time.Time `json:"created_at"` //nolint:tagliatelle // Defined by the GitHub API.
	UpdatedAt  time.Time `json:"updated_at"` //nolint:tagliatelle // Defined by the GitHub API.
	Repository *struct {
		FullName string `json:"full_name"` //nolint:tagliatelle // Defined by the GitHub API.
	} `json:"repository"`
	// Versions are the newest versions of the package, newest first. They are
	// fetched separately.
	Versions []Version `json:"-"`
}

// Version is a version of a container package as returned by the GitHub
// API. Its name is the digest of the manifest.
type Version struct {
	// ID identifies the version in the GitHub API, which deletes it by ID.
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"` //nolint:tagliatelle // Defined by the GitHub API.
	Metadata  struct {
		Container struct {
			Tags []string `json:"tags"`
		} `json:"container"`
	} `json:"metadata"`
}

// State are the packages linked to the configuration repository at a single
// revision of the configuration.
type State struct {
	Revision configuration.Revision
	// Owner is the GitHub organization that owns the repository and its
	// packages.
	Owner string
	// Repository is the full name of the GitHub repository, such as
	// nicklasfrahm-dev/platform.
	Repository string
	Packages   []Package
}

// Repository reads the packages linked to the configuration repository from
// the GitHub API.
//
// GitHub does not let GitHub Apps list the packages of an organization, but
// lets them read packages by name. The names are therefore derived from the
// repository: the charts in charts/, the services in cmd/ and every reference
// to a package of the owner, such as an image in a values file. Packages that
// the repository no longer mentions are not found.
type Repository struct {
	source  ConfigurationSource
	tokens  TokenSource
	baseURL string
	client  *http.Client
}

// NewRepository creates a repository for the packages linked to the
// repository of source, read from the GitHub API at baseURL with tokens.
func NewRepository(source ConfigurationSource, tokens TokenSource, baseURL string) *Repository {
	return &Repository{
		source:  source,
		tokens:  tokens,
		baseURL: strings.TrimSuffix(baseURL, "/"),
		client:  telemetry.NewHTTPClient(requestTimeout),
	}
}

// Load reads the packages linked to the configuration repository and their
// newest versions.
func (r *Repository) Load(ctx context.Context) (*State, error) {
	snapshot, err := r.source.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	owner, name, err := gitHubRepository(snapshot.Revision.Repository)
	if err != nil {
		return nil, err
	}

	names, err := candidates(snapshot.FS, owner)
	if err != nil {
		return nil, err
	}

	token, err := r.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get GitHub token: %w", err)
	}

	state := &State{Revision: snapshot.Revision, Owner: owner, Repository: owner + "/" + name}

	var lock sync.Mutex

	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(lookups)

	for _, candidate := range names {
		group.Go(func() error {
			pkg, found, err := r.attachedPackage(groupCtx, token, owner, candidate, state.Repository)
			if err != nil || !found {
				return err
			}

			lock.Lock()

			state.Packages = append(state.Packages, pkg)

			lock.Unlock()

			return nil
		})
	}

	err = group.Wait()
	if err != nil {
		return nil, err //nolint:wrapcheck // The lookups describe the failure.
	}

	slices.SortFunc(state.Packages, func(a, b Package) int { return cmp.Compare(a.Name, b.Name) })

	return state, nil
}

// VersionState are all versions of a package at a single revision of the
// configuration, newest first.
type VersionState struct {
	Revision configuration.Revision
	Owner    string
	Versions []Version
}

// Versions reads all versions of a package that belongs to the configuration
// repository. It returns ErrNotFound if there is no such package.
func (r *Repository) Versions(ctx context.Context, name string) (*VersionState, error) {
	snapshot, err := r.source.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	owner, repository, err := gitHubRepository(snapshot.Revision.Repository)
	if err != nil {
		return nil, err
	}

	token, err := r.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get GitHub token: %w", err)
	}

	endpoint := "/orgs/" + url.PathEscape(owner) + "/packages/" + packageType + "/" + url.PathEscape(name)

	var pkg Package

	err = r.get(ctx, token, endpoint, &pkg)
	if errors.Is(err, errMissing) || (err == nil && !attached(pkg, owner+"/"+repository)) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get package %s: %w", name, err)
	}

	versions, err := r.allVersions(ctx, token, endpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to list versions of %s: %w", name, err)
	}

	return &VersionState{Revision: snapshot.Revision, Owner: owner, Versions: versions}, nil
}

// DeleteVersion deletes a version of a package of owner by its ID. GitHub
// refuses to delete the last version of a package. A version that is already
// gone fails with an error wrapping errMissing, and one that GitHub refuses
// to delete with ErrDeleteRefused.
func (r *Repository) DeleteVersion(ctx context.Context, owner, name string, versionID int64) error {
	token, err := r.tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("failed to get GitHub token: %w", err)
	}

	endpoint := "/orgs/" + url.PathEscape(owner) + "/packages/" + packageType + "/" + url.PathEscape(name) +
		"/versions/" + strconv.FormatInt(versionID, 10)

	err = r.do(ctx, http.MethodDelete, token, endpoint, nil)
	if errors.Is(err, errMissing) {
		err = r.refused(ctx, token, endpoint)
	}

	if err != nil {
		return fmt.Errorf("failed to delete version %d of %s: %w", versionID, name, err)
	}

	return nil
}

// refused tells a version that GitHub refused to delete, as it still exists,
// from one that is gone, after GitHub answered 404 Not Found to deleting the
// version at endpoint.
func (r *Repository) refused(ctx context.Context, token, endpoint string) error {
	err := r.get(ctx, token, endpoint, nil)
	if err != nil {
		return err
	}

	return fmt.Errorf("%w: it exists, but GitHub answers 404 Not Found to deleting it, "+
		"which it does if the GitHub App lacks admin access to the package", ErrDeleteRefused)
}

// attachedPackage reads a package and its newest versions. It reports whether
// the package exists and belongs to the repository.
func (r *Repository) attachedPackage(
	ctx context.Context,
	token, owner, name, repository string,
) (Package, bool, error) {
	endpoint := "/orgs/" + url.PathEscape(owner) + "/packages/" + packageType + "/" + url.PathEscape(name)

	var pkg Package

	err := r.get(ctx, token, endpoint, &pkg)
	if errors.Is(err, errMissing) {
		return Package{}, false, nil
	}

	if err != nil {
		return Package{}, false, fmt.Errorf("failed to get package %s: %w", name, err)
	}

	if !attached(pkg, repository) {
		return Package{}, false, nil
	}

	query := url.Values{"per_page": {strconv.Itoa(pageSize)}}

	err = r.get(ctx, token, endpoint+"/versions?"+query.Encode(), &pkg.Versions)
	if err != nil {
		return Package{}, false, fmt.Errorf("failed to list versions of %s: %w", name, err)
	}

	return pkg, true, nil
}

// attached reports whether a package that the repository publishes or refers
// to belongs to it: unless GitHub links the package to another repository.
// GitHub does not link images that are pushed without the
// org.opencontainers.image.source label.
func attached(pkg Package, repository string) bool {
	return pkg.Repository == nil || strings.EqualFold(pkg.Repository.FullName, repository)
}

// allVersions pages through the versions of the package at endpoint.
func (r *Repository) allVersions(ctx context.Context, token, endpoint string) ([]Version, error) {
	var all []Version

	for page := 1; page <= maxVersionPages; page++ {
		query := url.Values{"per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}}

		var versions []Version

		err := r.get(ctx, token, endpoint+"/versions?"+query.Encode(), &versions)
		if err != nil {
			return nil, err
		}

		all = append(all, versions...)

		if len(versions) < pageSize {
			break
		}
	}

	return all, nil
}

func (r *Repository) get(ctx context.Context, token, endpoint string, target any) error {
	return r.do(ctx, http.MethodGet, token, endpoint, target)
}

// do sends a request to the GitHub API and decodes the response into target,
// unless it is nil.
func (r *Repository) do(ctx context.Context, method, token, endpoint string, target any) error {
	req, err := http.NewRequestWithContext(ctx, method, r.baseURL+endpoint, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Github-Api-Version", apiVersion)

	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to request %s: %w", req.URL.Path, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return errMissing
	}

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		// GitHub explains failures in the message of the body, such as
		// missing permissions.
		var problem struct {
			Message string `json:"message"`
		}

		_ = json.NewDecoder(resp.Body).Decode(&problem)
		if problem.Message != "" {
			return fmt.Errorf("%w: unexpected status %s: %s", ErrRequest, resp.Status, problem.Message)
		}

		return fmt.Errorf("%w: unexpected status %s", ErrRequest, resp.Status)
	}

	if target == nil {
		return nil
	}

	err = json.NewDecoder(resp.Body).Decode(target)
	if err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	return nil
}

// candidates returns the names of the packages the repository may publish,
// sorted and without duplicates: charts/<chart> for every chart,
// images/<service> for every service and every package of the owner
// that a file refers to, such as ghcr.io/<owner>/<name>:<tag>.
func candidates(fsys fs.FS, owner string) ([]string, error) {
	charts, err := subdirs(fsys, chartsDir, chartsDir)
	if err != nil {
		return nil, err
	}

	services, err := subdirs(fsys, cmdDir, imagesDir)
	if err != nil {
		return nil, err
	}

	references, err := references(fsys, owner)
	if err != nil {
		return nil, err
	}

	names := slices.Concat(charts, services, references)
	slices.Sort(names)

	return slices.Compact(names), nil
}

// subdirs returns <prefix>/<name> for every directory in dir.
func subdirs(fsys fs.FS, dir, prefix string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("failed to read %s: %w", dir, err)
	}

	var names []string

	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, path.Join(prefix, entry.Name()))
		}
	}

	return names, nil
}

// references returns the names of the packages of owner that files refer to.
func references(fsys fs.FS, owner string) ([]string, error) {
	pattern := regexp.MustCompile(regexp.QuoteMeta(Host+"/"+strings.ToLower(owner)+"/") +
		`([a-z0-9][a-z0-9._/-]*[a-z0-9])`)

	var names []string

	err := fs.WalkDir(fsys, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		info, err := entry.Info()
		if err != nil || info.Size() > maxScanSize {
			return err //nolint:wrapcheck // Wrapped once below.
		}

		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return err //nolint:wrapcheck // Wrapped once below.
		}

		for _, match := range pattern.FindAllSubmatch(data, -1) {
			names = append(names, string(match[1]))
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to find references to packages: %w", err)
	}

	return names, nil
}

// gitHubRepository returns the owner and the name of a repository from its
// URL, such as https://github.com/nicklasfrahm-dev/platform.git.
func gitHubRepository(repository string) (string, string, error) {
	parsed, err := url.Parse(repository)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", errNotGitHub, err)
	}

	owner, name, ok := strings.Cut(strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git"), "/")
	if parsed.Host != "github.com" || !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("%w: %s", errNotGitHub, repository)
	}

	return owner, name, nil
}
