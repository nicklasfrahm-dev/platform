// Package rollout rolls out the clusters that a push to the configuration
// repository changes: once the pushed commit is served, the Talos configs of
// every changed cluster whose secret bundle was imported are generated and
// applied to its nodes. Clusters without a secret bundle are left alone, so
// that they can still be managed with `up talos`.
package rollout

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

// clustersDir contains one directory per cluster.
const clustersDir = "clusters"

// SecretBundles provides the secret bundles of the clusters.
type SecretBundles interface {
	GetClusterSecretBundle(ctx context.Context, name string) (secret.ClusterSecretBundle, error)
}

// Options configure a Handler.
type Options struct {
	// Source serves the pushed commit.
	Source argocd.ConfigurationSource
	// Bundles provides the secret bundles of the clusters.
	Bundles SecretBundles
	// Dial connects to the nodes of a cluster with its talosconfig, or with
	// the Talos client if nil.
	Dial func(talosconfig *clientconfig.Config) talos.Dialer
	// PollInterval is how often a node is checked until it is ready, or the
	// default of talos.Applier if zero.
	PollInterval time.Duration
	Logger       *slog.Logger
}

// Handler rolls out the clusters that pushes change.
type Handler struct {
	opts Options
}

// NewHandler creates a handler.
func NewHandler(opts Options) *Handler {
	return &Handler{opts: opts}
}

// Handle implements eventbus.Handler. Once the pushed commit is served, it
// rolls out every cluster whose directory the push changes. A failed
// rollout is returned to be retried, which applies the configs to all nodes
// of the cluster again. That is safe, as nodes ignore configs that they
// already run.
func (h *Handler) Handle(ctx context.Context, evt event.Event) error {
	push, err := argocd.PushFromEvent(evt)
	if err != nil {
		return err //nolint:wrapcheck // The argocd package describes its errors.
	}

	_, err = h.opts.Source.Sync(ctx, configuration.Revision{
		Repository:  push.Repository,
		Branch:      push.Branch,
		Commit:      push.After,
		CommittedAt: push.CommittedAt,
	})
	if err != nil {
		return fmt.Errorf("failed to sync revision %s: %w", push.After, err)
	}

	snapshot, err := h.opts.Source.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("failed to get configuration: %w", err)
	}

	names, err := Clusters(snapshot.FS, push)
	if err != nil {
		return err
	}

	errs := make([]error, 0, len(names))

	for _, name := range names {
		err := h.rollout(ctx, snapshot, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to roll out cluster %s: %w", name, err))
		}
	}

	return errors.Join(errs...)
}

// rollout rolls out the cluster called name from snapshot if its secret
// bundle was imported.
func (h *Handler) rollout(ctx context.Context, snapshot *configuration.Snapshot, name string) error {
	logger := h.opts.Logger.With(slog.String("cluster", name), slog.String("commit", snapshot.Revision.Commit))

	src, err := fs.Sub(snapshot.FS, path.Join(clustersDir, name))
	if err != nil {
		return fmt.Errorf("failed to open cluster directory: %w", err)
	}

	_, err = fs.Stat(src, talos.MetaFile)
	if errors.Is(err, fs.ErrNotExist) {
		logger.InfoContext(ctx, "Skipped rollout of removed cluster")

		return nil
	}

	bundle, err := h.opts.Bundles.GetClusterSecretBundle(ctx, name)

	switch {
	case errors.Is(err, secret.ErrNotFound):
		logger.InfoContext(ctx, "Skipped rollout of cluster without secret bundle")

		return nil
	case errors.Is(err, secret.ErrInvalid):
		logger.WarnContext(ctx, "Skipped rollout of cluster with invalid name", slog.Any("error", err))

		return nil
	case err != nil:
		return err //nolint:wrapcheck // The secret domain describes its errors.
	}

	logger.InfoContext(ctx, "Rolling out cluster")

	rollout := &talos.Rollout{
		Dial:         h.opts.Dial,
		PollInterval: h.opts.PollInterval,
		Hooks:        talos.RolloutHooks{Applied: logNode(ctx, logger)},
	}

	results, err := rollout.Run(ctx, name, src, []byte(bundle.Spec.Value))
	if err != nil {
		return err //nolint:wrapcheck // The rollout describes its errors.
	}

	logger.InfoContext(ctx, "Rolled out cluster", slog.Int("nodes", len(results)))

	return nil
}

// logNode returns a hook that logs the outcome of every node of a rollout.
func logNode(ctx context.Context, logger *slog.Logger) func(talos.NodeResult) {
	return func(result talos.NodeResult) {
		attrs := []any{
			slog.String("pool", result.Pool.Name),
			slog.String("node", result.Node.Name),
			slog.String("host", result.Node.Host),
			slog.Bool("maintenance", result.Maintenance),
		}

		if result.Err != nil {
			attrs = append(attrs, slog.Any("error", result.Err))
			logger.ErrorContext(ctx, "Failed to roll out node", attrs...)

			return
		}

		logger.InfoContext(ctx, "Applied config to node, which is ready", attrs...)
	}
}

// Clusters returns the names of the clusters, sorted, whose directories in
// clusters/ the push changes. A truncated push may miss changes, so all
// clusters in fsys are returned instead, as rolling out an unchanged cluster
// changes nothing.
func Clusters(fsys fs.FS, push argocd.Push) ([]string, error) {
	if push.Truncated {
		return allClusters(fsys)
	}

	var names []string

	for _, file := range push.Files {
		rest, inClusters := strings.CutPrefix(file, clustersDir+"/")
		if !inClusters {
			continue
		}

		name, _, inCluster := strings.Cut(rest, "/")
		if inCluster && name != "" {
			names = append(names, name)
		}
	}

	slices.Sort(names)

	return slices.Compact(names), nil
}

// allClusters returns the names of all directories in clusters/ with a
// meta.yaml, sorted.
func allClusters(fsys fs.FS) ([]string, error) {
	dirs, err := fs.ReadDir(fsys, clustersDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list clusters: %w", err)
	}

	var names []string

	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}

		_, err := fs.Stat(fsys, path.Join(clustersDir, dir.Name(), talos.MetaFile))
		if err == nil {
			names = append(names, dir.Name())
		}
	}

	return names, nil
}
