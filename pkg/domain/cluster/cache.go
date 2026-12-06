package cluster

import (
	"context"
	"errors"
	"fmt"

	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// Cache serves clusters from the cache, which is filled by a Service.
type Cache struct {
	clusters *cache.Collection[Cluster]
}

// NewCache creates a cache of the clusters of service.
func NewCache(service *Service, opts cache.Options) *Cache {
	return &Cache{
		clusters: cache.NewCollection(opts, cache.Clusters,
			func(ctx context.Context) ([]Cluster, string, error) {
				list, err := service.List(ctx)

				return list.Items, list.Metadata.ResourceVersion, err
			},
			func(resource Cluster) (string, string) { return "", resource.Metadata.Name },
		),
	}
}

// Warm fills the cache.
func (c *Cache) Warm(ctx context.Context) error {
	return c.clusters.Warm(ctx) //nolint:wrapcheck // The cache adds the context.
}

// List returns all clusters.
func (c *Cache) List(ctx context.Context) (ClusterList, error) {
	items, state, err := c.clusters.List(ctx, "")
	if err != nil {
		return ClusterList{}, err //nolint:wrapcheck // The cache adds the context.
	}

	return ClusterList{
		APIVersion: meta.APIVersion,
		Kind:       KindClusterList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      items,
	}, nil
}

// Get returns a single cluster.
func (c *Cache) Get(ctx context.Context, name string) (Cluster, error) {
	resource, _, err := c.clusters.Get(ctx, "", name)
	if errors.Is(err, cache.ErrNotFound) {
		return Cluster{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	return resource, err //nolint:wrapcheck // The cache adds the context.
}
