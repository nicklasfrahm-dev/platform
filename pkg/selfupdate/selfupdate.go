// Package selfupdate finds the latest stable release of a binary among the
// GitHub releases of the repository and replaces an installed binary with it.
package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// DefaultAPIURL is the URL of the GitHub API.
const DefaultAPIURL = "https://api.github.com"

// DefaultRepository is the repository whose releases carry the binaries.
const DefaultRepository = "nicklasfrahm-dev/platform"

// releasesPerPage is the number of releases that are searched for a binary.
// Releases are cut for the whole repository, but only the ones that changed
// a binary carry it.
const releasesPerPage = 100

// executableMode is the file mode of an installed binary.
const executableMode = 0o755

// directoryMode is the file mode of a created installation directory.
const directoryMode = 0o755

// ErrNoRelease is returned if no stable release carries the binary.
var ErrNoRelease = errors.New("no stable release found")

// ErrDigestMismatch is returned if a download does not match the digest
// that GitHub reports for the asset.
var ErrDigestMismatch = errors.New("digest mismatch")

// errUnexpectedStatus is returned for responses other than 200 OK.
var errUnexpectedStatus = errors.New("unexpected status")

// Release is a stable release that carries a binary.
type Release struct {
	// Tag is the git tag of the release, such as v0.179.0.
	Tag string
	// URL is the web page of the release with its notes. It is empty if
	// GitHub does not report it.
	URL string
	// PublishedAt is when the release was published.
	PublishedAt time.Time
	// Notes are the changes of the release.
	Notes Notes
	// Asset is the binary for the requested OS and architecture. It is empty
	// for the releases returned by Client.Stable.
	Asset Asset
}

// Asset is a file attached to a release.
type Asset struct {
	Name string `json:"name"`
	// URL is the download URL of the asset.
	URL  string `json:"browser_download_url"` //nolint:tagliatelle // The GitHub API defines the name.
	Size int64  `json:"size"`
	// Digest is the digest of the asset, such as sha256:<hex>. It is empty
	// for assets uploaded before GitHub started computing digests.
	Digest string `json:"digest"`
}

type release struct {
	TagName     string    `json:"tag_name"`     //nolint:tagliatelle // The GitHub API defines the name.
	HTMLURL     string    `json:"html_url"`     //nolint:tagliatelle // The GitHub API defines the name.
	PublishedAt time.Time `json:"published_at"` //nolint:tagliatelle // The GitHub API defines the name.
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	Body        string    `json:"body"`
	Assets      []Asset   `json:"assets"`
}

// Client finds and installs releases.
type Client struct {
	apiURL     string
	repository string
	userAgent  string
	http       *http.Client
}

// NewClient creates a client for the releases of repository, such as
// nicklasfrahm-dev/platform, served by the GitHub API at apiURL.
func NewClient(apiURL, repository, userAgent string, httpClient *http.Client) *Client {
	return &Client{
		apiURL:     strings.TrimSuffix(apiURL, "/"),
		repository: repository,
		userAgent:  userAgent,
		http:       httpClient,
	}
}

// AssetName returns the name of the release asset of a binary built for an
// OS and architecture, such as up-linux-amd64.
func AssetName(binary, goos, goarch string) string {
	return binary + "-" + goos + "-" + goarch
}

// Latest returns the stable release with the highest version that carries
// the asset with the given name.
func (c *Client) Latest(ctx context.Context, asset string) (Release, error) {
	releases, err := c.Releases(ctx, asset)
	if err != nil {
		return Release{}, err
	}

	return releases[0], nil
}

// Releases returns the stable releases that carry the asset with the given
// name, the highest version first. It returns ErrNoRelease if there are none.
func (c *Client) Releases(ctx context.Context, asset string) ([]Release, error) {
	releases, err := c.list(ctx)
	if err != nil {
		return nil, err
	}

	found := stableReleases(releases, asset)
	if len(found) == 0 {
		return nil, fmt.Errorf("%w for %s", ErrNoRelease, asset)
	}

	return found, nil
}

// Stable returns the stable releases, the highest version first, whether or
// not they carry a binary. Their assets are empty.
func (c *Client) Stable(ctx context.Context) ([]Release, error) {
	releases, err := c.list(ctx)
	if err != nil {
		return nil, err
	}

	return stableReleases(releases, ""), nil
}

// stableReleases returns the stable releases that carry the asset with the
// given name, or all of them without assets if name is empty, the highest
// version first.
func stableReleases(releases []release, name string) []Release {
	var found []Release

	for _, candidate := range releases {
		if candidate.Draft || candidate.Prerelease || !isStable(candidate.TagName) {
			continue
		}

		stable := Release{
			Tag:         candidate.TagName,
			URL:         candidate.HTMLURL,
			PublishedAt: candidate.PublishedAt,
			Notes:       ParseNotes(candidate.Body),
		}

		if name == "" {
			found = append(found, stable)

			continue
		}

		for _, asset := range candidate.Assets {
			if asset.Name == name {
				stable.Asset = asset
				found = append(found, stable)

				break
			}
		}
	}

	slices.SortStableFunc(found, func(a, b Release) int {
		return semver.Compare(b.Tag, a.Tag)
	})

	return found
}

// isStable reports whether tag is a semantic version without a pre-release.
func isStable(tag string) bool {
	return semver.IsValid(tag) && semver.Prerelease(tag) == ""
}

// Newer reports whether latest is a newer release than current. Builds
// between releases, such as v0.179.0-3-g0123456-dirty from git describe,
// count as the release they are based on, so that they are not reported as
// outdated. Versions that are no semantic version, such as dev, are never
// outdated.
func Newer(current, latest string) bool {
	if !semver.IsValid(current) || !semver.IsValid(latest) {
		return false
	}

	return semver.Compare(base(latest), base(current)) > 0
}

// base strips the pre-release and the build metadata of a version.
func base(version string) string {
	version = semver.Canonical(version)

	return strings.TrimSuffix(version, semver.Prerelease(version))
}

// Install downloads the asset and atomically replaces the file at path with
// it. The download is also written to progress, if it is not nil, and
// verified against the digest of the asset, if GitHub reports one.
func (c *Client) Install(ctx context.Context, asset Asset, path string, progress io.Writer) error {
	dir := filepath.Dir(path)

	err := os.MkdirAll(dir, directoryMode) //nolint:gosec // Directories of binaries are readable by everyone.
	if err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	// The temporary file is created next to the target, so that renaming
	// it is atomic.
	file, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary file: %w", err)
	}

	// Removing the temporary file fails once it has been renamed.
	defer func() { _ = os.Remove(file.Name()) }()

	err = c.download(ctx, asset, file, progress)
	closeErr := file.Close()

	if err != nil {
		return err
	}

	if closeErr != nil {
		return fmt.Errorf("failed to write %s: %w", asset.Name, closeErr)
	}

	err = os.Chmod(file.Name(), executableMode) //nolint:gosec // Binaries must be executable.
	if err != nil {
		return fmt.Errorf("failed to make %s executable: %w", asset.Name, err)
	}

	err = os.Rename(file.Name(), path)
	if err != nil {
		return fmt.Errorf("failed to install %s: %w", asset.Name, err)
	}

	return nil
}

// list returns the latest releases of the repository.
func (c *Client) list(ctx context.Context) ([]release, error) {
	url := fmt.Sprintf("%s/repos/%s/releases?per_page=%d", c.apiURL, c.repository, releasesPerPage)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-Github-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to list releases: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to list releases: %w: %s", errUnexpectedStatus, resp.Status)
	}

	var releases []release

	err = json.NewDecoder(resp.Body).Decode(&releases)
	if err != nil {
		return nil, fmt.Errorf("failed to decode releases: %w", err)
	}

	return releases, nil
}

// download writes the asset to dst and verifies its digest.
func (c *Client) download(ctx context.Context, asset Asset, dst io.Writer, progress io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("failed to download %s: %w", asset.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to download %s: %w: %s", asset.Name, errUnexpectedStatus, resp.Status)
	}

	hash := sha256.New()

	writers := []io.Writer{dst, hash}
	if progress != nil {
		writers = append(writers, progress)
	}

	_, err = io.Copy(io.MultiWriter(writers...), resp.Body)
	if err != nil {
		return fmt.Errorf("failed to download %s: %w", asset.Name, err)
	}

	want, ok := strings.CutPrefix(asset.Digest, "sha256:")
	if !ok {
		return nil
	}

	got := hex.EncodeToString(hash.Sum(nil))
	if got != want {
		return fmt.Errorf("failed to verify %s: %w: got sha256:%s, want %s", asset.Name, ErrDigestMismatch, got, asset.Digest)
	}

	return nil
}
