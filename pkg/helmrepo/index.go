package helmrepo

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"golang.org/x/sync/singleflight"
	"gopkg.in/yaml.v3"
)

// maxIndexSize bounds the size of a repository index. Indexes of large
// repositories are tens of megabytes.
const maxIndexSize = 256 << 20

// IndexDriver reads classic Helm repositories, which publish all charts and
// their versions in an index.yaml at the root of the repository.
type IndexDriver struct {
	client *http.Client
	group  singleflight.Group
}

// NewIndexDriver creates a driver that uses client for requests.
func NewIndexDriver(client *http.Client) *IndexDriver {
	return &IndexDriver{client: client}
}

// index is the part of an index.yaml that lists versions.
type index struct {
	Entries map[string][]struct {
		Version string `yaml:"version"`
	} `yaml:"entries"`
}

// Versions implements Driver.
func (d *IndexDriver) Versions(ctx context.Context, repository *url.URL, chart string) ([]string, error) {
	endpoint := repository.String() + "/index.yaml"

	// Charts of the same repository are often looked up concurrently, so
	// share the download of its index.
	value, err, _ := d.group.Do(endpoint, func() (any, error) {
		return d.fetch(ctx, endpoint)
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // fetch already describes the failure.
	}

	entries, _ := value.(map[string][]string)

	versions, ok := entries[chart]
	if !ok {
		return nil, fmt.Errorf("%w: %s in %s", ErrNotFound, chart, repository)
	}

	return versions, nil
}

func (d *IndexDriver) fetch(ctx context.Context, endpoint string) (map[string][]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch %s: %w", endpoint, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s returned %s", ErrRequest, endpoint, resp.Status)
	}

	var parsed index

	err = yaml.NewDecoder(io.LimitReader(resp.Body, maxIndexSize)).Decode(&parsed)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", endpoint, err)
	}

	entries := make(map[string][]string, len(parsed.Entries))

	for name, releases := range parsed.Entries {
		versions := make([]string, 0, len(releases))
		for _, release := range releases {
			versions = append(versions, release.Version)
		}

		entries[name] = versions
	}

	return entries, nil
}
