// Package registry implements the registry domain: the OCI artifacts in the
// GitHub Container Registry that are linked to the configuration repository.
package registry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	// KindArtifact is the kind of artifact resources.
	KindArtifact = "Artifact"
	// KindArtifactList is the kind of lists of artifacts.
	KindArtifactList = "ArtifactList"

	// Host is the registry that serves the packages of GitHub.
	Host = "ghcr.io"
	// maxVersions is the number of tagged versions kept per artifact.
	maxVersions = 10
)

// ErrNotFound is returned if an artifact does not exist.
var ErrNotFound = errors.New("artifact not found")

// Service provides read access to artifacts.
type Service struct {
	repo *Repository
}

// NewService creates a service backed by repo.
func NewService(repo *Repository) *Service {
	return &Service{repo: repo}
}

// List returns all artifacts sorted by name.
func (s *Service) List(ctx context.Context) (ArtifactList, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return ArtifactList{}, err
	}

	artifacts := make([]Artifact, 0, len(state.Packages))
	for _, pkg := range state.Packages {
		artifacts = append(artifacts, newArtifact(state, pkg))
	}

	slices.SortFunc(artifacts, func(a, b Artifact) int {
		return cmp.Compare(a.Metadata.Name, b.Metadata.Name)
	})

	return ArtifactList{
		APIVersion: meta.APIVersion,
		Kind:       KindArtifactList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      artifacts,
	}, nil
}

// Get returns a single artifact.
func (s *Service) Get(ctx context.Context, name string) (Artifact, error) {
	list, err := s.List(ctx)
	if err != nil {
		return Artifact{}, err
	}

	for _, artifact := range list.Items {
		if artifact.Metadata.Name == name {
			return artifact, nil
		}
	}

	return Artifact{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Unconfigured serves no artifacts because there are no credentials for the
// GitHub API.
type Unconfigured struct{}

// List implements Reader.
func (Unconfigured) List(context.Context) (ArtifactList, error) {
	return ArtifactList{}, ErrNotConfigured
}

// Get implements Reader.
func (Unconfigured) Get(context.Context, string) (Artifact, error) {
	return Artifact{}, ErrNotConfigured
}

func newArtifact(state *State, pkg Package) Artifact {
	return Artifact{
		APIVersion: meta.APIVersion,
		Kind:       KindArtifact,
		Metadata:   meta.Object(pkg.Name, state.Revision.Commit),
		Spec: ArtifactSpec{
			Reference:  Host + "/" + strings.ToLower(state.Owner) + "/" + pkg.Name,
			Repository: state.Repository,
		},
		Status: ArtifactStatus{
			Visibility:    pkg.Visibility,
			URL:           pkg.HTMLURL,
			CreatedAt:     pkg.CreatedAt,
			UpdatedAt:     pkg.UpdatedAt,
			LatestVersion: latestVersion(pkg.Versions),
			Versions:      taggedVersions(pkg.Versions),
		},
	}
}

// latestVersion returns the highest tag that is a stable semantic version.
// The newest version is not necessarily the latest release, as tools like
// Artifact Hub push metadata under tags such as artifacthub.io.
func latestVersion(versions []Version) string {
	var tags []string
	for _, version := range versions {
		tags = append(tags, version.Metadata.Container.Tags...)
	}

	latest, _ := helmrepo.LatestStable(tags)

	return latest
}

// taggedVersions returns the newest versions that have tags, newest first.
func taggedVersions(versions []Version) []ArtifactVersion {
	tagged := make([]ArtifactVersion, 0, min(len(versions), maxVersions))

	for _, version := range versions {
		if len(version.Metadata.Container.Tags) == 0 {
			continue
		}

		tagged = append(tagged, ArtifactVersion{
			Digest:    version.Name,
			Tags:      version.Metadata.Container.Tags,
			CreatedAt: version.CreatedAt,
		})
	}

	slices.SortStableFunc(tagged, func(a, b ArtifactVersion) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})

	return tagged[:min(len(tagged), maxVersions)]
}
