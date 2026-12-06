package machine

import (
	"context"
	"errors"
	"fmt"

	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// Cache serves machines from the cache, which is filled by a Service.
type Cache struct {
	machines *cache.Collection[Machine]
}

// NewCache creates a cache of the machines of service.
func NewCache(service *Service, opts cache.Options) *Cache {
	return &Cache{
		machines: cache.NewCollection(opts, cache.Machines,
			func(ctx context.Context) ([]Machine, string, error) {
				list, err := service.List(ctx)

				return list.Items, list.Metadata.ResourceVersion, err
			},
			func(resource Machine) (string, string) { return "", resource.Metadata.Name },
		),
	}
}

// Warm fills the cache.
func (c *Cache) Warm(ctx context.Context) error {
	return c.machines.Warm(ctx) //nolint:wrapcheck // The cache adds the context.
}

// List returns all machines.
func (c *Cache) List(ctx context.Context) (MachineList, error) {
	items, state, err := c.machines.List(ctx, "")
	if err != nil {
		return MachineList{}, err //nolint:wrapcheck // The cache adds the context.
	}

	return MachineList{
		APIVersion: meta.APIVersion,
		Kind:       KindMachineList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      items,
	}, nil
}

// Get returns a single machine.
func (c *Cache) Get(ctx context.Context, name string) (Machine, error) {
	resource, _, err := c.machines.Get(ctx, "", name)
	if errors.Is(err, cache.ErrNotFound) {
		return Machine{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	return resource, err //nolint:wrapcheck // The cache adds the context.
}
