package components_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/chart"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

const (
	choreTaskID = "019af5d2-3c4e-7a1b-9c2d-3e4f5a6b7c8d"
	choreChart  = "cert-manager"
	// kubernetesLatest is the latest Kubernetes release and
	// kubernetesCompatible the latest one that the pinned Talos supports.
	kubernetesLatest     = "1.38.1"
	kubernetesCompatible = "1.37.5"
	talosPinned          = "v1.14.7"
	choreCluster         = "cph02"
	clusterURL           = "/app/clusters/" + choreCluster
	taskURL              = "/app/tasks/" + choreTaskID
)

// choreTest are sources and the chores they must result in, as
// "<priority> | <title> | <href>", followed by " | <action>" if a button
// starts a task, " | review #7" if the pull request of its task waits for
// its review, " | checks failed #7" if its checks failed, or
// " | <progress>" while its task works in the background.
type choreTest struct {
	name    string
	sources components.ChoreSources
	want    []string
	// detail is contained in the details of the chores, if set.
	detail string
}

func runningTask(spec task.TaskSpec, autoMerge bool) task.Task {
	return task.Task{
		Metadata: meta.ObjectMeta{Name: choreTaskID},
		Spec:     spec,
		Status: task.TaskStatus{
			Phase: task.TaskPhaseRunning,
			PullRequest: &task.PullRequest{
				Number:    7,
				Url:       "https://github.com/pr/7",
				State:     task.PullRequestStateOpen,
				AutoMerge: autoMerge,
			},
		},
	}
}

// startedTask is a task that has not opened its pull request yet.
func startedTask(spec task.TaskSpec) task.Task {
	return task.Task{
		Metadata: meta.ObjectMeta{Name: choreTaskID},
		Spec:     spec,
		Status:   task.TaskStatus{Phase: task.TaskPhaseRunning},
	}
}

// checkedTask is a task whose pull request is merged automatically once its
// checks, which are in the given state, pass.
func checkedTask(spec task.TaskSpec, checks task.PullRequestChecks) task.Task {
	checked := runningTask(spec, true)
	checked.Status.PullRequest.Checks = checks

	return checked
}

// queuedTask is a task whose workflow has not started yet.
func queuedTask(spec task.TaskSpec) task.Task {
	queued := startedTask(spec)
	queued.Status.Phase = task.TaskPhaseOpen

	return queued
}

func testClusters(kubernetes, talos string, lifecycle cluster.Lifecycle, status cluster.TalosStatus) []cluster.Cluster {
	return []cluster.Cluster{{
		Metadata: meta.ObjectMeta{Name: choreCluster},
		Spec:     cluster.ClusterSpec{KubernetesVersion: kubernetes, TalosVersion: talos},
		Status: cluster.ClusterStatus{
			Nodes:      3,
			Kubernetes: lifecycle,
			Talos:      status,
		},
	}}
}

// talosUpdate is the Talos status of a test cluster with an update, which a
// task upgrades to step, if it is set.
func talosUpdate(step string) cluster.TalosStatus {
	return cluster.TalosStatus{State: cluster.TalosUpdateAvailable, LatestVersion: "v1.15.2", UpgradeVersion: step}
}

// talosUpToDate is the Talos status of a test cluster without updates.
func talosUpToDate() cluster.TalosStatus {
	return cluster.TalosStatus{State: cluster.TalosUpToDate}
}

func outdatedChart(updates int) chart.Chart {
	return chart.Chart{
		Metadata: meta.ObjectMeta{Name: choreChart},
		Spec:     chart.ChartSpec{Name: choreChart, Version: "1.2.0"},
		Status: chart.ChartStatus{
			Updates: updates,
			Dependencies: []chart.DependencyStatus{
				{Name: choreChart, Version: "1.18.0", LatestVersion: "1.19.2", UpdateAvailable: updates > 0},
			},
		},
	}
}

func instance(name string, outdated bool) service.Instance {
	return service.Instance{
		Metadata: meta.ObjectMeta{Name: name},
		Spec:     service.InstanceSpec{Chart: service.ChartReference{Name: choreChart, Tag: "1.1.0"}},
		Status:   service.InstanceStatus{UpdateAvailable: outdated},
	}
}

func taskChoreTests() []choreTest {
	upgrade := task.TaskSpec{Type: task.ChartUpgrade, Application: choreChart}

	return []choreTest{
		{name: "nothing to do", sources: components.ChoreSources{}},
		{
			name:    "task without auto-merge",
			sources: components.ChoreSources{Tasks: []task.Task{runningTask(upgrade, false)}},
			want:    []string{"P2 | Upgrade the dependencies of cert-manager | " + taskURL + " | review #7"},
		},
		{
			name:    "task with auto-merge",
			sources: components.ChoreSources{Tasks: []task.Task{runningTask(upgrade, true)}},
		},
	}
}

func kubernetesChoreTests() []choreTest {
	heldBack := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest,
		CompatibleVersion: kubernetesCompatible, UpgradeVersion: kubernetesCompatible,
	}
	stepwise := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest,
		CompatibleVersion: kubernetesCompatible, UpgradeVersion: "1.36.4",
	}
	upgrade := task.TaskSpec{Type: task.KubernetesUpgrade, Application: choreCluster}

	return []choreTest{
		{
			name:    "kubernetes held back by talos",
			sources: components.ChoreSources{Clusters: testClusters("v1.37.3", talosPinned, heldBack, talosUpToDate())},
			want:    []string{"P3 | Upgrade Kubernetes of cph02 to " + kubernetesCompatible + " | " + clusterURL + " | Upgrade"},
			detail:  kubernetesLatest + " needs a newer Talos release.",
		},
		{
			name:    "kubernetes one minor version at a time",
			sources: components.ChoreSources{Clusters: testClusters("v1.35.11", talosPinned, stepwise, talosUpToDate())},
			want:    []string{"P3 | Upgrade Kubernetes of cph02 to 1.36.4 | " + clusterURL + " | Upgrade"},
			detail:  "One minor version at a time up to " + kubernetesCompatible + ".",
		},
		{
			name: "kubernetes upgrade in progress",
			sources: components.ChoreSources{
				Clusters: testClusters("v1.37.3", talosPinned, heldBack, talosUpToDate()),
				Tasks:    []task.Task{runningTask(upgrade, true)},
			},
			want: []string{
				"P3 | Upgrade Kubernetes of cph02 to " + kubernetesCompatible + " | " + taskURL + " | Merging #7",
			},
		},
	}
}

func kubernetesLifecycleChoreTests() []choreTest {
	heldBack := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest,
		CompatibleVersion: kubernetesCompatible, UpgradeVersion: kubernetesCompatible,
	}
	latest := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest, CompatibleVersion: kubernetesLatest,
	}
	unknown := cluster.Lifecycle{Phase: cluster.Supported, LatestVersion: kubernetesLatest}
	unsupported := cluster.Lifecycle{
		Phase: cluster.Unsupported, LatestVersion: kubernetesLatest,
		CompatibleVersion: kubernetesCompatible, UpgradeVersion: "1.36.4",
	}

	return []choreTest{
		{
			name: "latest kubernetes supported by talos",
			sources: components.ChoreSources{
				Clusters: testClusters(kubernetesCompatible, talosPinned, heldBack, talosUpToDate()),
			},
		},
		{
			name:    "kubernetes compatibility unknown",
			sources: components.ChoreSources{Clusters: testClusters("v1.37.3", "v1.15.2", unknown, talosUpToDate())},
			want:    []string{"P3 | Upgrade Kubernetes of cph02 | " + clusterURL},
			detail:  "whether Talos v1.15.2 supports it is unknown",
		},
		{
			name: "kubernetes past its end of life",
			sources: components.ChoreSources{
				Clusters: testClusters("1.35.11", talosPinned, unsupported, talosUpToDate()),
			},
			want:   []string{"P1 | Upgrade Kubernetes of cph02 to 1.36.4 | " + clusterURL + " | Upgrade"},
			detail: "Out of support since",
		},
		{
			name:    "latest kubernetes",
			sources: components.ChoreSources{Clusters: testClusters("v"+kubernetesLatest, "", latest, talosUpToDate())},
		},
	}
}

func talosChoreTests() []choreTest {
	heldBack := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest, CompatibleVersion: kubernetesCompatible,
	}
	unknown := cluster.Lifecycle{Phase: cluster.Unknown}
	upgrade := task.TaskSpec{Type: task.TalosUpgrade, Application: choreCluster}

	return []choreTest{
		{
			name:    "outdated talos",
			sources: components.ChoreSources{Clusters: testClusters("", talosPinned, unknown, talosUpdate("v1.14.9"))},
			want:    []string{"P3 | Upgrade Talos of 3 nodes of cph02 to v1.14.9 | " + clusterURL + " | Upgrade"},
			detail:  "v1.15.2 is the latest release.",
		},
		{
			name: "talos upgrade in progress",
			sources: components.ChoreSources{
				Clusters: testClusters("", talosPinned, unknown, talosUpdate("v1.14.9")),
				Tasks:    []task.Task{runningTask(upgrade, true)},
			},
			want: []string{"P3 | Upgrade Talos of 3 nodes of cph02 to v1.14.9 | " + taskURL + " | Merging #7"},
		},
		{
			name:    "talos without a supported upgrade",
			sources: components.ChoreSources{Clusters: testClusters("v1.31.0", talosPinned, unknown, talosUpdate(""))},
			want:    []string{"P3 | Upgrade Talos of 3 nodes of cph02 to v1.15.2 | " + clusterURL},
			detail:  "is unknown or not supported.",
		},
		{
			name: "talos holding back kubernetes",
			sources: components.ChoreSources{
				Clusters: testClusters(kubernetesCompatible, talosPinned, heldBack, talosUpdate("v1.14.9")),
			},
			want:   []string{"P3 | Upgrade Talos of 3 nodes of cph02 to v1.14.9 | " + clusterURL + " | Upgrade"},
			detail: "Kubernetes " + kubernetesLatest + " is not supported by it.",
		},
	}
}

func chartChoreTests() []choreTest {
	upgrade := task.TaskSpec{Type: task.ChartUpgrade, Application: choreChart}
	release := task.TaskSpec{Type: task.ChartRelease, Application: choreChart}
	outdated := []service.Instance{instance("prd-cph02.platform", true), instance("dev-cph01.platform", false)}

	return []choreTest{
		{
			name:    "dependency updates",
			sources: components.ChoreSources{Charts: []chart.Chart{outdatedChart(1)}},
			want:    []string{"P4 | Upgrade the dependencies of cert-manager | /app/charts/cert-manager | Upgrade"},
			detail:  "cert-manager 1.18.0 → 1.19.2",
		},
		{
			name: "dependency updates in progress",
			sources: components.ChoreSources{
				Charts: []chart.Chart{outdatedChart(1)},
				Tasks:  []task.Task{runningTask(upgrade, true)},
			},
			want: []string{"P4 | Upgrade the dependencies of cert-manager | " + taskURL + " | Merging #7"},
		},
		{
			name:    "pending release",
			sources: components.ChoreSources{Charts: []chart.Chart{outdatedChart(0)}, Instances: outdated},
			want:    []string{"P2 | Release cert-manager 1.2.0 to 1 instance | /app/charts/cert-manager | Release"},
			detail:  "prd-cph02.platform",
		},
		{
			name: "release in progress",
			sources: components.ChoreSources{
				Charts:    []chart.Chart{outdatedChart(0)},
				Instances: outdated,
				Tasks:     []task.Task{runningTask(release, true)},
			},
			want: []string{"P2 | Release cert-manager 1.2.0 to 1 instance | " + taskURL + " | Merging #7"},
		},
	}
}

// reviewChoreTests checks that chores show the pull requests of their tasks
// in place of separate chores to review them.
func reviewChoreTests() []choreTest {
	upgrade := task.TaskSpec{Type: task.ChartUpgrade, Application: choreChart}
	release := task.TaskSpec{Type: task.ChartRelease, Application: choreChart}
	outdated := []service.Instance{instance("prd-cph02.platform", true)}

	return []choreTest{
		{
			name: "dependency updates in review",
			sources: components.ChoreSources{
				Charts: []chart.Chart{outdatedChart(1)},
				Tasks:  []task.Task{runningTask(upgrade, false)},
			},
			want: []string{"P2 | Upgrade the dependencies of cert-manager | " + taskURL + " | review #7"},
		},
		{
			name: "release in review",
			sources: components.ChoreSources{
				Charts:    []chart.Chart{outdatedChart(0)},
				Instances: outdated,
				Tasks:     []task.Task{runningTask(release, false)},
			},
			want: []string{"P2 | Release cert-manager 1.2.0 to 1 instance | " + taskURL + " | review #7"},
		},
		{
			name: "release queued",
			sources: components.ChoreSources{
				Charts:    []chart.Chart{outdatedChart(0)},
				Instances: outdated,
				Tasks:     []task.Task{queuedTask(release)},
			},
			want: []string{"P2 | Release cert-manager 1.2.0 to 1 instance | " + taskURL + " | Queued"},
		},
		{
			name: "release started",
			sources: components.ChoreSources{
				Charts:    []chart.Chart{outdatedChart(0)},
				Instances: outdated,
				Tasks:     []task.Task{startedTask(release)},
			},
			want: []string{"P2 | Release cert-manager 1.2.0 to 1 instance | " + taskURL + " | Opening pull request"},
		},
	}
}

// checksChoreTests checks that chores whose pull requests are merged
// automatically show whether they wait for their checks or the checks failed.
func checksChoreTests() []choreTest {
	upgrade := task.TaskSpec{Type: task.ChartUpgrade, Application: choreChart}

	return []choreTest{
		{
			name: "waiting for CI",
			sources: components.ChoreSources{
				Charts: []chart.Chart{outdatedChart(1)},
				Tasks:  []task.Task{checkedTask(upgrade, task.PullRequestChecksPending)},
			},
			want: []string{"P4 | Upgrade the dependencies of cert-manager | " + taskURL + " | Waiting for CI"},
		},
		{
			name: "checks passed",
			sources: components.ChoreSources{
				Charts: []chart.Chart{outdatedChart(1)},
				Tasks:  []task.Task{checkedTask(upgrade, task.PullRequestChecksPassed)},
			},
			want: []string{"P4 | Upgrade the dependencies of cert-manager | " + taskURL + " | Merging #7"},
		},
		{
			name: "checks failed",
			sources: components.ChoreSources{
				Charts: []chart.Chart{outdatedChart(1)},
				Tasks:  []task.Task{checkedTask(upgrade, task.PullRequestChecksFailed)},
			},
			want: []string{"P2 | Upgrade the dependencies of cert-manager | " + taskURL + " | checks failed #7"},
		},
	}
}

// orderChoreTests checks that the most urgent chores come first.
func orderChoreTests() []choreTest {
	unsupported := cluster.Lifecycle{
		Phase: cluster.Unsupported, LatestVersion: kubernetesLatest,
		CompatibleVersion: kubernetesCompatible, UpgradeVersion: kubernetesCompatible,
	}

	return []choreTest{{
		name: "most urgent first",
		sources: components.ChoreSources{
			Charts:   []chart.Chart{outdatedChart(1)},
			Clusters: testClusters("1.36.3", talosPinned, unsupported, talosUpdate("v1.14.9")),
			Tasks: []task.Task{runningTask(task.TaskSpec{
				Type: task.ChartRelease, Application: "dex",
			}, false)},
		},
		want: []string{
			"P1 | Upgrade Kubernetes of cph02 to " + kubernetesCompatible + " | " + clusterURL + " | Upgrade",
			"P2 | Release dex to all instances | " + taskURL + " | review #7",
			"P3 | Upgrade Talos of 3 nodes of cph02 to v1.14.9 | " + clusterURL + " | Upgrade",
			"P4 | Upgrade the dependencies of cert-manager | /app/charts/cert-manager | Upgrade",
		},
	}}
}

// outdatedChoreTests cover the pull requests with auto-merge that could not
// be brought up to date with the base branch.
func outdatedChoreTests() []choreTest {
	return []choreTest{{
		name: "outdated pull request",
		sources: components.ChoreSources{Outdated: []task.PullRequest{{
			Number: 9, Url: "https://github.com/pr/9", Title: "feat(up): add x", AutoMerge: true,
		}}},
		want:   []string{"P2 | Bring #9 up to date | https://github.com/pr/9"},
		detail: "feat(up): add x. Neither rebasing it nor merging the base branch into it worked",
	}}
}

// driftTaskID is the rollout of choreCluster that drifted in driftChoreTests.
const driftTaskID = "019af5d1-0000-7000-8000-000000000001"

// rolloutTask is a TalosRollout task of choreCluster called id, created
// minute minutes into the day, with steps that apply the config of nodes.
func rolloutTask(id string, minute int, phase task.TaskPhase, steps ...task.TaskStep) task.Task {
	return task.Task{
		Metadata: meta.ObjectMeta{Name: id},
		Spec:     task.TaskSpec{Type: task.TalosRollout, Application: choreCluster},
		Status: task.TaskStatus{
			Phase:     phase,
			Steps:     steps,
			CreatedAt: time.Date(2026, 12, 22, 0, minute, 0, 0, time.UTC),
		},
	}
}

// applyStep is the application of the config of node, ended in phase.
func applyStep(node string, phase task.TaskStepPhase) task.TaskStep {
	return task.TaskStep{Name: "ApplyConfig", Target: node, Phase: phase}
}

// driftChoreTests cover the nodes that rollouts could not reach, which a
// later rollout resolves.
func driftChoreTests() []choreTest {
	drifted := rolloutTask(driftTaskID, 1, task.TaskPhaseFailed,
		applyStep("a", task.TaskStepPhaseDrifted), applyStep("b", task.TaskStepPhaseSucceeded))
	driftURL := "/app/tasks/" + driftTaskID
	title := "Apply the config of cph02 to 1 drifted node"

	return []choreTest{
		{
			name:    "drifted node",
			sources: components.ChoreSources{Tasks: []task.Task{drifted}},
			want:    []string{"P2 | " + title + " | " + driftURL + " | Retry"},
			detail:  "a could not be reached",
		},
		{
			name: "retry applies the config",
			sources: components.ChoreSources{Tasks: []task.Task{
				rolloutTask(choreTaskID, 2, task.TaskPhaseFailed,
					applyStep("a", task.TaskStepPhaseSucceeded), applyStep("b", task.TaskStepPhaseFailed)),
				drifted,
			}},
		},
		{
			name: "next rollout completes",
			sources: components.ChoreSources{Tasks: []task.Task{
				drifted, rolloutTask(choreTaskID, 2, task.TaskPhaseCompleted),
			}},
		},
		{
			name: "rollout in progress",
			sources: components.ChoreSources{Tasks: []task.Task{
				drifted, rolloutTask(choreTaskID, 2, task.TaskPhaseRunning, applyStep("a", task.TaskStepPhaseRunning)),
			}},
			want: []string{"P2 | " + title + " | " + taskURL + " | Rolling out"},
		},
		{
			name: "later failure keeps the drift",
			sources: components.ChoreSources{Tasks: []task.Task{
				drifted, rolloutTask(choreTaskID, 2, task.TaskPhaseFailed, task.TaskStep{
					Name: "Plan", Target: choreCluster, Phase: task.TaskStepPhaseFailed,
				}),
			}},
			want: []string{"P2 | " + title + " | " + driftURL + " | Retry"},
		},
	}
}

func TestNewChores(t *testing.T) {
	t.Parallel()

	tests := slices.Concat(
		taskChoreTests(), kubernetesChoreTests(), kubernetesLifecycleChoreTests(), talosChoreTests(),
		chartChoreTests(), reviewChoreTests(), checksChoreTests(), outdatedChoreTests(), orderChoreTests(),
		driftChoreTests(),
	)

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			chores := components.NewChores(testCase.sources)

			got := make([]string, 0, len(chores))
			details := make([]string, 0, len(chores))

			for _, chore := range chores {
				line := chore.Priority.String() + " | " + chore.Title + " | " + string(chore.Href)

				switch {
				case chore.Progress() != "":
					line += " | " + chore.Progress()
				case chore.State == components.ChoreReview:
					line += " | review #" + strconv.Itoa(chore.PullRequest.Number)
				case chore.State == components.ChoreFailing:
					line += " | checks failed #" + strconv.Itoa(chore.PullRequest.Number)
				case chore.Action != nil:
					line += " | " + chore.Action.Label
				}

				got = append(got, line)
				details = append(details, chore.Detail)
			}

			if strings.Join(got, "\n") != strings.Join(testCase.want, "\n") {
				t.Fatalf("got chores\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(testCase.want, "\n"))
			}

			if !strings.Contains(strings.Join(details, "\n"), testCase.detail) {
				t.Fatalf("got details %q, want %q", details, testCase.detail)
			}
		})
	}
}

func TestChoresEmpty(t *testing.T) {
	t.Parallel()

	var html strings.Builder

	err := components.Chores(nil).Render(t.Context(), &html)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}

	if !strings.Contains(html.String(), "Nothing to do") {
		t.Errorf("empty chore list does not say so:\n%s", html.String())
	}
}

func TestChoreActions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		enabled bool
		want    string
	}{
		{name: "enabled", enabled: true, want: `<input type="hidden" name="application" value="cert-manager">`},
		{name: "disabled", want: `disabled title="Tasks require a GitHub App."`},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			chores := components.NewChores(components.ChoreSources{
				TasksEnabled: testCase.enabled,
				Charts:       []chart.Chart{outdatedChart(1)},
			})

			var html strings.Builder

			err := components.Chores(chores).Render(t.Context(), &html)
			if err != nil {
				t.Fatalf("Render() error = %v", err)
			}

			if !strings.Contains(html.String(), testCase.want) {
				t.Errorf("chores do not contain %q:\n%s", testCase.want, html.String())
			}
		})
	}
}
