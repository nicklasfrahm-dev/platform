package ui_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
)

// doneTask is a completed upgrade of the dex chart.
const doneTask = "019af5d2-3c4e-7a1b-9c2d-000000000001"

// dexPullRequest is the title of the pull requests of the fake tasks.
const dexPullRequest = "feat(charts): upgrade dependencies of dex"

// dexTitle is the title that the fake tasks show for their pull requests,
// without the type and scope of the conventional commit.
const dexTitle = "Upgrade dependencies of dex"

// runningTask is the next task the fake creates or that is running.
const runningTask = "019af5d2-3c4e-7a1b-9c2d-000000000002"

// fakeTasks keeps tasks in memory and opens pull requests instantly.
type fakeTasks struct {
	mu      sync.Mutex
	enabled bool
	tasks   []task.Task
	changes *pubsub.Broker[struct{}]
}

func newFakeTasks() *fakeTasks {
	return &fakeTasks{enabled: true, tasks: []task.Task{newFakeTask(doneTask, task.TaskPhaseCompleted)}}
}

func newFakeTask(name string, phase task.TaskPhase) task.Task {
	return task.Task{
		Metadata: meta.ObjectMeta{Name: name},
		Spec:     task.TaskSpec{Type: task.ChartUpgrade, Application: dex},
		Status: task.TaskStatus{
			Phase:     phase,
			CreatedAt: time.Unix(0, 0),
			UpdatedAt: time.Unix(0, 0),
			PullRequest: &task.PullRequest{
				Number: 42,
				Url:    "https://github.com/nicklasfrahm-dev/platform/pull/42",
				Title:  dexPullRequest,
				Branch: task.BranchPrefix + name,
				State:  task.PullRequestStateMerged,
			},
		},
	}
}

func (f *fakeTasks) Enabled() bool { return f.enabled }

func (*fakeTasks) Outdated() []task.PullRequest { return nil }

func (f *fakeTasks) List(context.Context) (task.TaskList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return task.TaskList{Items: append([]task.Task(nil), f.tasks...)}, nil
}

func (f *fakeTasks) Get(_ context.Context, name string) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, t := range f.tasks {
		if t.Metadata.Name == name {
			return t, nil
		}
	}

	return task.Task{}, fmt.Errorf("%w: %s", task.ErrNotFound, name)
}

func (f *fakeTasks) Create(_ context.Context, spec task.TaskSpec) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !f.enabled {
		return task.Task{}, task.ErrDisabled
	}

	if spec.Type != task.ChartUpgrade || spec.Application != dex {
		return task.Task{}, fmt.Errorf("%w: unsupported", task.ErrInvalid)
	}

	if active, ok := task.Active(f.tasks, spec); ok {
		return task.Task{}, fmt.Errorf("%w: %s", task.ErrConflict, active.Metadata.Name)
	}

	created := newFakeTask(fmt.Sprintf("019af5d2-3c4e-7a1b-9c2d-%012d", len(f.tasks)+1), task.TaskPhaseRunning)
	f.tasks = append(f.tasks, created)

	return created, nil
}

func (f *fakeTasks) Retry(ctx context.Context, name string) (task.Task, error) {
	failed, err := f.Get(ctx, name)
	if err != nil {
		return task.Task{}, err
	}

	if failed.Status.Phase != task.TaskPhaseFailed {
		return task.Task{}, fmt.Errorf("%w: not failed", task.ErrInvalid)
	}

	return f.Create(ctx, failed.Spec)
}

func (f *fakeTasks) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for index, t := range f.tasks {
		if t.Metadata.Name != name {
			continue
		}

		if !task.Ended(t.Status.Phase) {
			return fmt.Errorf("%w: not ended", task.ErrInvalid)
		}

		f.tasks = slices.Delete(f.tasks, index, index+1)

		return nil
	}

	return fmt.Errorf("%w: %s", task.ErrNotFound, name)
}

// taskResponse is the response to a submitted task form.
type taskResponse struct {
	status int
	header http.Header
	body   string
}

// taskForm is the form that creates a task of the given type for dex.
func taskForm(taskType string) url.Values {
	return url.Values{"type": {taskType}, "application": {dex}}
}

// postTask submits the form that creates a task without following redirects.
func postTask(t *testing.T, server *httptest.Server, form url.Values, header http.Header) taskResponse {
	t.Helper()

	return postForm(t, server, "/app/tasks", form, header)
}

// postForm submits a form to path on server without following redirects.
func postForm(t *testing.T, server *httptest.Server, path string, form url.Values, header http.Header) taskResponse {
	t.Helper()

	body := strings.NewReader(form.Encode())

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	maps.Copy(req.Header, header)

	client := &http.Client{
		Transport:     server.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return taskResponse{status: resp.StatusCode, header: resp.Header, body: string(data)}
}

type createTaskTest struct {
	name     string
	form     url.Values
	header   http.Header
	status   int
	location string
	body     string
}

func createTaskTests() []createTaskTest {
	upgradeDex := taskForm(string(task.ChartUpgrade))
	htmx := http.Header{"Hx-Request": {"true"}}

	return []createTaskTest{
		// Starting a task stays on the chart, which then shows the task.
		{name: "form", form: upgradeDex, status: http.StatusSeeOther, location: "/app/charts/dex"},
		{name: "htmx", form: upgradeDex, header: htmx, status: http.StatusOK},
		{name: "htmx error", form: taskForm("Unknown"), header: htmx, status: http.StatusOK, body: `role="alert"`},
		{name: "form error", form: taskForm("Unknown"), status: http.StatusUnprocessableEntity, body: "invalid task"},
		{
			name:   "cross-origin",
			form:   upgradeDex,
			header: crossSite(),
			status: http.StatusForbidden,
		},
	}
}

func TestCreateTask(t *testing.T) {
	t.Parallel()

	for _, testCase := range createTaskTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServer(t)

			resp := postTask(t, server, testCase.form, testCase.header)
			if resp.status != testCase.status {
				t.Fatalf("got status %d, want %d: %s", resp.status, testCase.status, resp.body)
			}

			if got := resp.header.Get("Location"); got != testCase.location {
				t.Errorf("got Location %q, want %q", got, testCase.location)
			}

			// The stream swaps in the task; a reload would show the skeletons.
			if got := resp.header.Get("Hx-Refresh"); got != "" {
				t.Errorf("got HX-Refresh %q, want none", got)
			}

			if !strings.Contains(resp.body, testCase.body) {
				t.Errorf("body does not contain %q:\n%s", testCase.body, resp.body)
			}
		})
	}
}

// Shared by the tests of the actions that start tasks.
const (
	taskRunningCase = "task running"
	disabledCase    = "disabled"
	disabledButton  = `disabled title="Tasks require a GitHub App."`
)

func TestChartUpgradeAction(t *testing.T) {
	t.Parallel()

	running := newFakeTasks()
	running.tasks = append(running.tasks, newFakeTask(runningTask, task.TaskPhaseRunning))

	const openTasks = "Open tasks"

	// Completed tasks are not open, so only a running task shows the panel.
	tests := []struct {
		name   string
		tasks  *fakeTasks
		want   []string
		absent string
	}{
		{name: "update available", tasks: newFakeTasks(), want: []string{`hx-post="/app/tasks"`}, absent: openTasks},
		{name: taskRunningCase, tasks: running, want: []string{`href="/app/tasks/` + runningTask + `"`, openTasks}},
		{
			name:   disabledCase,
			tasks:  &fakeTasks{},
			want:   []string{disabledButton},
			absent: openTasks,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServerWithTasks(t, testCase.tasks)

			_, data := openStream(t, server, "/app/events/charts/dex").next(t, 3)
			for _, want := range testCase.want {
				if !strings.Contains(data, want) {
					t.Errorf("chart does not contain %q:\n%s", want, data)
				}
			}

			if testCase.absent != "" && strings.Contains(data, testCase.absent) {
				t.Errorf("chart contains %q:\n%s", testCase.absent, data)
			}
		})
	}
}

func TestTaskTableDisabled(t *testing.T) {
	t.Parallel()

	server, _ := newTestServerWithTasks(t, &fakeTasks{})

	_, data := openStream(t, server, "/app/events/tasks").next(t, 3)
	if !strings.Contains(data, "GitHub App") {
		t.Fatalf("tasks do not explain that a GitHub App is missing:\n%s", data)
	}
}

func TestTaskTableTitles(t *testing.T) {
	t.Parallel()

	// A task that failed before opening its pull request has no title.
	failed := newFakeTask(runningTask, task.TaskPhaseFailed)
	failed.Status.PullRequest = nil

	server, _ := newTestServerWithTasks(t, &fakeTasks{enabled: true, tasks: []task.Task{
		newFakeTask(doneTask, task.TaskPhaseCompleted),
		failed,
	}})

	_, data := openStream(t, server, "/app/events/tasks").next(t, 3)
	for _, want := range []string{dexTitle, "Upgrade the dependencies of dex"} {
		if !strings.Contains(data, want) {
			t.Errorf("tasks do not contain %q:\n%s", want, data)
		}
	}
}

func TestTaskPageTitle(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	// The ID is shown until the stream sends the title of the task.
	body := get(t, server, "/app/tasks/"+doneTask)

	want := `<span sse-swap="title" hx-swap="innerHTML" data-document-title>` + doneTask + `</span>`
	if !strings.Contains(body, want) {
		t.Fatalf("page does not contain %s:\n%s", want, body)
	}
}

// The steps that TalosRollout tasks roll out a node with.
const (
	stepUpgradeTalos   = "UpgradeTalos"
	stepWaitForUpgrade = "WaitForUpgrade"
	stepApplyConfig    = "ApplyConfig"
)

// Markers of the rollout on the page of a cluster.
const (
	clusterRolloutClass = `class="cluster-rollout"`
	rolloutSummaryClass = `class="lifecycle-summary rollout-summary"`
	// kubernetesPanelEnd is the footnote that ends the Kubernetes panel,
	// which comes before the Talos panel.
	kubernetesPanelEnd = "endoflife.date"
	talosSummaryClass  = `class="lifecycle-summary talos-updateAvailable"`
)

// The panels of the page of a cluster that show its rollout.
const (
	talosPanel      = "Talos"
	kubernetesPanel = "Kubernetes"
)

// clusterRollout returns a TalosRollout of the cluster named application
// that planned upgrades and steps.
func clusterRollout(
	name, application string, phase task.TaskPhase, upgrades []task.TaskUpgrade, steps []task.TaskStep,
) task.Task {
	rollout := rolloutTask(name, phase, &task.TaskCommit{Sha: "9f2c1e4b7a0d3c6e8f1a2b3c4d5e6f708192a3b4"})
	rollout.Spec.Application = application
	rollout.Status.Upgrades = upgrades
	rollout.Status.Steps = steps

	return rollout
}

// rolloutSteps returns the steps of a rollout of a node, of which one of four
// succeeded and the next is in phase.
func rolloutSteps(phase task.TaskStepPhase) []task.TaskStep {
	const node = "nuc-0001"

	return []task.TaskStep{
		{Name: "Plan", Phase: task.TaskStepPhaseSucceeded},
		{Name: stepUpgradeTalos, Target: node, Phase: phase},
		{Name: stepWaitForUpgrade, Target: node, Phase: task.TaskStepPhasePending},
		{Name: stepApplyConfig, Target: node, Phase: task.TaskStepPhasePending},
	}
}

type clusterRolloutTest struct {
	name   string
	tasks  []task.Task
	want   []string
	absent []string
	// panel is the panel that shows the rollout, if any.
	panel string
}

// clusterRolloutPanelTests are rollouts that the panel of what they upgrade
// shows: Kubernetes only if they upgrade it but not Talos.
func clusterRolloutPanelTests() []clusterRolloutTest {
	talos := []task.TaskUpgrade{task.TaskUpgradeTalos}
	kubernetes := []task.TaskUpgrade{task.TaskUpgradeKubernetes}
	running := rolloutSteps(task.TaskStepPhaseRunning)

	return []clusterRolloutTest{
		{
			name:   "completed",
			tasks:  []task.Task{clusterRollout(plannedRollout, location, task.TaskPhaseCompleted, talos, running)},
			absent: []string{clusterRolloutClass},
		},
		{
			name:   "other cluster",
			tasks:  []task.Task{clusterRollout(plannedRollout, rolledCluster, task.TaskPhaseRunning, talos, running)},
			absent: []string{clusterRolloutClass},
		},
		{
			name:  "talos",
			tasks: []task.Task{clusterRollout(plannedRollout, location, task.TaskPhaseRunning, talos, running)},
			want: []string{
				`href="/app/tasks/` + plannedRollout + `"`, "9f2c1e4", `aria-valuenow="25"`, "Rolling out",
				rolloutSummaryClass, "Rolling out Talos v1.14.7 to the nodes.",
			},
			absent: []string{talosSummaryClass},
			panel:  talosPanel,
		},
		{
			name:  "config",
			tasks: []task.Task{clusterRollout(plannedRollout, location, task.TaskPhaseRunning, nil, running)},
			panel: talosPanel,
		},
		{
			name:   kubernetesPanel,
			tasks:  []task.Task{clusterRollout(plannedRollout, location, task.TaskPhaseRunning, kubernetes, running)},
			want:   []string{talosSummaryClass},
			absent: []string{rolloutSummaryClass},
			panel:  kubernetesPanel,
		},
		{
			name: "talos and kubernetes",
			tasks: []task.Task{clusterRollout(plannedRollout, location, task.TaskPhaseRunning,
				[]task.TaskUpgrade{task.TaskUpgradeTalos, task.TaskUpgradeKubernetes}, running)},
			panel: talosPanel,
		},
	}
}

// clusterRolloutStateTests are rollouts that are queued or drifted.
func clusterRolloutStateTests() []clusterRolloutTest {
	running := clusterRollout(plannedRollout, location, task.TaskPhaseRunning, nil,
		rolloutSteps(task.TaskStepPhaseRunning))
	queued := clusterRollout(queuedRollout, location, task.TaskPhaseOpen, nil, nil)
	queued.Status.Commit = nil

	return []clusterRolloutTest{
		{
			name:   "queued behind running",
			tasks:  []task.Task{queued, running},
			want:   []string{`href="/app/tasks/` + plannedRollout + `"`},
			absent: []string{queuedRollout},
			panel:  talosPanel,
		},
		{
			name:  "queued",
			tasks: []task.Task{queued},
			want: []string{
				`href="/app/tasks/` + queuedRollout + `"`, "Rollout queued",
				"A rollout of Talos v1.14.7 to the nodes is queued.",
			},
			absent: []string{`role="progressbar"`, "Rolling out"},
			panel:  talosPanel,
		},
		{
			name: "drifted",
			tasks: []task.Task{clusterRollout(plannedRollout, location, task.TaskPhaseRunning, nil,
				rolloutSteps(task.TaskStepPhaseDrifted))},
			want:  []string{"steps-progress-warning"},
			panel: talosPanel,
		},
	}
}

// createdAt returns rollout as created seconds after the epoch.
func createdAt(rollout task.Task, seconds int64) task.Task {
	rollout.Status.CreatedAt = time.Unix(seconds, 0)

	return rollout
}

// clusterRolloutFailedTests are rollouts of which the last one failed, which
// the cluster shows until a later one succeeds.
func clusterRolloutFailedTests() []clusterRolloutTest {
	const rolloutFailed = "Rollout failed"

	steps := rolloutSteps(task.TaskStepPhaseFailed)
	failed := createdAt(clusterRollout(plannedRollout, location, task.TaskPhaseFailed, nil, steps), 1)
	completed := clusterRollout(doneTask, location, task.TaskPhaseCompleted, nil,
		rolloutSteps(task.TaskStepPhaseSucceeded))
	queued := clusterRollout(queuedRollout, location, task.TaskPhaseOpen, nil, nil)
	kubernetes := clusterRollout(plannedRollout, location, task.TaskPhaseFailed,
		[]task.TaskUpgrade{task.TaskUpgradeKubernetes}, steps)

	return []clusterRolloutTest{
		{
			name:  "failed",
			tasks: []task.Task{failed},
			want: []string{
				`href="/app/tasks/` + plannedRollout + `"`, rolloutFailed, "steps-progress-danger",
				"rollout-summary-failed", "The rollout of Talos v1.14.7 to the nodes failed.",
			},
			panel: talosPanel,
		},
		{
			name:   "failed kubernetes",
			tasks:  []task.Task{kubernetes},
			want:   []string{rolloutFailed, talosSummaryClass},
			absent: []string{"rollout-summary-failed"},
			panel:  kubernetesPanel,
		},
		{
			name:   "succeeded after failure",
			tasks:  []task.Task{failed, createdAt(completed, 2)},
			absent: []string{clusterRolloutClass},
		},
		{
			name:  "failed after success",
			tasks: []task.Task{createdAt(completed, 0), failed},
			want:  []string{rolloutFailed},
			panel: talosPanel,
		},
		{
			name:   "retry queued",
			tasks:  []task.Task{failed, createdAt(queued, 2)},
			want:   []string{"Rollout queued"},
			absent: []string{rolloutFailed},
			panel:  talosPanel,
		},
	}
}

// assertRolloutPanel checks that the panel of a cluster shows its rollout.
func assertRolloutPanel(t *testing.T, data, panel string) {
	t.Helper()

	rollout, end := strings.Index(data, clusterRolloutClass), strings.Index(data, kubernetesPanelEnd)

	switch {
	case panel == "":
	case strings.Count(data, clusterRolloutClass) != 1:
		t.Errorf("cluster shows %d rollouts, want 1:\n%s", strings.Count(data, clusterRolloutClass), data)
	case panel == kubernetesPanel && rollout > end, panel == talosPanel && rollout < end:
		t.Errorf("cluster does not show the rollout in the %s panel:\n%s", panel, data)
	}
}

// TestClusterRollout checks that a cluster links its rollout in progress,
// the running one before those that are queued, or its last one if it
// failed, with how far it got, in the panel of what it upgrades.
func TestClusterRollout(t *testing.T) {
	t.Parallel()

	tests := slices.Concat(clusterRolloutPanelTests(), clusterRolloutStateTests(), clusterRolloutFailedTests())

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServerWithTasks(t, &fakeTasks{enabled: true, tasks: testCase.tasks})

			_, data := openStream(t, server, "/app/events/clusters/"+location).next(t, 3)
			for _, want := range testCase.want {
				if !strings.Contains(data, want) {
					t.Errorf("cluster does not contain %q:\n%s", want, data)
				}
			}

			for _, absent := range testCase.absent {
				if strings.Contains(data, absent) {
					t.Errorf("cluster contains %q:\n%s", absent, data)
				}
			}

			assertRolloutPanel(t, data, testCase.panel)
		})
	}
}

func TestChartReleaseAction(t *testing.T) {
	t.Parallel()

	releasing := newFakeTask(runningTask, task.TaskPhaseRunning)
	releasing.Spec = task.TaskSpec{Type: task.ChartRelease, Application: dex}

	running := newFakeTasks()
	running.tasks = append(running.tasks, releasing)

	const release = "Release to 1 instance"

	tests := []struct {
		name  string
		tasks *fakeTasks
		want  []string
	}{
		{
			name:  "outdated instance",
			tasks: newFakeTasks(),
			want:  []string{clusterName, dexLatest + " available", `value="ChartRelease"`, release},
		},
		{name: taskRunningCase, tasks: running, want: []string{`href="/app/tasks/` + runningTask + `"`, "Open tasks"}},
		{name: disabledCase, tasks: &fakeTasks{}, want: []string{disabledButton, release}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServerWithTasks(t, testCase.tasks)

			_, data := openStream(t, server, "/app/events/charts/dex").next(t, 3)
			for _, want := range testCase.want {
				if !strings.Contains(data, want) {
					t.Errorf("chart does not contain %q:\n%s", want, data)
				}
			}
		})
	}
}

func TestChartTableRelease(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	// The only instance of the chart deploys an older version.
	_, data := openStream(t, server, "/app/events/charts").next(t, 3)
	if !strings.Contains(data, "pending release") {
		t.Fatalf("charts do not show the pending release:\n%s", data)
	}
}

func TestInstanceVersionLinksChart(t *testing.T) {
	t.Parallel()

	const link = `class="badge-link" href="/app/charts/dex"`

	tests := []struct {
		path   string
		events int
	}{
		{path: dexStream, events: 4},
		{path: instancesStream, events: 3},
	}

	for _, testCase := range tests {
		t.Run(testCase.path, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServer(t)

			_, data := openStream(t, server, testCase.path).next(t, testCase.events)
			if !strings.Contains(data, link) || !strings.Contains(data, dexLatest+" available") {
				t.Errorf("newer version does not link the chart:\n%s", data)
			}
		})
	}
}

func (f *fakeTasks) Subscribe() (<-chan struct{}, func()) {
	return f.broker().Subscribe()
}

// broker returns the broker announcing changes, creating it on first use so
// that the zero value of fakeTasks works.
func (f *fakeTasks) broker() *pubsub.Broker[struct{}] {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.changes == nil {
		f.changes = pubsub.NewBroker[struct{}]()
	}

	return f.changes
}

func TestTaskStreamRendersChanges(t *testing.T) {
	t.Parallel()

	tasks := newFakeTasks()
	server, _ := newTestServerWithTasks(t, tasks)
	stream := openStream(t, server, "/app/events/tasks")

	stream.next(t, 3)

	// The heartbeat of the test router is an hour, so only the change can
	// render the tasks again.
	tasks.broker().Publish(struct{}{})

	names, _ := stream.next(t, 3)
	if names[0] != "tasks" {
		t.Fatalf("got events %v after tasks changed, want tasks first", names)
	}
}

// The rollouts of TestTaskRollouts: one that planned its commit and one that
// is queued.
const (
	plannedRollout = "019af5d2-3c4e-7a1b-9c2d-000000000003"
	queuedRollout  = "019af5d2-3c4e-7a1b-9c2d-000000000004"
	rolledCluster  = "prd-cph02"
)

// rolloutTask returns a TalosRollout of rolledCluster called name, which
// rolls out commit unless it is nil.
func rolloutTask(name string, phase task.TaskPhase, commit *task.TaskCommit) task.Task {
	return task.Task{
		Metadata: meta.ObjectMeta{Name: name},
		Spec:     task.TaskSpec{Type: task.TalosRollout, Application: rolledCluster},
		Status: task.TaskStatus{
			Phase: phase, CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), Commit: commit,
		},
	}
}

func TestTaskRollouts(t *testing.T) {
	t.Parallel()

	commit := task.TaskCommit{
		Sha:   "9f2c1e4b7a0d3c6e8f1a2b3c4d5e6f708192a3b4",
		Title: "feat(config): upgrade prd-cph02 to talos v1.14.8",
		Url:   "https://github.com/example/platform/commit/9f2c1e4b7a0d3c6e8f1a2b3c4d5e6f708192a3b4",
	}

	server, _ := newTestServerWithTasks(t, &fakeTasks{enabled: true, tasks: []task.Task{
		rolloutTask(plannedRollout, task.TaskPhaseRunning, &commit),
		rolloutTask(queuedRollout, task.TaskPhaseOpen, nil),
	}})

	// A rollout is titled by its commit, or by what it does until it
	// planned one.
	_, list := openStream(t, server, "/app/events/tasks").next(t, 3)
	// The type and scope of the conventional commit are left out.
	for _, want := range []string{
		"Upgrade prd-cph02 to talos v1.14.8", commit.Url, ">9f2c1e4<", "Roll out " + rolledCluster,
	} {
		if !strings.Contains(list, want) {
			t.Errorf("tasks do not contain %q:\n%s", want, list)
		}
	}

	_, detail := openStream(t, server, "/app/events/tasks/"+plannedRollout).next(t, 4)
	for _, want := range []string{"Commit", commit.Url, `href="/app/clusters/` + rolledCluster + `"`} {
		if !strings.Contains(detail, want) {
			t.Errorf("task does not contain %q:\n%s", want, detail)
		}
	}

	if strings.Contains(detail, "No pull request") {
		t.Errorf("task of a rollout mentions a pull request:\n%s", detail)
	}
}

func TestTaskSteps(t *testing.T) {
	t.Parallel()

	const node = "seeedcm4-0001"

	started := time.Date(2026, 12, 18, 16, 18, 25, 0, time.UTC)
	upgraded := started.Add(41 * time.Second)

	running := rolloutTask(plannedRollout, task.TaskPhaseRunning, nil)
	running.Status.Steps = []task.TaskStep{
		{
			Name: stepUpgradeTalos, Target: node, Phase: task.TaskStepPhaseSucceeded,
			StartedAt: &started, CompletedAt: &upgraded,
		},
		{Name: stepWaitForUpgrade, Target: node, Phase: task.TaskStepPhaseRunning, StartedAt: &upgraded},
		{Name: stepApplyConfig, Target: node, Phase: task.TaskStepPhasePending},
	}

	server, _ := newTestServerWithTasks(t, &fakeTasks{enabled: true, tasks: []task.Task{
		running,
		rolloutTask(queuedRollout, task.TaskPhaseOpen, nil),
	}})

	// A running task shows its steps, how far it got and how long the
	// completed steps took.
	_, detail := openStream(t, server, "/app/events/tasks/"+plannedRollout).next(t, 4)
	for _, want := range []string{
		"Steps", ">1/3<", node, ">41s<", `class="spinner"`, `datetime="2026-12-18T16:19:06Z"`,
		`id="step-0"`, " 1 pending step</summary>", "data-keep-open", "lucide-chevron-right",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("task does not contain %q:\n%s", want, detail)
		}
	}

	// The steps that started are a log, the latest first, followed by the
	// collapsed steps that are pending.
	order := []string{stepWaitForUpgrade, stepUpgradeTalos, `<details id="steps-pending"`, stepApplyConfig}
	for i := 1; i < len(order); i++ {
		if strings.Index(detail, order[i-1]) > strings.Index(detail, order[i]) {
			t.Errorf("task shows %q after %q, want %q:\n%s", order[i-1], order[i], order, detail)
		}
	}

	// Tasks without steps show none.
	_, queued := openStream(t, server, "/app/events/tasks/"+queuedRollout).next(t, 4)
	if strings.Contains(queued, `class="steps"`) {
		t.Errorf("task without steps shows steps:\n%s", queued)
	}
}

// failedTask is a failed upgrade of the dex chart, which can be retried.
const failedTask = "019af5d2-3c4e-7a1b-9c2d-000000000101"

// retriedTask is the task that retrying failedTask creates, the third task
// of the fake.
const retriedTask = "019af5d2-3c4e-7a1b-9c2d-000000000003"

type retryTaskTest struct {
	name   string
	id     string
	header http.Header
	// running adds an equal task that is running.
	running  bool
	status   int
	location string
	redirect string
	body     string
}

func retryTaskTests() []retryTaskTest {
	htmx := http.Header{"Hx-Request": {"true"}}

	return []retryTaskTest{
		// Retrying shows the new task.
		{name: "form", id: failedTask, status: http.StatusSeeOther, location: "/app/tasks/" + retriedTask},
		{name: "htmx", id: failedTask, header: htmx, status: http.StatusOK, redirect: "/app/tasks/" + retriedTask},
		{name: "htmx error", id: doneTask, header: htmx, status: http.StatusOK, body: `role="alert"`},
		{name: "form error", id: doneTask, status: http.StatusUnprocessableEntity, body: "invalid task"},
		{name: "unknown", id: retriedTask, status: http.StatusNotFound, body: "task not found"},
		{
			name:    "equal task running",
			id:      failedTask,
			header:  htmx,
			running: true,
			status:  http.StatusOK,
			body:    "task already exists",
		},
		{name: "cross-origin", id: failedTask, header: crossSite(), status: http.StatusForbidden},
	}
}

func TestRetryTask(t *testing.T) {
	t.Parallel()

	for _, testCase := range retryTaskTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			tasks := newFakeTasks()
			tasks.tasks = append(tasks.tasks, newFakeTask(failedTask, task.TaskPhaseFailed))

			if testCase.running {
				tasks.tasks = append(tasks.tasks, newFakeTask(runningTask, task.TaskPhaseRunning))
			}

			server, _ := newTestServerWithTasks(t, tasks)

			resp := postForm(t, server, "/app/tasks/"+testCase.id+"/retry", url.Values{}, testCase.header)
			if resp.status != testCase.status {
				t.Fatalf("got status %d, want %d: %s", resp.status, testCase.status, resp.body)
			}

			if got := resp.header.Get("Location"); got != testCase.location {
				t.Errorf("got Location %q, want %q", got, testCase.location)
			}

			if got := resp.header.Get("Hx-Redirect"); got != testCase.redirect {
				t.Errorf("got HX-Redirect %q, want %q", got, testCase.redirect)
			}

			if !strings.Contains(resp.body, testCase.body) {
				t.Errorf("body does not contain %q:\n%s", testCase.body, resp.body)
			}
		})
	}
}

// The bodies of the responses to task forms that failed, by htmx and by a
// plain form.
const (
	alertBody   = `role="alert"`
	invalidBody = "invalid task"
)

type deleteTaskTest struct {
	name     string
	id       string
	header   http.Header
	status   int
	location string
	body     string
	// deleted and kept report whether the task is deleted or kept.
	deleted, kept bool
}

func deleteTaskTests() []deleteTaskTest {
	htmx := htmxHeader()

	return []deleteTaskTest{
		// The event stream renders the tasks without the deleted one.
		{name: "completed by htmx", id: doneTask, header: htmx, status: http.StatusNoContent, deleted: true},
		{name: "failed by form", id: failedTask, status: http.StatusSeeOther, location: "/app/tasks", deleted: true},
		{
			name: "running by htmx", id: runningTask, header: htmx,
			status: http.StatusOK, body: alertBody, kept: true,
		},
		{
			name: "running by form", id: runningTask,
			status: http.StatusUnprocessableEntity, body: invalidBody, kept: true,
		},
		{name: "unknown task", id: retriedTask, status: http.StatusNotFound, body: "task not found"},
		{name: "other origin", id: doneTask, header: crossSite(), status: http.StatusForbidden, kept: true},
	}
}

func TestDeleteTask(t *testing.T) {
	t.Parallel()

	for _, testCase := range deleteTaskTests() {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			tasks := newFakeTasks()
			tasks.tasks = append(tasks.tasks,
				newFakeTask(failedTask, task.TaskPhaseFailed),
				newFakeTask(runningTask, task.TaskPhaseRunning),
			)

			server, _ := newTestServerWithTasks(t, tasks)

			resp := postForm(t, server, "/app/tasks/"+testCase.id+"/delete", url.Values{}, testCase.header)
			if resp.status != testCase.status {
				t.Fatalf("got status %d, want %d: %s", resp.status, testCase.status, resp.body)
			}

			if got := resp.header.Get("Location"); got != testCase.location {
				t.Errorf("got Location %q, want %q", got, testCase.location)
			}

			if !strings.Contains(resp.body, testCase.body) {
				t.Errorf("body does not contain %q:\n%s", testCase.body, resp.body)
			}

			_, err := tasks.Get(t.Context(), testCase.id)
			if testCase.deleted && !errors.Is(err, task.ErrNotFound) {
				t.Errorf("got %v, want the task deleted", err)
			}

			if testCase.kept && err != nil {
				t.Errorf("got %v, want the task kept", err)
			}
		})
	}
}

// TestTaskTableDelete checks that only tasks that ended can be deleted.
func TestTaskTableDelete(t *testing.T) {
	t.Parallel()

	server, _ := newTestServerWithTasks(t, &fakeTasks{enabled: true, tasks: []task.Task{
		newFakeTask(doneTask, task.TaskPhaseCompleted),
		newFakeTask(failedTask, task.TaskPhaseFailed),
		newFakeTask(runningTask, task.TaskPhaseRunning),
	}})

	_, data := openStream(t, server, "/app/events/tasks").next(t, 3)

	for _, id := range []string{doneTask, failedTask} {
		if !strings.Contains(data, "/app/tasks/"+id+"/delete") {
			t.Errorf("task %s cannot be deleted:\n%s", id, data)
		}
	}

	if strings.Contains(data, "/app/tasks/"+runningTask+"/delete") {
		t.Errorf("running task %s can be deleted:\n%s", runningTask, data)
	}
}
