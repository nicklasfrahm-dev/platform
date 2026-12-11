package secret

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"
)

// syncTTL is how long the secrets as last read from the provider are
// considered current, which bounds how quickly changes made in the provider
// itself are noticed.
const syncTTL = 30 * time.Second

// secretRef identifies a secret in the provider.
type secretRef struct {
	environment string
	path        string
	key         string
}

// syncedSecret is a secret as last read from the provider.
type syncedSecret struct {
	// service is the service whose folder holds the secret.
	service string
	entry   Entry
}

// change is a change of a secret that Sync noticed.
type change struct {
	eventType string
	ref       secretRef
	secret    syncedSecret
}

// Sync reads the secrets of all deployed services from the provider, the
// source of truth for secrets, once the previous read expired, and announces
// the secrets that were set or deleted since, such as in the provider's own
// interface. The events never carry values, and changes made through up
// yield the events that up already published. The first read only records
// the secrets.
func (s *Service) Sync(ctx context.Context) error {
	if !s.Enabled() {
		return nil
	}

	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	if !s.syncedAt.IsZero() && s.now().Sub(s.syncedAt) < syncTTL {
		return nil
	}

	current, listed, err := s.read(ctx)
	if err != nil {
		return err
	}

	previous := s.synced
	s.synced, s.syncedAt = current, s.now()

	if previous == nil {
		return nil
	}

	changes := diff(previous, current, listed)
	for _, noticed := range changes {
		s.logger.InfoContext(ctx, "Noticed secret change in provider",
			slog.String("type", noticed.eventType),
			slog.String("service", noticed.secret.service),
			slog.String("environment", noticed.ref.environment),
			slog.String("key", noticed.ref.key),
			slog.String("provider", s.provider.Name()),
		)

		s.changed(ctx, noticed.eventType, noticed.secret.service, noticed.ref.environment, noticed.secret.entry)
	}

	return nil
}

// read returns the secrets in the folders of all deployed services, and the
// folders, by environment and path, that were listed.
func (s *Service) read(ctx context.Context) (map[secretRef]syncedSecret, map[secretRef]bool, error) {
	instances, err := s.instances.AllInstances(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list instances: %w", err)
	}

	// The services by folder, by environment.
	folders := make(map[string]map[string]string)

	for _, instance := range instances.Items {
		environment := instance.Status.Environment
		if folders[environment] == nil {
			folders[environment] = make(map[string]string)
		}

		folders[environment]["/"+instance.Spec.Tenant+"/"+instance.Spec.Service] = instance.Spec.Service
	}

	current := make(map[secretRef]syncedSecret)
	listed := make(map[secretRef]bool)

	for _, environment := range slices.Sorted(maps.Keys(folders)) {
		entries, err := s.provider.ListAll(ctx, environment)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to list secrets of %s: %w", environment, err)
		}

		for folder, name := range folders[environment] {
			listed[secretRef{environment: environment, path: folder}] = true

			for _, entry := range entries[folder] {
				entry.Value = ""
				ref := secretRef{environment: environment, path: folder, key: entry.Key}
				current[ref] = syncedSecret{service: name, entry: entry}
			}
		}
	}

	return current, listed, nil
}

// diff returns the secrets that were set or deleted between two reads,
// sorted by environment, folder and key. Secrets of folders that were not
// listed again, such as of a service that is no longer deployed, are not
// considered deleted.
func diff(previous, current map[secretRef]syncedSecret, listed map[secretRef]bool) []change {
	var changes []change

	for ref, now := range current {
		before, ok := previous[ref]
		if !ok || before.entry.ID != now.entry.ID || before.entry.Version != now.entry.Version ||
			!before.entry.UpdatedAt.Equal(now.entry.UpdatedAt) {
			changes = append(changes, change{eventType: EventSet, ref: ref, secret: now})
		}
	}

	for ref, before := range previous {
		_, ok := current[ref]
		if !ok && listed[secretRef{environment: ref.environment, path: ref.path}] {
			changes = append(changes, change{eventType: EventDeleted, ref: ref, secret: before})
		}
	}

	slices.SortFunc(changes, func(a, b change) int {
		return cmp.Or(
			cmp.Compare(a.ref.environment, b.ref.environment),
			cmp.Compare(a.ref.path, b.ref.path),
			cmp.Compare(a.ref.key, b.ref.key),
		)
	})

	return changes
}
