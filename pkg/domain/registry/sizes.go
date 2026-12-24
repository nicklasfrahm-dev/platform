package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// DefaultRegistryURL is the GitHub Container Registry.
	DefaultRegistryURL = "https://" + Host
	// unknownPlatform marks the attestations in the index of an image.
	unknownPlatform = "unknown"
	// manifestTypes are the manifests the registry may return for a digest.
	manifestTypes = "application/vnd.oci.image.index.v1+json, " +
		"application/vnd.oci.image.manifest.v1+json, " +
		"application/vnd.docker.distribution.manifest.list.v2+json, " +
		"application/vnd.docker.distribution.manifest.v2+json"
)

// errRegistry is returned if the registry answers with an unexpected status.
var errRegistry = errors.New("registry request failed")

// descriptor references content in a registry.
type descriptor struct {
	Digest   string    `json:"digest"`
	Size     int64     `json:"size"`
	Platform *platform `json:"platform"`
}

// platform is the platform of an image, as in an image index or the config
// of an image.
type platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
}

// manifest is an image manifest or, if it has manifests, an image index.
type manifest struct {
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
	Manifests []descriptor `json:"manifests"`
}

// Platform is the image of a platform of an artifact.
type Platform struct {
	// Digest is the digest of the image.
	Digest       string
	OS           string
	Architecture string
	Variant      string
}

// String returns the platform, such as linux/arm64/v8.
func (p Platform) String() string {
	return strings.Join(slices.DeleteFunc([]string{p.OS, p.Architecture, p.Variant}, func(part string) bool {
		return part == ""
	}), "/")
}

// Blob is content stored in a registry, such as a layer of an image.
type Blob struct {
	Digest string
	Size   int64
}

// Sizes looks up the blobs and thereby the size of artifacts in an OCI
// registry, which anonymously serves public repositories. Blobs are cached
// forever, as the content of a digest never changes.
type Sizes struct {
	baseURL string
	client  *http.Client

	mu        sync.Mutex
	blobs     map[string][]Blob
	children  map[string][]string
	platforms map[string][]Platform
	tokens    map[string]string
}

// NewSizes creates a client for the registry at baseURL, such as
// https://ghcr.io.
func NewSizes(baseURL string) *Sizes {
	return &Sizes{
		baseURL:   strings.TrimSuffix(baseURL, "/"),
		client:    telemetry.NewHTTPClient(requestTimeout),
		blobs:     make(map[string][]Blob),
		children:  make(map[string][]string),
		platforms: make(map[string][]Platform),
		tokens:    make(map[string]string),
	}
}

// Children returns the digests of the manifests that the artifact with the
// given digest references, such as the platforms and attestations of a
// multi-platform image. Other artifacts have none.
func (s *Sizes) Children(ctx context.Context, repository, digest string) ([]string, error) {
	s.mu.Lock()
	children, cached := s.children[digest]
	s.mu.Unlock()

	if cached {
		return children, nil
	}

	var content manifest

	err := s.get(ctx, repository, "/manifests/"+digest, &content)
	if err != nil {
		return nil, err
	}

	children = make([]string, 0, len(content.Manifests))
	for _, child := range content.Manifests {
		children = append(children, child.Digest)
	}

	s.mu.Lock()
	s.children[digest] = children
	s.mu.Unlock()

	return children, nil
}

// Blobs returns the distinct blobs of the artifact with the given digest in a
// repository of the registry, such as nicklasfrahm-dev/images/up: its config
// and layers or, for a multi-platform image, those of its platforms.
// Attestations are left out. The sum of their sizes is the compressed size of
// the artifact.
func (s *Sizes) Blobs(ctx context.Context, repository, digest string) ([]Blob, error) {
	s.mu.Lock()
	blobs, cached := s.blobs[digest]
	s.mu.Unlock()

	if cached {
		return blobs, nil
	}

	var content manifest

	err := s.get(ctx, repository, "/manifests/"+digest, &content)
	if err != nil {
		return nil, err
	}

	if len(content.Manifests) == 0 {
		blobs = append(blobs, Blob{Digest: content.Config.Digest, Size: content.Config.Size})
		for _, layer := range content.Layers {
			blobs = append(blobs, Blob{Digest: layer.Digest, Size: layer.Size})
		}
	}

	for _, platform := range content.Manifests {
		if platform.Platform != nil && platform.Platform.OS == unknownPlatform {
			continue
		}

		platformBlobs, err := s.Blobs(ctx, repository, platform.Digest)
		if err != nil {
			return nil, err
		}

		blobs = append(blobs, platformBlobs...)
	}

	blobs = distinct(blobs)

	s.mu.Lock()
	s.blobs[digest] = blobs
	s.mu.Unlock()

	return blobs, nil
}

// Platforms returns the images of the platforms of the artifact with the
// given digest in a repository of the registry: those of a multi-platform
// image without its attestations, or the artifact itself, whose platform is
// read from its config. They are cached forever, like blobs.
func (s *Sizes) Platforms(ctx context.Context, repository, digest string) ([]Platform, error) {
	s.mu.Lock()
	platforms, cached := s.platforms[digest]
	s.mu.Unlock()

	if cached {
		return platforms, nil
	}

	var content manifest

	err := s.get(ctx, repository, "/manifests/"+digest, &content)
	if err != nil {
		return nil, err
	}

	if len(content.Manifests) == 0 {
		var config platform

		err = s.get(ctx, repository, "/blobs/"+content.Config.Digest, &config)
		if err != nil {
			return nil, err
		}

		platforms = []Platform{{Digest: digest, OS: config.OS, Architecture: config.Architecture, Variant: config.Variant}}
	}

	for _, image := range content.Manifests {
		if image.Platform == nil || image.Platform.OS == unknownPlatform {
			continue
		}

		platforms = append(platforms, Platform{
			Digest:       image.Digest,
			OS:           image.Platform.OS,
			Architecture: image.Platform.Architecture,
			Variant:      image.Platform.Variant,
		})
	}

	s.mu.Lock()
	s.platforms[digest] = platforms
	s.mu.Unlock()

	return platforms, nil
}

// distinct returns each blob once, in the order they first appear.
func distinct(blobs []Blob) []Blob {
	seen := make(map[string]bool, len(blobs))
	unique := make([]Blob, 0, len(blobs))

	for _, blob := range blobs {
		if !seen[blob.Digest] {
			seen[blob.Digest] = true

			unique = append(unique, blob)
		}
	}

	return unique
}

// size returns the total size of blobs.
func size(blobs []Blob) int64 {
	var total int64
	for _, blob := range blobs {
		total += blob.Size
	}

	return total
}

// get reads JSON from a repository of the registry. Tokens expire, so a
// rejected token is replaced once.
func (s *Sizes) get(ctx context.Context, repository, path string, target any) error {
	resp, err := s.request(ctx, repository, path)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()

		s.mu.Lock()
		delete(s.tokens, repository)
		s.mu.Unlock()

		resp, err = s.request(ctx, repository, path)
	}

	if err != nil {
		return err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: unexpected status %s for %s", errRegistry, resp.Status, resp.Request.URL.Path)
	}

	err = json.NewDecoder(resp.Body).Decode(target)
	if err != nil {
		return fmt.Errorf("failed to decode %s: %w", resp.Request.URL.Path, err)
	}

	return nil
}

func (s *Sizes) request(ctx context.Context, repository, path string) (*http.Response, error) {
	token, err := s.token(ctx, repository)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+"/v2/"+repository+path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", manifestTypes)
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to request %s: %w", req.URL.Path, err)
	}

	return resp, nil
}

// token returns an anonymous pull token for a repository.
func (s *Sizes) token(ctx context.Context, repository string) (string, error) {
	s.mu.Lock()
	token, cached := s.tokens[repository]
	s.mu.Unlock()

	if cached {
		return token, nil
	}

	query := url.Values{"scope": {"repository:" + repository + ":pull"}}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+"/token?"+query.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to request token for %s: %w", repository, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: unexpected status %s for the token of %s", errRegistry, resp.Status, repository)
	}

	var body struct {
		Token string `json:"token"`
	}

	err = json.NewDecoder(resp.Body).Decode(&body)
	if err != nil {
		return "", fmt.Errorf("failed to decode token for %s: %w", repository, err)
	}

	s.mu.Lock()
	s.tokens[repository] = body.Token
	s.mu.Unlock()

	return body.Token, nil
}
