package registry

import (
	"context"
	"errors"
	"fmt"

	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
)

// Cache serves artifacts from the cache, which is filled by a Service. The
// versions of an artifact are read from the Service, which caches their sizes.
type Cache struct {
	service   *Service
	artifacts *cache.Collection[Artifact]
	// changes notifies subscribers once published versions were cached.
	changes *pubsub.Broker[struct{}]
}

// NewCache creates a cache of the artifacts of service.
func NewCache(service *Service, opts cache.Options) *Cache {
	return &Cache{
		service: service,
		changes: pubsub.NewBroker[struct{}](),
		artifacts: cache.NewCollection(opts, cache.Artifacts,
			func(ctx context.Context) ([]Artifact, string, error) {
				list, err := service.List(ctx)

				return list.Items, list.Metadata.ResourceVersion, err
			},
			func(resource Artifact) (string, string) { return "", resource.Metadata.Name },
		),
	}
}

// Warm fills the cache.
func (c *Cache) Warm(ctx context.Context) error {
	return c.artifacts.Warm(ctx) //nolint:wrapcheck // The cache adds the context.
}

// List returns all artifacts.
func (c *Cache) List(ctx context.Context) (ArtifactList, error) {
	items, state, err := c.artifacts.List(ctx, "")
	if err != nil {
		return ArtifactList{}, err //nolint:wrapcheck // The cache adds the context.
	}

	return ArtifactList{
		APIVersion: meta.APIVersion,
		Kind:       KindArtifactList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      items,
	}, nil
}

// Versions returns all tagged versions of an artifact with their size.
func (c *Cache) Versions(ctx context.Context, name string) (ArtifactVersionList, error) {
	return c.service.Versions(ctx, name)
}

// Get returns a single artifact.
func (c *Cache) Get(ctx context.Context, name string) (Artifact, error) {
	resource, _, err := c.artifacts.Get(ctx, "", name)
	if errors.Is(err, cache.ErrNotFound) {
		return Artifact{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	return resource, err //nolint:wrapcheck // The cache adds the context.
}
