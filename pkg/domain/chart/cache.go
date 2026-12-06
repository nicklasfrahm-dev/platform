package chart

import (
	"context"
	"errors"
	"fmt"

	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// Cache serves charts from the cache, which is filled by a Service.
type Cache struct {
	charts *cache.Collection[Chart]
}

// NewCache creates a cache of the charts of service.
func NewCache(service *Service, opts cache.Options) *Cache {
	return &Cache{
		charts: cache.NewCollection(opts, cache.Charts,
			func(ctx context.Context) ([]Chart, string, error) {
				list, err := service.List(ctx)

				return list.Items, list.Metadata.ResourceVersion, err
			},
			func(resource Chart) (string, string) { return "", resource.Metadata.Name },
		),
	}
}

// Warm fills the cache.
func (c *Cache) Warm(ctx context.Context) error {
	return c.charts.Warm(ctx) //nolint:wrapcheck // The cache adds the context.
}

// List returns all charts.
func (c *Cache) List(ctx context.Context) (ChartList, error) {
	items, state, err := c.charts.List(ctx, "")
	if err != nil {
		return ChartList{}, err //nolint:wrapcheck // The cache adds the context.
	}

	return ChartList{
		APIVersion: meta.APIVersion,
		Kind:       KindChartList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      items,
	}, nil
}

// Get returns a single chart.
func (c *Cache) Get(ctx context.Context, name string) (Chart, error) {
	resource, _, err := c.charts.Get(ctx, "", name)
	if errors.Is(err, cache.ErrNotFound) {
		return Chart{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	return resource, err //nolint:wrapcheck // The cache adds the context.
}
