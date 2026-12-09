// Package registry implements the registry domain: the OCI artifacts in the
// GitHub Container Registry that are linked to the configuration repository.
package registry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"golang.org/x/sync/errgroup"
)

const (
	// KindArtifact is the kind of artifact resources.
	KindArtifact = "Artifact"
	// KindArtifactList is the kind of lists of artifacts.
	KindArtifactList = "ArtifactList"
	// KindArtifactVersionList is the kind of lists of versions of an artifact.
	KindArtifactVersionList = "ArtifactVersionList"

	// Host is the registry that serves the packages of GitHub.
	Host = "ghcr.io"
	// maxVersions is the number of tagged versions kept per artifact.
	maxVersions = 10
)

// ErrNotFound is returned if an artifact does not exist.
var ErrNotFound = errors.New("artifact not found")

// BlobSource looks up the distinct blobs of artifacts in the registry, which
// add up to their size.
type BlobSource interface {
	Blobs(ctx context.Context, repository, digest string) ([]Blob, error)
}

// Service provides read access to artifacts.
type Service struct {
	repo  *Repository
	blobs BlobSource
}

// NewService creates a service backed by repo that looks up the size of
// versions in blobs.
func NewService(repo *Repository, blobs BlobSource) *Service {
	return &Service{repo: repo, blobs: blobs}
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

	s.latestSizes(ctx, state, artifacts)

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

// Versions returns all tagged versions of an artifact with their size, newest
// first, and the size of all of them, which counts blobs that versions share
// once. Sizes that cannot be looked up are omitted.
func (s *Service) Versions(ctx context.Context, name string) (ArtifactVersionList, error) {
	state, err := s.repo.Versions(ctx, name)
	if err != nil {
		return ArtifactVersionList{}, err
	}

	versions := tagged(state.Versions)
	repository := strings.ToLower(state.Owner) + "/" + name

	requests := make([]blobRequest, len(versions))
	for i, version := range versions {
		requests[i] = blobRequest{repository: repository, digest: version.Digest}
	}

	blobs := s.lookupBlobs(ctx, requests)

	var all []Blob

	for i := range versions {
		versions[i].Size = size(blobs[i])
		all = append(all, blobs[i]...)
	}

	return ArtifactVersionList{
		APIVersion: meta.APIVersion,
		Kind:       KindArtifactVersionList,
		Metadata:   meta.List(state.Revision.Commit),
		TotalSize:  size(distinct(all)),
		Items:      versions,
	}, nil
}

// latestSizes sets the size of the latest version of artifacts, which are
// built from the packages of state in the same order.
func (s *Service) latestSizes(ctx context.Context, state *State, artifacts []Artifact) {
	requests := make([]blobRequest, len(artifacts))

	for i, pkg := range state.Packages {
		requests[i] = blobRequest{
			repository: strings.ToLower(state.Owner) + "/" + pkg.Name,
			digest:     taggedWith(pkg.Versions, artifacts[i].Status.LatestVersion),
		}
	}

	for i, blobs := range s.lookupBlobs(ctx, requests) {
		artifacts[i].Status.LatestSize = size(blobs)
	}
}

// blobRequest identifies an artifact in the registry.
type blobRequest struct {
	repository string
	digest     string
}

// lookupBlobs looks up the blobs of artifacts concurrently. Requests without
// a digest and blobs that cannot be looked up are skipped.
func (s *Service) lookupBlobs(ctx context.Context, requests []blobRequest) [][]Blob {
	blobs := make([][]Blob, len(requests))

	var group errgroup.Group

	group.SetLimit(lookups)

	for index, request := range requests {
		if request.digest == "" {
			continue
		}

		group.Go(func() error {
			blobs[index], _ = s.blobs.Blobs(ctx, request.repository, request.digest)

			return nil
		})
	}

	_ = group.Wait()

	return blobs
}

// taggedWith returns the digest of the version with a tag, or an empty
// string if there is none.
func taggedWith(versions []Version, tag string) string {
	if tag == "" {
		return ""
	}

	for _, version := range versions {
		if slices.Contains(version.Metadata.Container.Tags, tag) {
			return version.Name
		}
	}

	return ""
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

// Versions implements Reader.
func (Unconfigured) Versions(context.Context, string) (ArtifactVersionList, error) {
	return ArtifactVersionList{}, ErrNotConfigured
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
			Versions:      latestVersions(pkg.Versions),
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

// latestVersions returns the newest versions that have tags, newest first.
func latestVersions(versions []Version) []ArtifactVersion {
	versionsWithTags := tagged(versions)

	return versionsWithTags[:min(len(versionsWithTags), maxVersions)]
}

// referrerTag matches the tags that attach attestations and signatures to
// the version with the digest in the tag, such as sha256-<hash> or
// sha256-<hash>.sig, as registries without the referrers API require.
var referrerTag = regexp.MustCompile(`^sha256-[0-9a-f]{64}(\.[a-z]+)?$`)

// tagged returns the versions that have tags, newest first. Referrer tags
// are left out, as they are not releases.
func tagged(versions []Version) []ArtifactVersion {
	tagged := make([]ArtifactVersion, 0, len(versions))

	for _, version := range versions {
		tags := slices.DeleteFunc(slices.Clone(version.Metadata.Container.Tags), referrerTag.MatchString)
		if len(tags) == 0 {
			continue
		}

		tagged = append(tagged, ArtifactVersion{
			Digest:    version.Name,
			Tags:      tags,
			CreatedAt: version.CreatedAt,
		})
	}

	slices.SortStableFunc(tagged, func(a, b ArtifactVersion) int {
		return b.CreatedAt.Compare(a.CreatedAt)
	})

	return tagged
}
