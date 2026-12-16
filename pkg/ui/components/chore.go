package components

import (
	"cmp"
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
	// External reports whether Href leaves the web interface, such as for a
	// pull request on GitHub.
	External bool
	// InProgress reports whether a task is getting rid of the chore, which
	// Href links to.
	InProgress bool
	// Action is the task that gets rid of the chore, if one does and it has
	// not started yet.
	Action *ChoreAction
}

// ChoreAction is a task that a button starts, which opens a pull request.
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
	Clusters     []cluster.Cluster
	Charts       []chart.Chart
	Instances    []service.Instance
}

// NewChores lists the operational debt of the platform, the most urgent
// first: task pull requests without auto-merge, clusters running outdated
// Kubernetes or Talos versions, charts with dependency updates and charts that
// are not released to all of their instances.
func NewChores(sources ChoreSources) []Chore {
	chores := concat(
		autoMergeChores(sources.Tasks),
		kubernetesChores(sources.Clusters, sources.Tasks, sources.TasksEnabled),
		talosChores(sources.Clusters, sources.Tasks, sources.TasksEnabled),
		dependencyChores(sources.Charts, sources.Tasks, sources.TasksEnabled),
		releaseChores(sources.Charts, sources.Instances, sources.Tasks, sources.TasksEnabled),
	)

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

// autoMergeChores lists the open pull requests of running tasks that are not
// merged automatically once their checks pass.
func autoMergeChores(tasks []task.Task) []Chore {
	chores := make([]Chore, 0, len(tasks))

	for _, item := range tasks {
		pull := item.Status.PullRequest
		if item.Status.Phase != task.TaskPhaseRunning || pull == nil ||
			pull.State != task.PullRequestStateOpen || pull.AutoMerge {
			continue
		}

		chores = append(chores, Chore{
			Priority: PriorityHigh,
			Icon:     atoms.IconTasks,
			Title:    "Review and enable auto-merge of " + pullRequestLabel(*pull) + " to schedule its release",
			Detail:   taskTitle(item),
			Href:     templ.URL(pull.Url),
			External: true,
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

// withTask links a chore to the task in progress that gets rid of it, or
// lets a button start the task with action otherwise.
func withTask(chore Chore, tasks []task.Task, spec task.TaskSpec, action ChoreAction) Chore {
	active := task.InProgress(tasks, spec)
	if len(active) > 0 {
		chore.Href, chore.InProgress = TaskURL(active[0].Metadata.Name), true

		return chore
	}

	action.Spec = spec
	chore.Action = &action

	return chore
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
