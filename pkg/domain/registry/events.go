package registry

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

const (
	// EventArtifactPublished is published when a version of an artifact of
	// the repository was pushed or tagged. Its subject is the name of the
	// artifact and its data is the ArtifactVersion, without its size.
	EventArtifactPublished = eventbus.TypePrefix + "artifact.published.v1"
	// EventSource is the source of all artifact events.
	EventSource = "/api/v1/artifacts"

	// awaitInterval is how often AwaitRefresh checks whether the artifacts
	// were refreshed.
	awaitInterval = 500 * time.Millisecond
)

// NewPublishedEvent creates the event of a published version of an
// artifact. Its ID is derived from the artifact, digest and tag, so that the
// registry_package and the package webhooks of the same push yield the same
// event. receivedAt is when the publication
// became known, which the refresh of the artifacts is compared with.
func NewPublishedEvent(name string, version ArtifactVersion, receivedAt time.Time) (event.Event, error) {
	id := name + "@" + version.Digest
	if len(version.Tags) > 0 {
		id += ":" + strings.Join(version.Tags, ",")
	}

	evt, err := eventbus.New(EventArtifactPublished, EventSource, id, name, receivedAt, version)
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create artifact event: %w", err)
	}

	return evt, nil
}

// packagePayload holds the fields of GitHub's registry_package and package
// events, which only differ in the name of the package field.
type packagePayload struct {
	Action          string           `json:"action"`
	RegistryPackage *packageResource `json:"registry_package"` //nolint:tagliatelle // Defined by the GitHub API.
	Package         *packageResource `json:"package"`
	Repository      struct {
		FullName string `json:"full_name"` //nolint:tagliatelle // Defined by the GitHub API.
	} `json:"repository"`
}

// packageResource is a package with the version that was published.
type packageResource struct {
	Name           string `json:"name"`
	PackageType    string `json:"package_type"` //nolint:tagliatelle // Defined by the GitHub API.
	PackageVersion struct {
		Version           string    `json:"version"`
		CreatedAt         time.Time `json:"created_at"` //nolint:tagliatelle // Defined by the GitHub API.
		ContainerMetadata struct {
			Tag struct {
				Name   string `json:"name"`
				Digest string `json:"digest"`
			} `json:"tag"`
		} `json:"container_metadata"` //nolint:tagliatelle // Defined by the GitHub API.
	} `json:"package_version"` //nolint:tagliatelle // Defined by the GitHub API.
}

// PackageConverter converts GitHub's registry_package and package events of
// the container packages linked to the repository at repositoryURL into
// artifact events. Other packages, repositories and actions are ignored.
func PackageConverter(repositoryURL string) (webhook.Converter, error) {
	owner, repo, err := gitHubRepository(repositoryURL)
	if err != nil {
		return nil, err
	}

	return func(_ context.Context, delivery webhook.Delivery) ([]event.Event, error) {
		var payload packagePayload

		err := json.Unmarshal(delivery.Payload, &payload)
		if err != nil {
			return nil, fmt.Errorf("failed to decode package: %w", err)
		}

		pkg := payload.RegistryPackage
		if pkg == nil {
			pkg = payload.Package
		}

		if pkg == nil || !published(payload.Action) || !strings.EqualFold(pkg.PackageType, packageType) ||
			!strings.EqualFold(payload.Repository.FullName, owner+"/"+repo) {
			return nil, nil
		}

		return publishedEvents(pkg, delivery.ReceivedAt)
	}, nil
}

// published reports whether a package action published a version or tag.
func published(action string) bool {
	return action == "published" || action == "updated"
}

// publishedEvents returns the event of the version of a package.
func publishedEvents(pkg *packageResource, receivedAt time.Time) ([]event.Event, error) {
	// Names of nested packages, such as images/up, may be escaped.
	name, err := url.PathUnescape(pkg.Name)
	if err != nil {
		name = pkg.Name
	}

	version := pkg.PackageVersion
	tag := version.ContainerMetadata.Tag

	artifactVersion := ArtifactVersion{
		Digest:    cmp.Or(version.Version, tag.Digest),
		Tags:      []string{},
		CreatedAt: version.CreatedAt,
	}
	if tag.Name != "" {
		artifactVersion.Tags = append(artifactVersion.Tags, tag.Name)
	}

	evt, err := NewPublishedEvent(name, artifactVersion, receivedAt)
	if err != nil {
		return nil, err
	}

	return []event.Event{evt}, nil
}

// Refresh rebuilds the artifacts unless they were refreshed after since, the
// time a version was published. It reports whether it refreshed them.
func (c *Cache) Refresh(ctx context.Context, since time.Time) (bool, error) {
	return c.artifacts.Refresh(ctx, since) //nolint:wrapcheck // The cache adds the context.
}

// AwaitRefresh waits until the artifacts were refreshed after since, by any
// replica, and then notifies the subscribers, so that the pages showing them
// are rendered again.
func (c *Cache) AwaitRefresh(ctx context.Context, since time.Time) error {
	ticker := time.NewTicker(awaitInterval)
	defer ticker.Stop()

	for {
		fresh, err := c.artifacts.RefreshedSince(ctx, since)
		if err != nil {
			return err //nolint:wrapcheck // The cache adds the context.
		}

		if fresh {
			c.changes.Publish(struct{}{})

			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("failed to await refresh of artifacts: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// Subscribe notifies the subscriber whenever the artifacts were refreshed
// because a version was published. The returned function cancels the
// subscription.
func (c *Cache) Subscribe() (<-chan struct{}, func()) {
	return c.changes.Subscribe()
}

// Subscribe implements Watcher. Without the GitHub App, artifacts never
// change; the returned channel never fires.
func (Unconfigured) Subscribe() (<-chan struct{}, func()) {
	return nil, func() {}
}
