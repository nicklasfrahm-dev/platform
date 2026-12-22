package components

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/atoms"
)

// upgradeLabel names the buttons that start upgrades.
const upgradeLabel = "Upgrade"

// Priority orders chores, P1 being the most urgent.
type Priority int

const (
	// PriorityUrgent is for what runs out of support, such as Kubernetes
	// past its end of life.
	PriorityUrgent Priority = iota + 1
	// PriorityHigh is for work that is done and waits to be released, and
	// for what is about to run out of support.
	PriorityHigh
	// PriorityMedium is for updates of what is still supported.
	PriorityMedium
	// PriorityLow is for dependency updates, which start new work.
	PriorityLow
)

// String returns the label of the priority, such as P1.
func (p Priority) String() string {
	return "P" + strconv.Itoa(int(p))
}

// Tone colors the priority by its urgency.
func (p Priority) Tone() atoms.Tone {
	switch p {
	case PriorityUrgent:
		return atoms.ToneDanger
	case PriorityHigh:
		return atoms.ToneWarning
	case PriorityMedium:
		return atoms.ToneInfo
	case PriorityLow:
		return atoms.ToneNeutral
	default:
		return atoms.ToneNeutral
	}
}

// Chore is a piece of operational debt, such as a cluster running an outdated
// version, and where to get rid of it.
type Chore struct {
	Priority Priority
	Icon     atoms.IconName
	Title    string
	Detail   string
	Href     templ.SafeURL
	// State is how far the task that gets rid of the chore is.
	State ChoreState
	// Task is the ID of the task that gets rid of the chore, once started.
	Task string
	// PullRequest is the open pull request of the task, in the states
	// ChoreReview and ChoreMerging.
	PullRequest *task.PullRequest
	// Action is the task that gets rid of the chore, if one does and it has
	// not started yet.
	Action *ChoreAction
}

// ChoreState is how far the task that gets rid of a chore is, which the
// chore shows in place of a button that starts it.
type ChoreState string

const (
	// ChoreOpen chores have no task, which their action starts, if any.
	ChoreOpen ChoreState = ""
	// ChoreQueued chores have a task that has not started yet.
	ChoreQueued ChoreState = "queued"
	// ChoreStarted chores have a task that is opening its pull request.
	ChoreStarted ChoreState = "started"
	// ChoreReview chores have a pull request that waits to be reviewed and
	// merged automatically, which schedules the change.
	ChoreReview ChoreState = "review"
	// ChoreMerging chores have a pull request that is merged once its checks
	// pass, which may still run.
	ChoreMerging ChoreState = "merging"
	// ChoreFailing chores have a pull request that is not merged
	// automatically, as its checks failed.
	ChoreFailing ChoreState = "failing"
	// ChoreExecuting chores have a task that executes its plan, such as a
	// rollout, without a pull request.
	ChoreExecuting ChoreState = "executing"
)

// ChoreAction is a task that a button starts, which opens a pull request or,
// for a rollout, is executed.
type ChoreAction struct {
	Spec task.TaskSpec
	// Label names the button and Description explains what the task does.
	Label, Description string
	// Enabled reports whether tasks can be created, which needs a GitHub App.
	Enabled bool
}

// ChoreSources are the resources whose operational debt the overview lists.
type ChoreSources struct {
	// TasksEnabled reports whether tasks can be created to get rid of chores.
	TasksEnabled bool
	Tasks        []task.Task
	// Outdated are the open pull requests with auto-merge that could not be
	// brought up to date with the base branch.
	Outdated  []task.PullRequest
	Clusters  []cluster.Cluster
	Charts    []chart.Chart
	Instances []service.Instance
}

// NewChores lists the operational debt of the platform, the most urgent
// first: task pull requests without auto-merge, pull requests with
// auto-merge that need to be updated by hand, clusters with nodes whose
// config drifted, clusters running outdated Kubernetes or Talos versions,
// charts with dependency updates and charts that are not released to all of
// their instances.
func NewChores(sources ChoreSources) []Chore {
	chores := concat(
		driftChores(sources.Tasks, sources.TasksEnabled),
		kubernetesChores(sources.Clusters, sources.Tasks, sources.TasksEnabled),
		talosChores(sources.Clusters, sources.Tasks, sources.TasksEnabled),
		dependencyChores(sources.Charts, sources.Tasks, sources.TasksEnabled),
		releaseChores(sources.Charts, sources.Instances, sources.Tasks, sources.TasksEnabled),
	)
	chores = append(chores, reviewChores(sources.Tasks, chores)...)
	chores = append(chores, outdatedChores(sources.Outdated)...)

	slices.SortStableFunc(chores, func(a, b Chore) int { return cmp.Compare(a.Priority, b.Priority) })

	return chores
}

func concat(lists ...[]Chore) []Chore {
	chores := []Chore{}
	for _, list := range lists {
		chores = append(chores, list...)
	}

	return chores
}

// reviewChores lists the open pull requests of running tasks that are not
// merged automatically and belong to none of the other chores, such as a
// release of a pinned version, which show their pull requests themselves.
func reviewChores(tasks []task.Task, others []Chore) []Chore {
	chores := make([]Chore, 0, len(tasks))

	for _, item := range tasks {
		pull := item.Status.PullRequest
		if item.Status.Phase != task.TaskPhaseRunning || pull == nil || pull.State != task.PullRequestStateOpen ||
			pull.AutoMerge || slices.ContainsFunc(others, func(c Chore) bool { return c.Task == item.Metadata.Name }) {
			continue
		}

		chores = append(chores, Chore{
			Priority:    PriorityHigh,
			Icon:        atoms.IconTasks,
			Title:       taskTitle(item),
			Detail:      "Review the pull request and enable auto-merge to schedule it.",
			Href:        TaskURL(item.Metadata.Name),
			State:       ChoreReview,
			Task:        item.Metadata.Name,
			PullRequest: pull,
		})
	}

	return chores
}

// outdatedChores lists the open pull requests with auto-merge that are
// behind the base branch and could neither be rebased onto it nor have it
// merged into them, such as because of conflicts, so that they wait to be
// updated by hand.
func outdatedChores(pulls []task.PullRequest) []Chore {
	chores := make([]Chore, 0, len(pulls))

	for _, pull := range pulls {
		chores = append(chores, Chore{
			Priority: PriorityHigh,
			Icon:     atoms.IconCommit,
			Title:    "Bring " + pullRequestLabel(pull) + " up to date",
			Detail: pull.Title + ". Neither rebasing it nor merging the base branch into it worked, " +
				"so it cannot merge automatically.",
			Href: templ.URL(pull.Url),
		})
	}

	return chores
}

// kubernetesChores lists the clusters that do not run the latest Kubernetes
// release that their Talos version supports, which a task upgrades to one
// minor version at a time. Clusters whose Talos version is newer than the
// compatibility matrix of Talos are listed without a target or task.
func kubernetesChores(clusters []cluster.Cluster, tasks []task.Task, enabled bool) []Chore {
	chores := make([]Chore, 0, len(clusters))

	for _, resource := range clusters {
		lifecycle, running := resource.Status.Kubernetes, resource.Spec.KubernetesVersion
		name := resource.Metadata.Name
		chore := Chore{
			Priority: lifecyclePriority(lifecycle.Phase),
			Icon:     atoms.IconKubernetes,
			Href:     ClusterURL(name),
		}

		switch {
		case helmrepo.Newer(lifecycle.UpgradeVersion, running):
			chore.Title = "Upgrade Kubernetes of " + name + " to " + lifecycle.UpgradeVersion
			chore.Detail = kubernetesStepDetail(lifecycle, running)

			chore = withTask(chore, tasks, task.TaskSpec{Type: task.KubernetesUpgrade, Application: name}, ChoreAction{
				Label:       upgradeLabel,
				Description: "Open a pull request that upgrades Kubernetes of " + name + " to " + lifecycle.UpgradeVersion + ".",
				Enabled:     enabled,
			})
		case lifecycle.CompatibleVersion == "" && helmrepo.Newer(lifecycle.LatestVersion, running):
			chore.Title = "Upgrade Kubernetes of " + name
			chore.Detail = "Running " + running + ". " + lifecycle.LatestVersion +
				" is available, but whether Talos " + resource.Spec.TalosVersion + " supports it is unknown."
		default:
			continue
		}

		if lifecycle.Phase == cluster.Maintenance || lifecycle.Phase == cluster.Unsupported {
			chore.Detail += " " + lifecycleSummary(lifecycle)
		}

		chores = append(chores, chore)
	}

	return chores
}

// kubernetesStepDetail explains the upgrade step of Kubernetes: how far it
// goes one minor version at a time and whether Talos holds it back.
func kubernetesStepDetail(lifecycle cluster.Lifecycle, running string) string {
	detail := "Running " + running + "."

	if helmrepo.Newer(lifecycle.CompatibleVersion, lifecycle.UpgradeVersion) {
		detail += " One minor version at a time up to " + lifecycle.CompatibleVersion + "."
	}

	if helmrepo.Newer(lifecycle.LatestVersion, lifecycle.CompatibleVersion) {
		detail += " " + lifecycle.LatestVersion + " needs a newer Talos release."
	}

	return detail
}

// lifecyclePriority ranks the upgrade of Kubernetes by how long it is
// supported: urgent past its end of life and high during maintenance.
func lifecyclePriority(phase cluster.LifecyclePhase) Priority {
	switch phase {
	case cluster.Unsupported:
		return PriorityUrgent
	case cluster.Maintenance:
		return PriorityHigh
	case cluster.Supported, cluster.Unknown:
		return PriorityMedium
	default:
		return PriorityMedium
	}
}

// talosChores lists the clusters whose nodes do not run the latest Talos
// release, which a task upgrades to the latest patch of their minor version,
// or else of the next one, as far as the compatibility matrix of Talos allows.
func talosChores(clusters []cluster.Cluster, tasks []task.Task, enabled bool) []Chore {
	chores := make([]Chore, 0, len(clusters))

	for _, resource := range clusters {
		talos, kubernetes := resource.Status.Talos, resource.Status.Kubernetes
		if talos.State != cluster.TalosUpdateAvailable {
			continue
		}

		name := resource.Metadata.Name
		target := cmp.Or(talos.UpgradeVersion, talos.LatestVersion)
		detail := "Running " + resource.Spec.TalosVersion + "."

		if talos.UpgradeVersion != "" && talos.UpgradeVersion != talos.LatestVersion {
			detail += " " + talos.LatestVersion + " is the latest release."
		}

		if kubernetes.CompatibleVersion != "" && helmrepo.Newer(kubernetes.LatestVersion, kubernetes.CompatibleVersion) {
			detail += " Kubernetes " + kubernetes.LatestVersion + " is not supported by it."
		}

		if talos.UpgradeVersion == "" {
			detail += " Whether it can upgrade to " + talos.LatestVersion + " with Kubernetes " +
				resource.Spec.KubernetesVersion + " is unknown or not supported."
		}

		chore := Chore{
			Priority: PriorityMedium,
			Icon:     atoms.IconTalos,
			Title:    "Upgrade Talos of " + plural(resource.Status.Nodes, "node") + " of " + name + " to " + target,
			Detail:   detail,
			Href:     ClusterURL(name),
		}

		if talos.UpgradeVersion != "" {
			chore = withTask(chore, tasks, task.TaskSpec{Type: task.TalosUpgrade, Application: name}, ChoreAction{
				Label:       upgradeLabel,
				Description: "Open a pull request that upgrades Talos of " + name + " to " + talos.UpgradeVersion + ".",
				Enabled:     enabled,
			})
		}

		chores = append(chores, chore)
	}

	return chores
}

// Progress says what happens in the background while the chore waits for its
// task, or is empty if nothing does.
func (c Chore) Progress() string {
	switch c.State {
	case ChoreQueued:
		return "Queued"
	case ChoreStarted:
		return "Opening pull request"
	case ChoreMerging:
		if c.PullRequest == nil {
			return "Merging"
		}

		if c.PullRequest.Checks == task.PullRequestChecksPending {
			return "Waiting for CI"
		}

		return "Merging " + pullRequestLabel(*c.PullRequest)
	case ChoreExecuting:
		return "Rolling out"
	case ChoreOpen, ChoreReview, ChoreFailing:
		return ""
	default:
		return ""
	}
}

// withTask links a chore to the task in progress that gets rid of it, in the
// state of its pull request, or lets a button start the task with action
// otherwise. A pull request that waits for its review is work that is done,
// and one whose checks failed is not merged until they are fixed, so the
// chore is at least of high priority then.
func withTask(chore Chore, tasks []task.Task, spec task.TaskSpec, action ChoreAction) Chore {
	active := task.InProgress(tasks, spec)
	if len(active) == 0 {
		action.Spec = spec
		chore.Action = &action

		return chore
	}

	chore.Task = active[0].Metadata.Name
	chore.Href = TaskURL(chore.Task)

	pull := active[0].Status.PullRequest

	switch {
	case active[0].Status.Phase == task.TaskPhaseOpen:
		chore.State = ChoreQueued
	case pull == nil || pull.State != task.PullRequestStateOpen:
		chore.State = ChoreStarted
	case pull.AutoMerge && pull.Checks == task.PullRequestChecksFailed:
		chore.State, chore.PullRequest = ChoreFailing, pull
		chore.Priority = min(chore.Priority, PriorityHigh)
	case pull.AutoMerge:
		chore.State, chore.PullRequest = ChoreMerging, pull
	default:
		chore.State, chore.PullRequest = ChoreReview, pull
		chore.Priority = min(chore.Priority, PriorityHigh)
	}

	return chore
}

// driftChores lists the clusters with nodes that a TalosRollout task could
// not reach to apply their config, whose steps drifted. A node drifts until a
// later rollout of its cluster runs the drifted step again, such as a retry or
// the rollout of the next push, or completes, which a button starts or the
// chore links to while it is in progress.
func driftChores(tasks []task.Task, enabled bool) []Chore {
	rollouts := map[string][]task.Task{}

	for _, item := range tasks {
		if item.Spec.Type == task.TalosRollout {
			rollouts[item.Spec.Application] = append(rollouts[item.Spec.Application], item)
		}
	}

	chores := make([]Chore, 0, len(rollouts))

	for _, name := range slices.Sorted(maps.Keys(rollouts)) {
		nodes, drifted := driftedTargets(rollouts[name])
		if len(nodes) == 0 {
			continue
		}

		chore := Chore{
			Priority: PriorityHigh,
			Icon:     atoms.IconUnplug,
			Title:    "Apply the config of " + name + " to " + plural(len(nodes), "drifted node"),
			Detail:   strings.Join(nodes, ", ") + " could not be reached, so a rollout skipped their config.",
			Href:     TaskURL(drifted),
		}

		spec := task.TaskSpec{Type: task.TalosRollout, Application: name}

		active := task.InProgress(tasks, spec)
		if len(active) == 0 {
			chore.Action = &ChoreAction{
				Spec:        spec,
				Label:       "Retry",
				Description: "Roll out " + name + " again, which applies the config to its drifted nodes.",
				Enabled:     enabled,
			}
		} else {
			chore.Task = active[0].Metadata.Name
			chore.Href = TaskURL(chore.Task)
			chore.State = ChoreExecuting

			if active[0].Status.Phase == task.TaskPhaseOpen {
				chore.State = ChoreQueued
			}
		}

		chores = append(chores, chore)
	}

	return chores
}

// driftedTarget is a step of a rollout by its name and target, such as the
// application of the config of a node.
type driftedTarget struct{ name, target string }

// driftedTargets returns the targets of the drifted steps of the rollouts of
// a cluster, in order, and the last rollout that drifted one of them. A step
// that succeeds in a later rollout, or a rollout that completes, resolves
// the drift.
func driftedTargets(rollouts []task.Task) ([]string, string) {
	rollouts = slices.Clone(rollouts)
	slices.SortStableFunc(rollouts, func(a, b task.Task) int {
		return cmp.Or(a.Status.CreatedAt.Compare(b.Status.CreatedAt), cmp.Compare(a.Metadata.Name, b.Metadata.Name))
	})

	var (
		drifted []driftedTarget
		last    string
	)

	for _, rollout := range rollouts {
		if rollout.Status.Phase == task.TaskPhaseCompleted {
			drifted = nil

			continue
		}

		for _, step := range rollout.Status.Steps {
			key := driftedTarget{name: step.Name, target: step.Target}

			switch step.Phase {
			case task.TaskStepPhaseDrifted:
				if !slices.Contains(drifted, key) {
					drifted = append(drifted, key)
				}

				last = rollout.Metadata.Name
			case task.TaskStepPhaseSucceeded:
				drifted = slices.DeleteFunc(drifted, func(d driftedTarget) bool { return d == key })
			case task.TaskStepPhasePending, task.TaskStepPhaseRunning, task.TaskStepPhaseFailed:
			}
		}
	}

	targets := make([]string, 0, len(drifted))
	for _, d := range drifted {
		if !slices.Contains(targets, d.target) {
			targets = append(targets, d.target)
		}
	}

	return targets, last
}

// dependencyChores lists the charts with dependency updates, which a task
// upgrades. Charts that a task is upgrading link to it instead.
func dependencyChores(charts []chart.Chart, tasks []task.Task, enabled bool) []Chore {
	chores := make([]Chore, 0, len(charts))

	for _, resource := range charts {
		if resource.Status.Updates == 0 {
			continue
		}

		chore := Chore{
			Priority: PriorityLow,
			Icon:     atoms.IconBoxes,
			Title:    "Upgrade the dependencies of " + resource.Metadata.Name,
			Detail:   dependencyUpdates(resource),
			Href:     ChartURL(resource.Metadata.Name),
		}

		chores = append(chores, withTask(chore, tasks,
			task.TaskSpec{Type: task.ChartUpgrade, Application: resource.Metadata.Name}, ChoreAction{
				Label:       upgradeLabel,
				Description: "Open a pull request that upgrades the dependencies of " + resource.Metadata.Name + ".",
				Enabled:     enabled,
			}))
	}

	return chores
}

// dependencyUpdates describes the updates of a chart's dependencies, such as
// "cert-manager 1.18.0 → 1.19.2".
func dependencyUpdates(c chart.Chart) string {
	updates := make([]string, 0, c.Status.Updates)

	for _, dep := range c.Status.Dependencies {
		if dep.UpdateAvailable {
			updates = append(updates, dep.Name+" "+dep.Version+" → "+dep.LatestVersion)
		}
	}

	return strings.Join(updates, ", ")
}

// releaseChores lists the charts whose version in charts/ is not deployed to
// all of their instances, which a task releases it to. Charts that a task is
// releasing link to it instead.
func releaseChores(charts []chart.Chart, instances []service.Instance, tasks []task.Task, enabled bool) []Chore {
	grouped := NewChartInstances(instances)

	chores := make([]Chore, 0, len(charts))

	for _, resource := range charts {
		var outdated []string

		for _, instance := range grouped[resource.Spec.Name] {
			if instance.Status.UpdateAvailable {
				outdated = append(outdated, instance.Metadata.Name)
			}
		}

		if len(outdated) == 0 {
			continue
		}

		chore := Chore{
			Priority: PriorityHigh,
			Icon:     atoms.IconRocket,
			Title:    "Release " + resource.Spec.Name + " " + resource.Spec.Version + " to " + plural(len(outdated), "instance"),
			Detail:   strings.Join(outdated, ", "),
			Href:     ChartURL(resource.Metadata.Name),
		}

		chores = append(chores, withTask(chore, tasks,
			task.TaskSpec{Type: task.ChartRelease, Application: resource.Spec.Name}, ChoreAction{
				Label: "Release",
				Description: "Open a pull request that releases " + resource.Spec.Name + " " + resource.Spec.Version +
					" to " + plural(len(outdated), "instance") + ".",
				Enabled: enabled,
			}))
	}

	return chores
}
