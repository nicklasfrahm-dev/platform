package rollout

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// Rollouts executes TalosRollout tasks, which roll out the cluster named by
// their application from the served commit. The plan records the nodes in
// the order they are rolled out, the control plane first, and which of them
// run an older version of Talos than the cluster pins, with the installer
// image of their config. Every node is then rolled out in steps, one after
// another: a node that is behind is told to upgrade once all nodes are ready
// and awaited until it runs the new version, then its config is applied,
// which also changes its settings and version of Kubernetes, and awaited
// until it is ready. As the workflow of the task is durable, a rollout that
// drains the node of the replica running it resumes on another replica,
// after its last completed step.
type Rollouts struct {
	opts     Options
	rollouts *talos.Rollouts
}

var _ task.Executor = (*Rollouts)(nil)

// NewRollouts creates the executor of TalosRollout tasks. Tasks is not used.
func NewRollouts(opts Options) *Rollouts {
	return &Rollouts{opts: opts, rollouts: &talos.Rollouts{Dial: opts.Dial, PollInterval: opts.PollInterval}}
}

// Plan implements task.Executor. The plan rolls out the served commit, which
// titles the task. Clusters without an imported secret bundle or with
// installers that are not tagged with their version of Talos are invalid, so
// the task fails without being retried.
func (r *Rollouts) Plan(ctx context.Context, spec task.TaskSpec) (task.Plan, error) {
	snapshot, err := r.opts.Source.Snapshot(ctx)
	if err != nil {
		return task.Plan{}, fmt.Errorf("failed to get configuration: %w", err)
	}

	src, bundle, err := r.sourceAt(ctx, snapshot, spec.Application)
	if err != nil {
		return task.Plan{}, err
	}

	plan, err := r.rollouts.Plan(ctx, spec.Application, src, bundle)
	if errors.Is(err, talos.ErrInstallerVersion) {
		return task.Plan{}, fmt.Errorf("%w: %w", task.ErrInvalid, err)
	}

	if err != nil {
		return task.Plan{}, err //nolint:wrapcheck // The rollouts describe their errors.
	}

	raw, err := json.Marshal(plan)
	if err != nil {
		return task.Plan{}, fmt.Errorf("failed to encode plan: %w", err)
	}

	return task.Plan{Commit: commitOf(snapshot.Revision), Data: raw}, nil
}

// commitOf returns the commit of revision, titled by the first line of its
// message, or nil if the revision has no commit.
func commitOf(revision configuration.Revision) *task.TaskCommit {
	if revision.Commit == "" {
		return nil
	}

	title, _, _ := strings.Cut(strings.TrimSpace(revision.Message), "\n")

	return &task.TaskCommit{Sha: revision.Commit, Title: title, Url: commitURL(revision)}
}

// commitURL returns the web page of the commit of revision, which the web
// URL of its repository leads to on GitHub, or empty if the repository has
// no web URL or the commit is not a hash. Credentials in the URL of the
// repository are left out.
func commitURL(revision configuration.Revision) string {
	repository, err := url.Parse(strings.TrimSuffix(strings.TrimSuffix(revision.Repository, "/"), ".git"))
	if err != nil || repository.Scheme != "https" || repository.Host == "" {
		return ""
	}

	// A hash is safe as an element of the path.
	_, err = hex.DecodeString(revision.Commit)
	if err != nil {
		return ""
	}

	repository.User = nil

	return repository.String() + "/commit/" + revision.Commit
}

// Execute implements task.Executor.
func (r *Rollouts) Execute(ctx workflow.Context, spec task.TaskSpec, raw json.RawMessage) error {
	plan, err := workflow.Decode[talos.RolloutPlan](raw)
	if err != nil {
		return err
	}

	logger := r.opts.Logger.With(slog.String("cluster", plan.Cluster),
		slog.String("talosVersion", plan.TalosVersion), slog.String("kubernetesVersion", plan.KubernetesVersion))

	for _, node := range plan.Nodes {
		attrs := make([]any, 0, 4) //nolint:mnd // The attributes of a node and its outcome.
		attrs = append(attrs, slog.String("pool", node.Pool), slog.String("node", node.Name),
			slog.String("host", node.Host))

		if node.Upgrade() {
			err := r.upgrade(ctx, logger, spec, plan, node, attrs)
			if err != nil {
				return err
			}
		}

		maintenance, err := workflow.Step(ctx, "apply/"+node.Label(), func(ctx context.Context) (bool, error) {
			src, bundle, err := r.source(ctx, spec.Application)
			if err != nil {
				return false, err
			}

			return r.rollouts.Apply(ctx, src, bundle, plan, node)
		})
		if err != nil {
			return fmt.Errorf("failed to apply config to %s: %w", node.Label(), err)
		}

		logger.InfoContext(ctx, "Rolled out node", append(attrs, slog.Bool("maintenance", maintenance))...)
	}

	return nil
}

// upgrade upgrades a node of plan in a step that tells it to upgrade and a
// step that waits until it runs the version of Talos of plan.
func (r *Rollouts) upgrade(
	ctx workflow.Context,
	logger *slog.Logger,
	spec task.TaskSpec,
	plan talos.RolloutPlan,
	node talos.NodeRollout,
	attrs []any,
) error {
	attrs = append(attrs, slog.String("from", node.From), slog.String("image", node.Image))

	upgraded, err := workflow.Step(ctx, "upgrade/"+node.Label(), func(ctx context.Context) (bool, error) {
		src, bundle, err := r.source(ctx, spec.Application)
		if err != nil {
			return false, err
		}

		return r.rollouts.Upgrade(ctx, src, bundle, plan, node)
	})
	if err != nil {
		return fmt.Errorf("failed to upgrade %s: %w", node.Label(), err)
	}

	if upgraded {
		logger.InfoContext(ctx, "Upgrading node", attrs...)
	} else {
		logger.InfoContext(ctx, "Node already runs the version of Talos", attrs...)
	}

	_, err = workflow.Step(ctx, "upgraded/"+node.Label(), func(ctx context.Context) (struct{}, error) {
		src, bundle, err := r.source(ctx, spec.Application)
		if err != nil {
			return struct{}{}, err
		}

		return struct{}{}, r.rollouts.WaitUpgraded(ctx, src, bundle, plan, node)
	})
	if err != nil {
		return fmt.Errorf("failed to wait for upgrade of %s: %w", node.Label(), err)
	}

	return nil
}

// source returns the directory of the cluster called name in the served
// commit and its secret bundle, see sourceAt.
func (r *Rollouts) source(ctx context.Context, name string) (fs.FS, []byte, error) {
	snapshot, err := r.opts.Source.Snapshot(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get configuration: %w", err)
	}

	return r.sourceAt(ctx, snapshot, name)
}

// sourceAt returns the directory of the cluster called name in snapshot and
// its secret bundle. Skipped clusters, such as without an imported secret
// bundle, are invalid.
func (r *Rollouts) sourceAt(
	ctx context.Context,
	snapshot *configuration.Snapshot,
	name string,
) (fs.FS, []byte, error) {
	src, bundle, skipped, err := clusterSource(ctx, r.opts.Bundles, snapshot, name)
	if err != nil {
		return nil, nil, err
	}

	if skipped != nil {
		return nil, nil, fmt.Errorf("%w: %w", task.ErrInvalid, skipped)
	}

	return src, bundle, nil
}
