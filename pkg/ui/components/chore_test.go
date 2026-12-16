package components_test

import (
	"slices"
	"strings"
	"testing"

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
	clusterURL           = "/app/clusters/cph02"
)

// choreTest are sources and the chores they must result in, as
// "<priority> | <title> | <badge> | <href>", followed by " | <action>" if a
// button starts a task.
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

func testClusters(kubernetes, talos string, lifecycle cluster.Lifecycle, state cluster.TalosState) []cluster.Cluster {
	return []cluster.Cluster{{
		Metadata: meta.ObjectMeta{Name: "cph02"},
		Spec:     cluster.ClusterSpec{KubernetesVersion: kubernetes, TalosVersion: talos},
		Status: cluster.ClusterStatus{
			Nodes:      3,
			Kubernetes: lifecycle,
			Talos:      cluster.TalosStatus{State: state, LatestVersion: "v1.15.2"},
		},
	}}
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
			want: []string{
				"P2 | Review and enable auto-merge of #7 to schedule its release | no auto-merge | https://github.com/pr/7",
			},
		},
		{
			name:    "task with auto-merge",
			sources: components.ChoreSources{Tasks: []task.Task{runningTask(upgrade, true)}},
		},
	}
}

func kubernetesChoreTests() []choreTest {
	latest := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest, CompatibleVersion: kubernetesLatest,
	}
	heldBack := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest, CompatibleVersion: kubernetesCompatible,
	}
	unknown := cluster.Lifecycle{Phase: cluster.Supported, LatestVersion: kubernetesLatest}
	unsupported := cluster.Lifecycle{
		Phase: cluster.Unsupported, LatestVersion: kubernetesLatest, CompatibleVersion: kubernetesCompatible,
	}

	return []choreTest{
		{
			name:    "kubernetes held back by talos",
			sources: components.ChoreSources{Clusters: testClusters("v1.37.3", talosPinned, heldBack, cluster.TalosUpToDate)},
			want:    []string{"P3 | Upgrade Kubernetes of cph02 to " + kubernetesCompatible + " | update | " + clusterURL},
			detail:  kubernetesLatest + " needs a newer Talos release.",
		},
		{
			name: "latest kubernetes supported by talos",
			sources: components.ChoreSources{
				Clusters: testClusters(kubernetesCompatible, talosPinned, heldBack, cluster.TalosUpToDate),
			},
		},
		{
			name:    "kubernetes compatibility unknown",
			sources: components.ChoreSources{Clusters: testClusters("v1.37.3", "v1.15.2", unknown, cluster.TalosUpToDate)},
			want:    []string{"P3 | Upgrade Kubernetes of cph02 | update | " + clusterURL},
			detail:  "whether Talos v1.15.2 supports it is unknown",
		},
		{
			name: "kubernetes past its end of life",
			sources: components.ChoreSources{
				Clusters: testClusters("1.35.11", talosPinned, unsupported, cluster.TalosUpToDate),
			},
			want: []string{"P1 | Upgrade Kubernetes of cph02 to " + kubernetesCompatible + " | End of life | " + clusterURL},
		},
		{
			name:    "latest kubernetes",
			sources: components.ChoreSources{Clusters: testClusters("v"+kubernetesLatest, "", latest, cluster.TalosUnknown)},
		},
	}
}

func talosChoreTests() []choreTest {
	heldBack := cluster.Lifecycle{
		Phase: cluster.Supported, LatestVersion: kubernetesLatest, CompatibleVersion: kubernetesCompatible,
	}

	return []choreTest{
		{
			name: "outdated talos",
			sources: components.ChoreSources{
				Clusters: testClusters("", talosPinned, cluster.Lifecycle{Phase: cluster.Unknown}, cluster.TalosUpdateAvailable),
			},
			want: []string{"P3 | Upgrade Talos of 3 nodes of cph02 to v1.15.2 | update | " + clusterURL},
		},
		{
			name: "talos holding back kubernetes",
			sources: components.ChoreSources{
				Clusters: testClusters(kubernetesCompatible, talosPinned, heldBack, cluster.TalosUpdateAvailable),
			},
			want:   []string{"P3 | Upgrade Talos of 3 nodes of cph02 to v1.15.2 | update | " + clusterURL},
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
			want:    []string{"P4 | Upgrade the dependencies of cert-manager | 1 update | /app/charts/cert-manager | Upgrade"},
			detail:  "cert-manager 1.18.0 → 1.19.2",
		},
		{
			name: "dependency updates in progress",
			sources: components.ChoreSources{
				Charts: []chart.Chart{outdatedChart(1)},
				Tasks:  []task.Task{runningTask(upgrade, true)},
			},
			want: []string{"P4 | Upgrade the dependencies of cert-manager | in progress | /app/tasks/" + choreTaskID},
		},
		{
			name:    "pending release",
			sources: components.ChoreSources{Charts: []chart.Chart{outdatedChart(0)}, Instances: outdated},
			want: []string{
				"P2 | Release cert-manager 1.2.0 to 1 instance | pending release | /app/charts/cert-manager | Release",
			},
			detail: "prd-cph02.platform",
		},
		{
			name: "release in progress",
			sources: components.ChoreSources{
				Charts:    []chart.Chart{outdatedChart(0)},
				Instances: outdated,
				Tasks:     []task.Task{runningTask(release, true)},
			},
			want: []string{"P2 | Release cert-manager 1.2.0 to 1 instance | in progress | /app/tasks/" + choreTaskID},
		},
	}
}

// orderChoreTests checks that the most urgent chores come first.
func orderChoreTests() []choreTest {
	unsupported := cluster.Lifecycle{
		Phase: cluster.Unsupported, LatestVersion: kubernetesLatest, CompatibleVersion: kubernetesCompatible,
	}

	return []choreTest{{
		name: "most urgent first",
		sources: components.ChoreSources{
			Charts:   []chart.Chart{outdatedChart(1)},
			Clusters: testClusters("1.35.11", talosPinned, unsupported, cluster.TalosUpdateAvailable),
			Tasks: []task.Task{runningTask(task.TaskSpec{
				Type: task.ChartRelease, Application: "dex",
			}, false)},
		},
		want: []string{
			"P1 | Upgrade Kubernetes of cph02 to " + kubernetesCompatible + " | End of life | " + clusterURL,
			"P2 | Review and enable auto-merge of #7 to schedule its release | no auto-merge | https://github.com/pr/7",
			"P3 | Upgrade Talos of 3 nodes of cph02 to v1.15.2 | update | " + clusterURL,
			"P4 | Upgrade the dependencies of cert-manager | 1 update | /app/charts/cert-manager | Upgrade",
		},
	}}
}

func TestNewChores(t *testing.T) {
	t.Parallel()

	tests := slices.Concat(
		taskChoreTests(), kubernetesChoreTests(), talosChoreTests(), chartChoreTests(), orderChoreTests(),
	)

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			chores := components.NewChores(testCase.sources)

			got := make([]string, 0, len(chores))
			details := make([]string, 0, len(chores))

			for _, chore := range chores {
				line := chore.Priority.String() + " | " + chore.Title + " | " + chore.Badge + " | " + string(chore.Href)
				if chore.Action != nil {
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
