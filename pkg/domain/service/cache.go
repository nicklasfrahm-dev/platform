package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// Cache serves services and their instances from the cache, which is filled
// by a Service.
type Cache struct {
	services  *cache.Collection[Resource]
	instances *cache.Collection[Instance]
}

// NewCache creates a cache of the services and instances of service.
func NewCache(service *Service, opts cache.Options) *Cache {
	return &Cache{
		services: cache.NewCollection(opts, cache.Services,
			func(ctx context.Context) ([]Resource, string, error) {
				list, err := service.List(ctx)

				return list.Items, list.Metadata.ResourceVersion, err
			},
			func(resource Resource) (string, string) { return "", resource.Metadata.Name },
		),
		instances: cache.NewCollection(opts, cache.Instances,
			func(ctx context.Context) ([]Instance, string, error) {
				list, err := service.AllInstances(ctx)

				return list.Items, list.Metadata.ResourceVersion, err
			},
			func(instance Instance) (string, string) { return instance.Spec.Service, instance.Metadata.Name },
		),
	}
}

// Warm fills the cache.
func (c *Cache) Warm(ctx context.Context) error {
	return errors.Join(c.services.Warm(ctx), c.instances.Warm(ctx))
}

// List returns all services sorted by name.
func (c *Cache) List(ctx context.Context) (ServiceList, error) {
	items, state, err := c.services.List(ctx, "")
	if err != nil {
		return ServiceList{}, err //nolint:wrapcheck // The cache adds the context.
	}

	return ServiceList{
		APIVersion: meta.APIVersion,
		Kind:       KindServiceList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      items,
	}, nil
}

// Get returns a single service.
func (c *Cache) Get(ctx context.Context, name string) (Resource, error) {
	resource, _, err := c.services.Get(ctx, "", name)
	if errors.Is(err, cache.ErrNotFound) {
		return Resource{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	return resource, err //nolint:wrapcheck // The cache adds the context.
}

// Instances returns the instances of a service sorted by cluster and tenant.
func (c *Cache) Instances(ctx context.Context, name string) (InstanceList, error) {
	_, err := c.Get(ctx, name)
	if err != nil {
		return InstanceList{}, err
	}

	items, state, err := c.instances.List(ctx, name)
	if err != nil {
		return InstanceList{}, err //nolint:wrapcheck // The cache adds the context.
	}

	return InstanceList{
		APIVersion: meta.APIVersion,
		Kind:       KindInstanceList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      items,
	}, nil
}

// AllInstances returns the instances of all services sorted by service,
// cluster and tenant.
func (c *Cache) AllInstances(ctx context.Context) (InstanceList, error) {
	items, state, err := c.instances.ListAll(ctx)
	if err != nil {
		return InstanceList{}, err //nolint:wrapcheck // The cache adds the context.
	}

	return InstanceList{
		APIVersion: meta.APIVersion,
		Kind:       KindInstanceList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      items,
	}, nil
}
