package registry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/cache"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

const (
	// eventRegistryPackage and eventPackage are the webhooks GitHub delivers
	// for a published package.
	eventRegistryPackage = "registry_package"
	eventPackage         = "package"
	// publishedDigest is the digest of the published version.
	publishedDigest = "sha256:new"
	// publishedID is the ID of the event of the published version of up.
	publishedID = upImage + "@" + publishedDigest + ":0.124.0"
)

// packagePayload returns a delivery of GitHub's registry_package or package
// event, named by field.
func packagePayload(field, action, name, packageType, repository string) string {
	return fmt.Sprintf(`{"action":%q,"repository":{"full_name":%q},%q:{"name":%q,"package_type":%q,
		"package_version":{"version":%q,"created_at":"2026-12-06T00:00:00Z",
		"container_metadata":{"tag":{"name":"0.124.0","digest":%q}}}}}`,
		action, repository, field, name, packageType, publishedDigest, publishedDigest)
}

// packageTest is a delivery and the ID of the event it must yield.
type packageTest struct {
	name, event, payload, wantID string
}

func packageTests() []packageTest {
	const repository = "nicklasfrahm-dev/platform"

	return []packageTest{
		{
			name:    "registry_package",
			event:   eventRegistryPackage,
			payload: packagePayload(eventRegistryPackage, "published", upImage, "CONTAINER", repository),
			wantID:  publishedID,
		},
		{
			name:    "package",
			event:   eventPackage,
			payload: packagePayload(eventPackage, "published", upImage, "container", repository),
			wantID:  publishedID,
		},
		{
			name:    "escaped name",
			event:   eventPackage,
			payload: packagePayload(eventPackage, "updated", "images%2Fup", "container", repository),
			wantID:  publishedID,
		},
		{
			name:    "other repository",
			event:   eventPackage,
			payload: packagePayload(eventPackage, "published", upImage, "container", "nicklasfrahm-dev/axon"),
		},
		{
			name:    "other package type",
			event:   eventPackage,
			payload: packagePayload(eventPackage, "published", "up", "npm", repository),
		},
		{
			name:    "other action",
			event:   eventRegistryPackage,
			payload: packagePayload(eventRegistryPackage, "deleted", upImage, "CONTAINER", repository),
		},
	}
}

func TestPackageConverter(t *testing.T) {
	t.Parallel()

	convert, err := registry.PackageConverter(gitURL)
	if err != nil {
		t.Fatal(err)
	}

	receivedAt := time.Date(2026, 12, 6, 0, 0, 5, 0, time.UTC)

	for _, testCase := range packageTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			events, err := convert(t.Context(), webhook.Delivery{
				Event: testCase.event, Payload: []byte(testCase.payload), ReceivedAt: receivedAt,
			})
			if err != nil {
				t.Fatal(err)
			}

			checkPublished(t, events, testCase.wantID, receivedAt)
		})
	}
}

// checkPublished checks that events hold the event of the published version
// of up with the given ID, or none without an ID.
func checkPublished(t *testing.T, events []event.Event, wantID string, receivedAt time.Time) {
	t.Helper()

	if wantID == "" {
		if len(events) != 0 {
			t.Fatalf("got events %v, want none", events)
		}

		return
	}

	if len(events) != 1 || events[0].ID() != wantID || events[0].Subject() != upImage ||
		events[0].Type() != registry.EventArtifactPublished || !events[0].Time().Equal(receivedAt) {
		t.Fatalf("got events %v, want one with ID %s at %s", events, wantID, receivedAt)
	}

	checkPublishedVersion(t, events[0])
}

// checkPublishedVersion checks that evt carries the published version.
func checkPublishedVersion(t *testing.T, evt event.Event) {
	t.Helper()

	var version registry.ArtifactVersion

	err := evt.DataAs(&version)
	if err != nil || version.Digest != publishedDigest || !slices.Equal(version.Tags, []string{"0.124.0"}) {
		t.Fatalf("got version %+v, %v, want the published version", version, err)
	}
}

// memoryStore is a cache.Store of a single unscoped table in memory.
type memoryStore struct {
	mu    sync.Mutex
	state *cache.State
	rows  []cache.Row
}

func (m *memoryStore) State(context.Context, cache.Table) (cache.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.state == nil {
		return cache.State{}, cache.ErrNotCached
	}

	return *m.state, nil
}

func (m *memoryStore) Replace(
	_ context.Context, _ cache.Table, state cache.State, rows []cache.Row,
) (cache.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.state, m.rows = &state, slices.Clone(rows)

	return state, nil
}

func (m *memoryStore) List(context.Context, cache.Table, string) (cache.State, []json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.state == nil {
		return cache.State{}, nil, cache.ErrNotCached
	}

	resources := make([]json.RawMessage, 0, len(m.rows))
	for _, row := range m.rows {
		resources = append(resources, row.Data)
	}

	return *m.state, resources, nil
}

func (m *memoryStore) Get(context.Context, cache.Table, string, string) (cache.State, json.RawMessage, error) {
	return cache.State{}, nil, cache.ErrNotFound
}

func newCache(t *testing.T) *registry.Cache {
	t.Helper()

	return registry.NewCache(newService(t, staticSource{repository: gitURL}, staticTokens{}), cache.Options{
		Store: &memoryStore{},
		Revision: func(context.Context) (cache.Revision, error) {
			return cache.Revision{Commit: revision}, nil
		},
		TTL:    cache.DefaultTTL,
		Logger: slog.New(slog.DiscardHandler),
	})
}

func TestCacheRefreshNotifies(t *testing.T) {
	t.Parallel()

	artifacts := newCache(t)
	changes, stop := artifacts.Subscribe()

	defer stop()

	published := time.Now().Add(-time.Second)

	refreshed, err := artifacts.Refresh(t.Context(), published)
	if err != nil || !refreshed {
		t.Fatalf("got %v, %v, want the artifacts to be refreshed", refreshed, err)
	}

	// Another publication of the same release is covered by the refresh.
	refreshed, err = artifacts.Refresh(t.Context(), published)
	if err != nil || refreshed {
		t.Fatalf("got %v, %v, want the refresh to be coalesced", refreshed, err)
	}

	err = artifacts.AwaitRefresh(t.Context(), published)
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-changes:
	default:
		t.Fatal("got no notification, want the pages to be rendered again")
	}
}

func TestCacheAwaitRefreshTimesOut(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	// No replica refreshes the artifacts.
	err := newCache(t).AwaitRefresh(ctx, time.Now())
	if err == nil {
		t.Fatal("got no error, want the wait to end with the context")
	}
}

func TestUnconfiguredSubscribe(t *testing.T) {
	t.Parallel()

	changes, stop := registry.Unconfigured{}.Subscribe()
	stop()

	if changes != nil {
		t.Fatal("got a channel, want none, as artifacts never change")
	}
}
