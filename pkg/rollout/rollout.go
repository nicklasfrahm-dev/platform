// Package rollout rolls out the clusters that a push to the configuration
// repository changes: once the pushed commit is served, a TalosRollout task
// is created for every changed cluster whose secret bundle was imported,
// which Rollouts executes. It rolls out the nodes one after another in a
// durable workflow: a node that runs an older version of Talos than its
// cluster, or that version from another schematic than its installer, is
// upgraded first, then the config of the served commit is applied to it,
// which also changes its settings. A new version of Kubernetes is rolled out
// once all configs were applied, one component after another, followed by
// the bootstrap manifests, as talosctl upgrade-k8s does. Clusters without a
// secret bundle are left alone, so that they can still be managed with `up
// talos`.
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
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
)

// clustersDir contains one directory per cluster.
const clustersDir = "clusters"

// SecretBundles provides the secret bundles of the clusters.
type SecretBundles interface {
	GetClusterSecretBundle(ctx context.Context, name string) (secret.ClusterSecretBundle, error)
}

// Tasks creates tasks.
type Tasks interface {
	Create(ctx context.Context, spec task.TaskSpec) (task.Task, error)
}

// Options configure a Handler and Rollouts.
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
	// Kubernetes connects to the Kubernetes API of a cluster, see
	// talos.Rollouts.
	Kubernetes func(config *rest.Config) (kubernetes.Interface, error)
	// CheckRemoved checks a cluster before Kubernetes is upgraded, see
	// talos.Rollouts.
	CheckRemoved func(ctx context.Context, checks talos.KubernetesChecks) error
	// Manifests syncs the bootstrap manifests of a cluster once Kubernetes
	// was upgraded, see talos.Rollouts.
	Manifests func(ctx context.Context, sync talos.ManifestSync) error
	// Tasks creates the TalosRollout tasks of the clusters that pushes
	// change, which a Handler requires.
	Tasks  Tasks
	Logger *slog.Logger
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
// creates the TalosRollout task of every cluster whose directory the push
// changes. A task that could not be created is returned to be retried.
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

// rollout creates the TalosRollout task of the cluster called name in
// snapshot if its secret bundle was imported. Rollouts of a cluster run one
// at a time, so the task is queued after a rollout in progress. If a rollout
// of the cluster is already queued, none is created, as the queued one rolls
// out the commit that is served when it starts.
func (h *Handler) rollout(ctx context.Context, snapshot *configuration.Snapshot, name string) error {
	logger := h.logger(snapshot, name)

	_, _, skipped, err := clusterSource(ctx, h.opts.Bundles, snapshot, name)
	if err != nil {
		return err
	}

	switch {
	case errors.Is(skipped, secret.ErrInvalid):
		logger.WarnContext(ctx, "Skipped rollout of cluster with invalid name", slog.Any("error", skipped))

		return nil
	case skipped != nil:
		logger.InfoContext(ctx, "Skipped rollout of cluster", slog.Any("reason", skipped))

		return nil
	}

	created, err := h.opts.Tasks.Create(ctx, task.TaskSpec{Type: task.TalosRollout, Application: name})
	if errors.Is(err, task.ErrConflict) {
		logger.InfoContext(ctx, "Rollout of cluster is already queued", slog.Any("reason", err))

		return nil
	}

	if err != nil {
		return fmt.Errorf("failed to queue rollout: %w", err)
	}

	logger.InfoContext(ctx, "Queued rollout of cluster", slog.String("task", created.Metadata.Name))

	return nil
}

var (
	errRemoved  = errors.New("cluster was removed")
	errNoBundle = errors.New("cluster has no secret bundle")
)

// clusterSource returns the directory of the cluster called name in
// snapshot and its secret bundle from bundles, or why the cluster is
// skipped: if it was removed, has no secret bundle or an invalid name.
func clusterSource(
	ctx context.Context,
	bundles SecretBundles,
	snapshot *configuration.Snapshot,
	name string,
) (fs.FS, []byte, error, error) {
	src, err := fs.Sub(snapshot.FS, path.Join(clustersDir, name))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to open cluster directory: %w", err)
	}

	_, err = fs.Stat(src, talos.MetaFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, errRemoved, nil
	}

	bundle, err := bundles.GetClusterSecretBundle(ctx, name)

	switch {
	case errors.Is(err, secret.ErrNotFound):
		return nil, nil, errNoBundle, nil
	case errors.Is(err, secret.ErrInvalid):
		return nil, nil, fmt.Errorf("skipped cluster: %w", err), nil
	case err != nil:
		return nil, nil, nil, err //nolint:wrapcheck // The secret domain describes its errors.
	}

	return src, []byte(bundle.Spec.Value), nil, nil
}

func (h *Handler) logger(snapshot *configuration.Snapshot, name string) *slog.Logger {
	return h.opts.Logger.With(slog.String("cluster", name), slog.String("commit", snapshot.Revision.Commit))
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
