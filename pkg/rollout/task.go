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
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// Rollouts executes TalosRollout tasks, which roll out the cluster named by
// their application from the served commit. The plan records the nodes in
// the order they are rolled out, the control plane first, and which of them
// run an older version of Talos than the cluster pins, or that version from
// another schematic than the installer image of their config, with that
// image. Every node is then rolled out in steps, one after another: a node
// that is behind is told to upgrade once all nodes are ready and awaited
// until it runs the new version and schematic, then its config is applied,
// which also changes its settings, and awaited until it is ready. If the
// rollout upgrades Kubernetes, the configs keep the images of Kubernetes
// that the nodes run, which are then upgraded as talosctl upgrade-k8s does:
// the images are pulled on every node, then every component is upgraded on
// every node that runs it, each static pod of the control plane on all
// nodes of the control plane before the next, the API server first, then
// the kubelets, and awaited until the Kubernetes API reports it as ready,
// and then the bootstrap manifests of Talos are synced. The plan lists these
// steps, which the task shows as its progress. Nodes
// that cannot be reached to apply their config are skipped and their step
// drifted, which fails the task once the other nodes are rolled out, so that
// a retry or the next rollout applies it. As the workflow of the task is
// durable, a rollout that drains the node of the replica running it resumes
// on another replica, after its last completed step.
type Rollouts struct {
	opts     Options
	rollouts *talos.Rollouts
}

var _ task.Executor = (*Rollouts)(nil)

// NewRollouts creates the executor of TalosRollout tasks. Tasks is not used.
func NewRollouts(opts Options) *Rollouts {
	return &Rollouts{opts: opts, rollouts: &talos.Rollouts{
		Dial: opts.Dial, PollInterval: opts.PollInterval, Kubernetes: opts.Kubernetes, CheckRemoved: opts.CheckRemoved,
		Manifests: opts.Manifests,
	}}
}

// Plan implements task.Executor. The plan rolls out the served commit, which
// titles the task. Clusters without an imported secret bundle, with
// installers that are not tagged with their version of Talos, or with a
// version of Kubernetes that talosctl upgrade-k8s would refuse to upgrade
// them to are invalid, so the task fails without being retried.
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
	if errors.Is(err, talos.ErrInstallerVersion) || errors.Is(err, talos.ErrKubernetesUnsupported) ||
		errors.Is(err, talos.ErrKubernetesRemoved) {
		return task.Plan{}, fmt.Errorf("%w: %w", task.ErrInvalid, err)
	}

	if err != nil {
		return task.Plan{}, err //nolint:wrapcheck // The rollouts describe their errors.
	}

	raw, err := json.Marshal(plan)
	if err != nil {
		return task.Plan{}, fmt.Errorf("failed to encode plan: %w", err)
	}

	return task.Plan{
		Commit:   commitOf(snapshot.Revision),
		Upgrades: planUpgrades(plan),
		Steps:    planSteps(plan),
		Data:     raw,
	}, nil
}

// planUpgrades returns what plan upgrades on the nodes: Talos if it upgrades
// any node and Kubernetes if it changes the version of Kubernetes of any.
func planUpgrades(plan talos.RolloutPlan) []task.TaskUpgrade {
	var upgrades []task.TaskUpgrade

	if plan.UpgradesTalos() {
		upgrades = append(upgrades, task.TaskUpgradeTalos)
	}

	if plan.UpgradesKubernetes() {
		upgrades = append(upgrades, task.TaskUpgradeKubernetes)
	}

	return upgrades
}

// The steps that a rollout reports for every node, see planSteps.
const (
	stepUpgradeTalos             = "UpgradeTalos"
	stepWaitForUpgrade           = "WaitForUpgrade"
	stepApplyConfig              = "ApplyConfig"
	stepPullImages               = "PullImages"
	stepUpgradeAPIServer         = "UpgradeAPIServer"
	stepUpgradeControllerManager = "UpgradeControllerManager"
	stepUpgradeScheduler         = "UpgradeScheduler"
	stepUpgradeKubelet           = "UpgradeKubelet"
	stepSyncManifests            = "SyncManifests"
)

// planSteps returns the steps that Execute reports for plan, in the order it
// starts them: for every node, its upgrade and the wait for it if the node is
// behind, then the application of its config, and then the steps of the
// upgrade of Kubernetes, see kubernetesSteps.
func planSteps(plan talos.RolloutPlan) []task.TaskStep {
	steps := make([]task.TaskStep, 0, len(plan.Nodes))

	for _, node := range plan.Nodes {
		if node.Upgrade() {
			steps = append(steps,
				task.TaskStep{Name: stepUpgradeTalos, Target: node.Label(), Phase: task.TaskStepPhasePending},
				task.TaskStep{Name: stepWaitForUpgrade, Target: node.Label(), Phase: task.TaskStepPhasePending},
			)
		}

		steps = append(steps, task.TaskStep{Name: stepApplyConfig, Target: node.Label(), Phase: task.TaskStepPhasePending})
	}

	for _, step := range kubernetesSteps(plan) {
		steps = append(steps,
			task.TaskStep{Name: step.planName(), Target: step.target(), Phase: task.TaskStepPhasePending})
	}

	return steps
}

// kubernetesStep is a step of the upgrade of Kubernetes of a node: the pull
// of its images if component is empty, or the upgrade of component. If
// cluster is set, it is the sync of the bootstrap manifests of the cluster,
// which requires the control plane, whose first node is node.
type kubernetesStep struct {
	node      talos.NodeRollout
	component talos.KubernetesComponent
	cluster   string
}

// kubernetesSteps returns the steps of the upgrade of Kubernetes of plan, if
// it upgrades Kubernetes, in the order of talosctl upgrade-k8s: the pull of
// the images of every node, the upgrade of every component on every node
// that runs it, see talos.KubernetesComponents, and the sync of the
// bootstrap manifests.
func kubernetesSteps(plan talos.RolloutPlan) []kubernetesStep {
	if !plan.KubernetesUpgrade {
		return nil
	}

	steps := make([]kubernetesStep, 0, len(plan.Nodes)*len(talos.KubernetesComponents()))

	for _, node := range plan.Nodes {
		steps = append(steps, kubernetesStep{node: node})
	}

	for _, component := range talos.KubernetesComponents() {
		for _, node := range plan.Nodes {
			if !component.StaticPod() || node.ControlPlane {
				steps = append(steps, kubernetesStep{node: node, component: component})
			}
		}
	}

	controlPlane := slices.IndexFunc(plan.Nodes, func(node talos.NodeRollout) bool { return node.ControlPlane })
	if controlPlane >= 0 {
		steps = append(steps, kubernetesStep{node: plan.Nodes[controlPlane], cluster: plan.Cluster})
	}

	return steps
}

// target returns what the step acts on: its cluster or its node.
func (s kubernetesStep) target() string {
	if s.cluster != "" {
		return s.cluster
	}

	return s.node.Label()
}

// planName returns the name of the step in the plan.
func (s kubernetesStep) planName() string {
	if s.cluster != "" {
		return stepSyncManifests
	}

	switch s.component {
	case talos.KubeAPIServer:
		return stepUpgradeAPIServer
	case talos.KubeControllerManager:
		return stepUpgradeControllerManager
	case talos.KubeScheduler:
		return stepUpgradeScheduler
	case talos.Kubelet:
		return stepUpgradeKubelet
	}

	return stepPullImages
}

// workflowName returns the name of the step in the workflow, such as
// kube-apiserver/nuc-0001.
func (s kubernetesStep) workflowName() string {
	if s.cluster != "" {
		return "manifests/" + s.cluster
	}

	if s.component == "" {
		return "pull/" + s.node.Label()
	}

	return string(s.component) + "/" + s.node.Label()
}

// skippable reports whether the step may skip its node if it cannot be
// reached: the pull of the images of a worker, whose kubelet is then left
// alone, and the upgrade of a kubelet, which no API server is older than
// once the control plane was upgraded. The control plane is never skipped,
// as the kubelets would be upgraded with an older API server.
func (s kubernetesStep) skippable() bool {
	return s.cluster == "" && (s.component == talos.Kubelet || (s.component == "" && !s.node.ControlPlane))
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

// Execute implements task.Executor. It reports the steps of planSteps to
// progress as it starts them.
func (r *Rollouts) Execute(
	ctx workflow.Context, spec task.TaskSpec, raw json.RawMessage, progress task.Progress,
) error {
	plan, err := workflow.Decode[talos.RolloutPlan](raw)
	if err != nil {
		return err
	}

	logger := r.opts.Logger.With(slog.String("cluster", plan.Cluster),
		slog.String("talosVersion", plan.TalosVersion), slog.String("kubernetesVersion", plan.KubernetesVersion))

	next := 0
	start := func(node talos.NodeRollout) error {
		err := progress.Start(ctx, next)
		next++

		if err != nil {
			return fmt.Errorf("failed to record progress of %s: %w", node.Label(), err)
		}

		return nil
	}

	drift := func() error { return progress.Drift(ctx, next-1) }

	// The errors of the nodes that could not be reached, which are skipped,
	// or nil for those that were rolled out, which errors.Join leaves out.
	drifted := make([]error, 0, len(plan.Nodes))
	skipped := make(map[string]bool, len(plan.Nodes))

	for _, node := range plan.Nodes {
		attrs := make([]any, 0, 4) //nolint:mnd // The attributes of a node and its outcome.
		attrs = append(attrs, slog.String("pool", node.Pool), slog.String("node", node.Name),
			slog.String("host", node.Host))

		if node.Upgrade() {
			err := r.upgrade(ctx, logger, spec, plan, node, attrs, start)
			if err != nil {
				return err
			}
		}

		err := start(node)
		if err != nil {
			return err
		}

		err = r.apply(ctx, logger, spec, plan, node, attrs, drift)
		if err != nil && !errors.Is(err, task.ErrDrift) {
			return err
		}

		skipped[node.Host] = err != nil
		drifted = append(drifted, err)
	}

	upgraded, err := r.upgradeKubernetes(ctx, logger, spec, plan, skipped, start, drift)
	if err != nil {
		return err
	}

	return errors.Join(append(drifted, upgraded...)...)
}

// upgradeKubernetes upgrades Kubernetes on the nodes of plan once their
// configs were applied, in the steps of kubernetesSteps, each started with
// start. It requires the whole control plane: if a node of it was skipped,
// every step is drifted with drift, so that a retry upgrades Kubernetes.
// Steps that skip their node if it cannot be reached are drifted as well,
// see kubernetesStep.skippable, as are the later steps of a skipped node. It
// returns the errors of the steps that were drifted, which wrap
// task.ErrDrift.
func (r *Rollouts) upgradeKubernetes(
	ctx workflow.Context,
	logger *slog.Logger,
	spec task.TaskSpec,
	plan talos.RolloutPlan,
	skipped map[string]bool,
	start func(talos.NodeRollout) error,
	drift func() error,
) ([]error, error) {
	steps := kubernetesSteps(plan)
	if len(steps) == 0 {
		return nil, nil
	}

	// The errors of the steps that were drifted, or nil, which errors.Join
	// leaves out.
	drifted := []error{skipWithoutControlPlane(plan, skipped)}

	for _, step := range steps {
		err := start(step.node)
		if err != nil {
			return nil, err
		}

		if skipped[step.node.Host] {
			err := drift()
			if err != nil {
				return nil, fmt.Errorf("failed to record drift of %s: %w", step.node.Label(), err)
			}

			continue
		}

		err = r.kubernetesStep(ctx, logger, spec, plan, step)
		if err == nil {
			continue
		}

		skipErr := r.skip(ctx, logger, step, err, drift)
		if skipErr != nil {
			return nil, skipErr
		}

		skipped[step.node.Host] = true
		drifted = append(drifted, fmt.Errorf("%w on %s, retry once it is reachable: %w",
			task.ErrDrift, step.node.Label(), err))
	}

	return drifted, nil
}

// skipWithoutControlPlane skips every node of plan if a node of its control
// plane was skipped, as Kubernetes is only upgraded with the whole control
// plane, and returns why, or nil.
func skipWithoutControlPlane(plan talos.RolloutPlan, skipped map[string]bool) error {
	if !slices.ContainsFunc(plan.Nodes, func(node talos.NodeRollout) bool {
		return node.ControlPlane && skipped[node.Host]
	}) {
		return nil
	}

	for _, node := range plan.Nodes {
		skipped[node.Host] = true
	}

	return fmt.Errorf("%w: Kubernetes was not upgraded, as a node of the control plane was skipped", task.ErrDrift)
}

// skip skips the node of step, which failed for err, and records its drift
// with drift, if the step may skip it and it could not be reached, see
// kubernetesStep.skippable. Otherwise, it returns err.
func (r *Rollouts) skip(
	ctx workflow.Context, logger *slog.Logger, step kubernetesStep, err error, drift func() error,
) error {
	if !step.skippable() {
		return err
	}

	unreachable, driftErr := r.drift(ctx, "drift/"+step.workflowName(), err, drift)
	if driftErr != nil {
		return driftErr
	}

	if !unreachable {
		return err
	}

	logger.WarnContext(ctx, "Skipped unreachable node", slog.String("node", step.node.Label()),
		slog.String("host", step.node.Host), slog.Any("error", err))

	return nil
}

// syncManifests syncs the bootstrap manifests of the cluster of step in a
// step of the workflow.
func (r *Rollouts) syncManifests(
	ctx workflow.Context,
	logger *slog.Logger,
	spec task.TaskSpec,
	plan talos.RolloutPlan,
	step kubernetesStep,
) error {
	_, err := workflow.Step(ctx, step.workflowName(), func(ctx context.Context) (struct{}, error) {
		src, bundle, err := r.source(ctx, spec.Application)
		if err != nil {
			return struct{}{}, err
		}

		return struct{}{}, r.rollouts.SyncManifests(ctx, src, bundle, plan)
	})
	if err != nil {
		return fmt.Errorf("failed to sync bootstrap manifests of %s: %w", step.cluster, err)
	}

	logger.InfoContext(ctx, "Synced bootstrap manifests")

	return nil
}

// kubernetesStep runs step in a step of the workflow.
func (r *Rollouts) kubernetesStep(
	ctx workflow.Context,
	logger *slog.Logger,
	spec task.TaskSpec,
	plan talos.RolloutPlan,
	step kubernetesStep,
) error {
	attrs := make([]any, 0, 5) //nolint:mnd // The attributes of a node, its component and the outcome.
	attrs = append(attrs, slog.String("pool", step.node.Pool), slog.String("node", step.node.Name),
		slog.String("host", step.node.Host))

	if step.cluster != "" {
		return r.syncManifests(ctx, logger, spec, plan, step)
	}

	if step.component == "" {
		_, err := workflow.Step(ctx, step.workflowName(), func(ctx context.Context) (struct{}, error) {
			src, bundle, err := r.source(ctx, spec.Application)
			if err != nil {
				return struct{}{}, err
			}

			return struct{}{}, r.rollouts.PullImages(ctx, src, bundle, plan, step.node)
		})
		if err != nil {
			return fmt.Errorf("failed to pull images of Kubernetes on %s: %w", step.node.Label(), err)
		}

		logger.InfoContext(ctx, "Pulled images of Kubernetes", attrs...)

		return nil
	}

	applied, err := workflow.Step(ctx, step.workflowName(), func(ctx context.Context) (bool, error) {
		src, bundle, err := r.source(ctx, spec.Application)
		if err != nil {
			return false, err
		}

		return r.rollouts.UpgradeKubernetes(ctx, src, bundle, plan, step.node, step.component)
	})
	if err != nil {
		return fmt.Errorf("failed to upgrade %s of %s: %w", step.component, step.node.Label(), err)
	}

	logger.InfoContext(ctx, "Upgraded component of Kubernetes",
		append(attrs, slog.String("component", string(step.component)), slog.Bool("applied", applied))...)

	return nil
}

// apply applies the config of node in a step. A node that cannot be reached
// is skipped, which records its drift with drift and returns an error that
// wraps task.ErrDrift, so that the rollout continues with the next node.
func (r *Rollouts) apply(
	ctx workflow.Context,
	logger *slog.Logger,
	spec task.TaskSpec,
	plan talos.RolloutPlan,
	node talos.NodeRollout,
	attrs []any,
	drift func() error,
) error {
	maintenance, err := workflow.Step(ctx, "apply/"+node.Label(), func(ctx context.Context) (bool, error) {
		src, bundle, err := r.source(ctx, spec.Application)
		if err != nil {
			return false, err
		}

		return r.rollouts.Apply(ctx, src, bundle, plan, node)
	})
	if err != nil {
		unreachable, driftErr := r.drift(ctx, "drift/"+node.Label(), err, drift)
		if driftErr != nil {
			return driftErr
		}

		if !unreachable {
			return fmt.Errorf("failed to apply config to %s: %w", node.Label(), err)
		}

		logger.WarnContext(ctx, "Skipped unreachable node", append(attrs, slog.Any("error", err))...)

		return fmt.Errorf("%w on %s, retry once it is reachable: %w", task.ErrDrift, node.Label(), err)
	}

	logger.InfoContext(ctx, "Rolled out node", append(attrs, slog.Bool("maintenance", maintenance))...)

	return nil
}

// drift records with record that a step failed for err, as its node could
// not be reached, and reports whether it could not. Whether it could not is
// recorded in the step called name, as a resumed workflow replays the error
// of a failed step without its type.
func (r *Rollouts) drift(ctx workflow.Context, name string, err error, record func() error) (bool, error) {
	unreachable, stepErr := workflow.Step(ctx, name, func(context.Context) (bool, error) {
		return errors.Is(err, talos.ErrUnreachable), nil
	})
	if stepErr != nil {
		return false, fmt.Errorf("failed to record %s: %w", name, stepErr)
	}

	if !unreachable {
		return false, nil
	}

	stepErr = record()
	if stepErr != nil {
		return false, fmt.Errorf("failed to record %s: %w", name, stepErr)
	}

	return true, nil
}

// upgrade upgrades a node of plan in a step that tells it to upgrade and a
// step that waits until it runs the version of Talos of plan, each started
// with start.
func (r *Rollouts) upgrade(
	ctx workflow.Context,
	logger *slog.Logger,
	spec task.TaskSpec,
	plan talos.RolloutPlan,
	node talos.NodeRollout,
	attrs []any,
	start func(talos.NodeRollout) error,
) error {
	attrs = append(attrs, slog.String("from", node.From), slog.String("image", node.Image))

	err := start(node)
	if err != nil {
		return err
	}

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

	err = start(node)
	if err != nil {
		return err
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
