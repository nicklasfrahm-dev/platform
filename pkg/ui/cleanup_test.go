package ui_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

const (
	// imagesPolicy is the cleanup policy that the test router starts with.
	imagesPolicy = "images"
	// policiesTab is the tab of the registry page with the cleanup policies.
	policiesTab = "/app/registry?tab=cleanup-policies"

	// The fields of the form of a cleanup policy.
	fieldName     = "name"
	fieldPattern  = "pattern"
	fieldPriority = "priority"
	checked       = "true"
	// hxRequest is the header that htmx sets on its requests.
	hxRequest = "Hx-Request"
)

// htmxHeader marks a request as sent by htmx.
func htmxHeader() http.Header {
	return http.Header{hxRequest: {checked}}
}

// previewForm is the form that previews the artifacts a policy matches.
func previewForm(name, pattern, priority string) url.Values {
	return url.Values{fieldName: {name}, fieldPattern: {pattern}, fieldPriority: {priority}}
}

// fakePolicyStore keeps cleanup policies in memory, starting with a policy
// for all images.
type fakePolicyStore struct {
	mu       sync.Mutex
	policies map[string]registry.CleanupPolicy
}

func newFakePolicyStore() *fakePolicyStore {
	store := &fakePolicyStore{policies: make(map[string]registry.CleanupPolicy)}
	_, _ = store.SetPolicy(context.Background(), imagesPolicy,
		registry.CleanupPolicySpec{Pattern: "images/.*", OlderThan: 14, KeepLatest: 5})

	return store
}

func (s *fakePolicyStore) ListPolicies(context.Context) ([]registry.CleanupPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	policies := make([]registry.CleanupPolicy, 0, len(s.policies))
	for _, policy := range s.policies {
		policies = append(policies, policy)
	}

	return policies, nil
}

func (s *fakePolicyStore) GetPolicy(_ context.Context, name string) (registry.CleanupPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	policy, ok := s.policies[name]
	if !ok {
		return registry.CleanupPolicy{}, fmt.Errorf("%w: %s", registry.ErrPolicyNotFound, name)
	}

	return policy, nil
}

func (s *fakePolicyStore) SetPolicy(
	_ context.Context,
	name string,
	spec registry.CleanupPolicySpec,
) (registry.CleanupPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	policy := registry.CleanupPolicy{
		APIVersion: meta.APIVersion,
		Kind:       registry.KindCleanupPolicy,
		Metadata:   meta.Object(name, ""),
		Spec:       spec,
		Status:     registry.CleanupPolicyStatus{CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}
	s.policies[name] = policy

	return policy, nil
}

// cleanupTaskID is the task that ran the run of the images policy.
const cleanupTaskID = "019b3c1e-8a00-7a2f-9c1d-5e2f3a4b6c7d"

// ListRuns returns one run of the images policy.
func (s *fakePolicyStore) ListRuns(_ context.Context, name string) ([]registry.CleanupRun, error) {
	if name != imagesPolicy {
		return nil, nil
	}

	finished := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	return []registry.CleanupRun{{
		StartedAt:  finished.Add(-time.Minute),
		FinishedAt: &finished,
		Task:       cleanupTaskID,
		Artifacts:  1,
		Deleted:    1,
		Versions: []registry.CleanedVersion{
			{Artifact: upImageArtifact, Digest: "sha256:old", Tags: []string{"0.1.0"}, CreatedAt: finished},
		},
	}}, nil
}

// ListAllRuns returns the run of the images policy.
func (s *fakePolicyStore) ListAllRuns(ctx context.Context) ([]registry.CleanupRun, error) {
	runs, err := s.ListRuns(ctx, imagesPolicy)

	for i := range runs {
		runs[i].Policy = imagesPolicy
	}

	return runs, err
}

func (s *fakePolicyStore) DeletePolicy(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.policies[name]; !ok {
		return fmt.Errorf("%w: %s", registry.ErrPolicyNotFound, name)
	}

	delete(s.policies, name)

	return nil
}

// policyForm is the form of a policy that deletes versions older than two
// weeks, as a dry run that keeps the deployed versions. The number of newest
// versions to keep is filled in, but not switched on.
func policyForm(mode, name, displayName, pattern string) url.Values {
	return url.Values{
		"mode":             {mode},
		fieldName:          {name},
		"displayName":      {displayName},
		fieldPattern:       {pattern},
		"olderThanEnabled": {checked},
		"olderThan":        {"2"},
		"olderThanUnit":    {"Months"},
		"keepLatest":       {"5"},
		fieldPriority:      {"0"},
		"keepDeployed":     {checked},
		"dryRun":           {checked},
	}
}

type setPolicyTest struct {
	name   string
	form   url.Values
	header http.Header
	status int
	// want is in the response if the policy is not stored.
	want string
	// stored is the name the policy is stored with.
	stored string
}

func setPolicyTests() []setPolicyTest {
	htmx := htmxHeader()

	invalid := policyForm("create", "", "Charts", "charts/.*")
	invalid.Del("olderThanEnabled")

	return []setPolicyTest{
		{
			name:   "create",
			form:   policyForm("create", "", "Charts older than two weeks", "charts/.*"),
			header: htmx,
			status: http.StatusOK,
			stored: "charts-older-than-two-weeks",
		},
		{
			name:   "create without htmx",
			form:   policyForm("create", "", "Charts", "charts/.*"),
			status: http.StatusSeeOther,
			stored: "charts",
		},
		{
			name:   "create with a taken name",
			form:   policyForm("create", "", "Images", "images/.*"),
			header: htmx,
			status: http.StatusOK,
			stored: "images-2",
		},
		{
			name:   "update",
			form:   policyForm("update", imagesPolicy, "All images", "images/up"),
			header: htmx,
			status: http.StatusOK,
			stored: imagesPolicy,
		},
		{
			name:   "without display name",
			form:   policyForm("create", "", "", "charts/.*"),
			status: http.StatusBadRequest,
			want:   "a name must be set",
		},
		{
			name:   "without conditions",
			form:   invalid,
			status: http.StatusBadRequest,
			want:   "at least one of olderThan and keepLatest",
		},
	}
}

func TestSetCleanupPolicy(t *testing.T) {
	t.Parallel()

	for _, test := range setPolicyTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServer(t)

			resp := postForm(t, server, "/app/registry/cleanup-policies", test.form, test.header)
			if resp.status != test.status || !strings.Contains(resp.body, test.want) {
				t.Fatalf("got %d %s, want %d containing %q", resp.status, resp.body, test.status, test.want)
			}

			if test.stored == "" {
				return
			}

			if got := resp.header.Get("Hx-Redirect") + resp.header.Get("Location"); got != policiesTab {
				t.Fatalf("got redirect to %q, want the cleanup policies", got)
			}

			checkStoredPolicy(t, server, test.stored, test.form)
		})
	}
}

// checkStoredPolicy checks that the page of a stored policy shows the values
// of its form. The number of newest versions to keep is not switched on, so
// its input is disabled.
func checkStoredPolicy(t *testing.T, server *httptest.Server, name string, form url.Values) {
	t.Helper()

	body := get(t, server, "/app/registry/cleanup-policies/"+name)

	for _, want := range []string{
		`value="` + form.Get("displayName") + `"`,
		`value="` + form.Get(fieldPattern) + `"`,
		`name="olderThan" value="2" required`,
		`data-confirm-label="Delete" data-confirm-danger`,
		`<dialog class="confirm"`,
		`name="olderThanUnit" value="Months"`,
		`<span data-dropdown-label>months</span>`,
		`name="keepLatest" value="5" disabled required`,
		`The ID cannot be changed:<button class="code code-copy" type="button" data-copy="` + name + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("page of %s does not contain %q:\n%s", name, want, body)
		}
	}
}

func TestNewCleanupPolicyPage(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)
	body := get(t, server, "/app/registry/cleanup-policies/new")

	// Every option is off until it is chosen; the conditions suggest values.
	if strings.Contains(body, "checked data-condition") {
		t.Fatalf("new policy has an option switched on:\n%s", body)
	}

	for _, want := range []string{
		`name="olderThan" value="14" disabled required`,
		`name="keepLatest" value="5" disabled required`,
		`name="olderThanUnit" value="Days" disabled data-dropdown-value`,
		`name="keepDeployed" value="true" data-condition`,
		`name="dryRun" value="true" data-condition`,
		`Saved with the ID <span id="cleanup-policy-name"><code class="code">…</code></span>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("new policy does not contain %q:\n%s", want, body)
		}
	}
}

func TestPreviewCleanupName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		displayName string
		want        string
	}{
		{displayName: "Charts older than two weeks", want: "charts-older-than-two-weeks"},
		{displayName: "Images", want: "images-2"},
		{displayName: "Größe & Bilder!", want: "groesse-bilder"},
		{displayName: "", want: "…"},
		// The path of the page that creates a policy is reserved.
		{displayName: "New", want: "new-2"},
	}

	for _, test := range tests {
		t.Run(test.displayName, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServer(t)

			form := url.Values{"displayName": {test.displayName}}
			resp := postForm(t, server, "/app/registry/cleanup-policies/name", form, nil)

			// Names are copied when they are clicked; the placeholder is not.
			want := `data-copy="` + test.want + `"`
			if test.want == "…" {
				want = `<code class="code">…</code>`
			}

			if !strings.Contains(resp.body, want) {
				t.Fatalf("got %s, want the name %q", resp.body, test.want)
			}
		})
	}
}

func TestDeleteCleanupPolicy(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)
	target := "/app/registry/cleanup-policies/" + imagesPolicy

	resp := postForm(t, server, target+"/delete", nil, htmxHeader())
	if resp.status != http.StatusOK || resp.header.Get("Hx-Redirect") != policiesTab {
		t.Fatalf("got %d %s", resp.status, resp.body)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}

	gone, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = gone.Body.Close()

	if gone.StatusCode != http.StatusNotFound {
		t.Fatalf("got status %d for a deleted policy", gone.StatusCode)
	}

	resp = postForm(t, server, target+"/delete", nil, nil)
	if resp.status != http.StatusNotFound {
		t.Fatalf("got %d deleting a missing policy", resp.status)
	}
}

func TestPreviewCleanupPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		form    url.Values
		want    []string
		without []string
	}{
		{
			name:    "matches",
			form:    previewForm("charts", "charts/.*", ""),
			want:    []string{dexChartArtifact},
			without: []string{upImageArtifact},
		},
		{
			name: "claimed by an earlier policy",
			form: previewForm("up", upImageArtifact, "1"),
			want: []string{upImageArtifact, "cleaned up by", imagesPolicy},
		},
		{
			name:    "evaluated first",
			form:    previewForm("up", upImageArtifact, "-1"),
			want:    []string{upImageArtifact},
			without: []string{"cleaned up by"},
		},
		{name: "no match", form: previewForm("", "nope", ""), want: []string{"matches no artifact"}},
		{name: "invalid", form: previewForm("", "(", ""), want: []string{"invalid cleanup policy"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServer(t)

			resp := postForm(t, server, "/app/registry/cleanup-policies/preview", test.form, nil)

			for _, want := range test.want {
				if !strings.Contains(resp.body, want) {
					t.Fatalf("preview does not contain %q:\n%s", want, resp.body)
				}
			}

			for _, unwanted := range test.without {
				if strings.Contains(resp.body, unwanted) {
					t.Fatalf("preview contains %q:\n%s", unwanted, resp.body)
				}
			}
		})
	}
}

// noScheduler schedules runs of policies without running them.
type noScheduler struct{}

func (noScheduler) Schedule(context.Context, string) error {
	return nil
}

func TestCleanupPolicyTrail(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tabs := `<a class="page-crumb" href="/app/registry">registry</a>`

	containsAll(t, get(t, server, "/app/registry/cleanup-policies/"+imagesPolicy), tabs,
		`<a class="page-crumb" href="/app/registry?tab=cleanup-policies">cleanup policies</a>`,
		`<span class="page-crumb current" aria-current="page">`+imagesPolicy+`</span>`)

	containsAll(t, get(t, server, "/app/registry/cleanup-policies/new"), tabs,
		`<span class="page-crumb current" aria-current="page">new</span>`,
		`<h1 class="page-title">New cleanup policy</h1>`)
}

func TestCleanupPoliciesRedirect(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/app/registry/cleanup-policies", nil)
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{
		Transport:     server.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != policiesTab {
		t.Fatalf("got %d to %q, want the cleanup policies of the registry", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Artifacts are still served below the registry.
	get(t, server, "/app/registry/charts/dex")
}

func TestScheduleCleanupRun(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	resp := postForm(t, server, "/app/registry/cleanup-policies/"+imagesPolicy+"/run", nil, htmxHeader())
	if resp.status != http.StatusOK || !strings.Contains(resp.body, "Scheduled") ||
		!strings.Contains(resp.body, `id="cleanup-run-schedule-images"`) {
		t.Fatalf("got %d %s", resp.status, resp.body)
	}

	resp = postForm(t, server, "/app/registry/cleanup-policies/nope/run", nil, htmxHeader())
	if !strings.Contains(resp.body, "cleanup policy not found") {
		t.Fatalf("got %d %s for a missing policy", resp.status, resp.body)
	}
}

func TestCleanupPolicyPage(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	// The page of a policy shows its form, while its runs are a tab of the
	// registry page and the list of policies schedules them.
	body := get(t, server, "/app/registry/cleanup-policies/"+imagesPolicy)
	containsAll(t, body, "Delete")

	if strings.Contains(body, "data-tab-panel") || strings.Contains(body, "Run now") {
		t.Fatalf("policy page has tabs:\n%s", body)
	}
}

// containsAll fails the test unless data contains every string of want.
func containsAll(t *testing.T, data string, want ...string) {
	t.Helper()

	for _, expected := range want {
		if !strings.Contains(data, expected) {
			t.Fatalf("does not contain %q:\n%s", expected, data)
		}
	}
}

func TestCleanupStreams(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	// The runs of the policies are a tab of the registry page, which opens
	// on it.
	_, data := openStream(t, server, registryStream+"?tab="+components.CleanupRunsTab).next(t, 1)
	// Clicking a run opens its task.
	containsAll(t, data,
		`<tr class="row-link"><td class="nowrap"><a class="cell-title" href="/app/tasks/`+cleanupTaskID+`"`,
		`href="/app/registry/cleanup-policies/images">images</a>`, "finished", "1m0s",
		`class="tab active" role="tab" href="?tab=cleanup-runs"`)

	// The policies are a tab of the registry page, which opens on it.
	_, data = openStream(t, server, registryStream+"?tab=cleanup-policies").next(t, 1)
	containsAll(t, data,
		`older than 14 days</span><span class="muted">and</span>`,
		`not among the 5 newest</span><span class="muted">and</span>`,
		`<span class="chip">not deployed</span>`,
		`data-tab-panel="cleanup-policies"`,
		`class="tab active" role="tab" href="?tab=cleanup-policies"`,
		`id="cleanup-run-schedule-images"`, "Run now")
}

func TestCleanupTaskShowsResults(t *testing.T) {
	t.Parallel()

	tasks := newFakeTasks()
	cleanup := newFakeTask(cleanupTaskID, task.TaskPhaseCompleted)
	cleanup.Spec = registry.CleanupSpec()
	cleanup.Status.PullRequest = nil
	tasks.tasks = append(tasks.tasks, cleanup)

	server, _ := newTestServerWithTasks(t, tasks)

	// The task of a cleanup shows what its runs deleted.
	_, data := openStream(t, server, "/app/events/tasks/"+cleanupTaskID).next(t, 1)
	containsAll(t, data, "Results", `href="/app/registry/cleanup-policies/images">images</a>`,
		"Deleted 1 version", "0.1.0")
}

func TestCleanupRunsShowPendingCleanups(t *testing.T) {
	t.Parallel()

	tasks := newFakeTasks()

	// A queued cleanup of the images policy, a running one of all policies,
	// one that recorded its run already and one of another policy, which all
	// show, except the one with a run.
	for _, cleanup := range []struct {
		name    string
		phase   task.TaskPhase
		targets []string
	}{
		{name: "queued-cleanup", phase: task.TaskPhaseOpen, targets: []string{imagesPolicy}},
		{name: "planning-cleanup", phase: task.TaskPhaseRunning},
		{name: cleanupTaskID, phase: task.TaskPhaseRunning},
		{name: "other-cleanup", phase: task.TaskPhaseOpen, targets: []string{"charts"}},
	} {
		pending := newFakeTask(cleanup.name, cleanup.phase)
		pending.Spec = registry.CleanupSpec(cleanup.targets...)
		pending.Status.PullRequest = nil
		tasks.tasks = append(tasks.tasks, pending)
	}

	server, _ := newTestServerWithTasks(t, tasks)

	_, data := openStream(t, server, registryStream+"?tab="+components.CleanupRunsTab).next(t, 1)
	containsAll(t, data, "queued", `href="/app/tasks/queued-cleanup"`, "planning", `href="/app/tasks/planning-cleanup"`,
		`href="/app/tasks/other-cleanup"`, `<span class="muted">all</span>`)

	if strings.Count(data, `href="/app/tasks/`+cleanupTaskID+`"`) != 1 {
		t.Fatalf("shows a cleanup that recorded its run:\n%s", data)
	}

	if strings.Index(data, "planning") > strings.Index(data, "/app/tasks/"+cleanupTaskID) {
		t.Fatalf("does not show the pending cleanups above the runs:\n%s", data)
	}
}
