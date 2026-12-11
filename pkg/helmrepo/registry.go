// Package helmrepo resolves the latest versions of charts published in Helm
// repositories. Drivers implement the protocols of the different kinds of
// repositories and are selected by the URL scheme of a repository.
package helmrepo

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
	"golang.org/x/sync/singleflight"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// DefaultTTL is how long resolved versions are cached.
	DefaultTTL = time.Hour
	// errorTTL is how long failed lookups are cached to avoid hammering
	// repositories that are down.
	errorTTL = 5 * time.Minute
	// requestTimeout bounds every request to a repository.
	requestTimeout = 30 * time.Second
)

var (
	// ErrUnsupportedScheme is returned if no driver handles a repository's scheme.
	ErrUnsupportedScheme = errors.New("unsupported repository scheme")
	// ErrNotFound is returned if a repository does not contain a chart.
	ErrNotFound = errors.New("chart not found in repository")
	// ErrNoRelease is returned if a chart has no stable release.
	ErrNoRelease = errors.New("chart has no stable release")
	// ErrRequest is returned if a repository answers with an unexpected status.
	ErrRequest = errors.New("repository request failed")
)

// Driver lists the versions of charts in one kind of repository.
type Driver interface {
	// Versions returns all published versions of a chart.
	Versions(ctx context.Context, repository *url.URL, chart string) ([]string, error)
}

type result struct {
	version   string
	err       error
	fetchedAt time.Time
}

// Registry selects drivers by URL scheme and caches their results.
type Registry struct {
	drivers map[string]Driver
	ttl     time.Duration
	now     func() time.Time
	group   singleflight.Group

	mu    sync.Mutex
	cache map[string]result
}

// NewRegistry creates a registry without drivers.
func NewRegistry(ttl time.Duration) *Registry {
	return &Registry{
		drivers: make(map[string]Driver),
		ttl:     ttl,
		now:     time.Now,
		cache:   make(map[string]result),
	}
}

// NewDefaultRegistry creates a registry for classic Helm repositories served
// via HTTP(S) and for OCI registries.
func NewDefaultRegistry(ttl time.Duration) *Registry {
	client := telemetry.NewHTTPClient(requestTimeout)
	index := NewIndexDriver(client)

	registry := NewRegistry(ttl)
	registry.Register("https", index)
	registry.Register("http", index)
	registry.Register("oci", NewOCIDriver(client))

	return registry
}

// Register makes driver handle repositories with the given URL scheme.
func (r *Registry) Register(scheme string, driver Driver) {
	r.drivers[scheme] = driver
}

// Latest returns the latest stable version of a chart in a repository.
func (r *Registry) Latest(ctx context.Context, repository, chart string) (string, error) {
	key := repository + "\x00" + chart

	r.mu.Lock()
	cached, ok := r.cache[key]
	r.mu.Unlock()

	if ok && r.fresh(cached) {
		return cached.version, cached.err
	}

	value, _, _ := r.group.Do(key, func() (any, error) {
		version, err := r.resolve(ctx, repository, chart)
		entry := result{version: version, err: err, fetchedAt: r.now()}

		r.mu.Lock()
		r.cache[key] = entry
		r.mu.Unlock()

		return entry, nil
	})

	entry, _ := value.(result)

	return entry.version, entry.err
}

func (r *Registry) fresh(entry result) bool {
	ttl := r.ttl
	if entry.err != nil {
		ttl = min(ttl, errorTTL)
	}

	return r.now().Sub(entry.fetchedAt) < ttl
}

func (r *Registry) resolve(ctx context.Context, repository, chart string) (string, error) {
	parsed, err := url.Parse(strings.TrimSuffix(repository, "/"))
	if err != nil {
		return "", fmt.Errorf("invalid repository %q: %w", repository, err)
	}

	driver, registered := r.drivers[parsed.Scheme]
	if !registered {
		return "", fmt.Errorf("%w: %q", ErrUnsupportedScheme, parsed.Scheme)
	}

	versions, err := driver.Versions(ctx, parsed, chart)
	if err != nil {
		return "", err //nolint:wrapcheck // Drivers already describe the failure.
	}

	latest, found := LatestStable(versions)
	if !found {
		return "", fmt.Errorf("%w: %s", ErrNoRelease, chart)
	}

	return latest, nil
}

// LatestStable returns the highest version that is valid semantic versioning
// and not a pre-release.
func LatestStable(versions []string) (string, bool) {
	best, bestCanonical := "", ""

	for _, version := range versions {
		canonical := canonical(version)
		if !semver.IsValid(canonical) || semver.Prerelease(canonical) != "" {
			continue
		}

		if best == "" || semver.Compare(canonical, bestCanonical) > 0 {
			best, bestCanonical = version, canonical
		}
	}

	return best, best != ""
}

// Newer reports whether candidate is a higher version than current. Versions
// that are not valid semantic versioning, such as ranges, are never newer.
func Newer(candidate, current string) bool {
	candidate, current = canonical(candidate), canonical(current)
	if !semver.IsValid(candidate) || !semver.IsValid(current) {
		return false
	}

	return semver.Compare(candidate, current) > 0
}

// Valid reports whether version is valid semantic versioning, including
// pre-releases, such as 1.2.0 or v1.2.0-rc.1, unlike tags such as latest.
func Valid(version string) bool {
	return semver.IsValid(canonical(version))
}

// canonical converts a chart version into the form expected by semver.
// OCI tags replace the "+" of build metadata with "_".
func canonical(version string) string {
	return "v" + strings.ReplaceAll(strings.TrimPrefix(version, "v"), "_", "+")
}
