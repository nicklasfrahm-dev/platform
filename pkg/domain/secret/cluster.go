package secret

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

const (
	// KindClusterSecretBundle is the kind of the secret bundles of clusters.
	KindClusterSecretBundle = "ClusterSecretBundle"
	// ClusterEnvironment is the environment of the secret provider that
	// stores the secret bundles of all clusters.
	ClusterEnvironment = "prd"
	// ClusterSecretBundleKey is the key of the secret bundle in the folder
	// of a cluster.
	ClusterSecretBundleKey = "TALOS_SECRETS"
	// clustersFolder contains the folder of every cluster. It is no tenant,
	// so the secrets of services are never stored there.
	clustersFolder = "/clusters/"
)

// clusterNamePattern matches the names of cluster directories, so that a
// name never escapes the folder of the clusters.
var clusterNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ClusterScope returns where the secret bundle of the cluster called name is
// stored.
func ClusterScope(name string) Scope {
	return Scope{Environment: ClusterEnvironment, Path: clustersFolder + name}
}

// ValidateClusterName checks that name is the name of a cluster directory,
// such as prd-cph02.
func ValidateClusterName(name string) error {
	if !clusterNamePattern.MatchString(name) {
		return fmt.Errorf("%w: cluster name %q must consist of lower case letters, digits and dashes", ErrInvalid, name)
	}

	return nil
}

// GetClusterSecretBundle returns the secret bundle of the cluster called
// name with its value. Every read is logged with the user, if any.
func (s *Service) GetClusterSecretBundle(ctx context.Context, name string) (ClusterSecretBundle, error) {
	scope, err := s.clusterScope(name)
	if err != nil {
		return ClusterSecretBundle{}, err
	}

	entry, err := s.provider.Get(ctx, scope, ClusterSecretBundleKey)
	if err != nil {
		return ClusterSecretBundle{}, err //nolint:wrapcheck // Providers wrap their errors.
	}

	s.auditCluster(ctx, "Read cluster secret bundle", name)

	return s.newClusterSecretBundle(name, scope, entry), nil
}

// SetClusterSecretBundle stores value as the secret bundle of the cluster
// called name and returns it without its value. The bundle must be complete.
func (s *Service) SetClusterSecretBundle(ctx context.Context, name, value string) (ClusterSecretBundle, error) {
	scope, err := s.clusterScope(name)
	if err != nil {
		return ClusterSecretBundle{}, err
	}

	if len(value) > MaxValueSize {
		return ClusterSecretBundle{}, fmt.Errorf("%w: value is larger than %d bytes", ErrInvalid, MaxValueSize)
	}

	err = talos.ValidateSecretBundle([]byte(value), "")
	if err != nil {
		return ClusterSecretBundle{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	entry, err := s.provider.Set(ctx, scope, ClusterSecretBundleKey, value)
	if err != nil {
		return ClusterSecretBundle{}, err //nolint:wrapcheck // Providers wrap their errors.
	}

	s.auditCluster(ctx, "Imported cluster secret bundle", name)

	entry.Value = ""

	return s.newClusterSecretBundle(name, scope, entry), nil
}

// clusterScope validates the name of a cluster and returns where its secret
// bundle is stored.
func (s *Service) clusterScope(name string) (Scope, error) {
	if !s.Enabled() {
		return Scope{}, ErrNotConfigured
	}

	err := ValidateClusterName(name)
	if err != nil {
		return Scope{}, err
	}

	return ClusterScope(name), nil
}

// auditCluster logs an access to the secret bundle of a cluster with the
// user, but never its value.
func (s *Service) auditCluster(ctx context.Context, msg, name string) {
	attrs := []any{
		slog.String("cluster", name),
		slog.String("environment", ClusterEnvironment),
		slog.String("key", ClusterSecretBundleKey),
		slog.String("provider", s.provider.Name()),
	}

	if user, ok := auth.FromContext(ctx); ok {
		attrs = append(attrs, slog.String("subject", user.Subject), slog.String("email", user.Email))
	}

	s.logger.InfoContext(ctx, msg, attrs...)
}

func (s *Service) newClusterSecretBundle(name string, scope Scope, entry Entry) ClusterSecretBundle {
	return ClusterSecretBundle{
		APIVersion: meta.APIVersion,
		Kind:       KindClusterSecretBundle,
		Metadata:   meta.Object(name, ""),
		Spec:       ClusterSecretBundleSpec{Value: entry.Value},
		Status: ClusterSecretBundleStatus{
			Environment: scope.Environment,
			Path:        scope.Path,
			Key:         ClusterSecretBundleKey,
			Provider:    s.provider.Name(),
			Version:     entry.Version,
			UpdatedAt:   entry.UpdatedAt,
		},
	}
}
