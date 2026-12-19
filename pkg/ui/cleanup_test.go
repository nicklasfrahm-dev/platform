package ui_test

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	evCleanupPolicies = "cleanup-policies"
	evCleanupRun      = "cleanup-run"
	// imagesPolicy is the cleanup policy that the test router starts with.
	imagesPolicy = "images"
	registryPage = "/app/registry"

	// The fields of the form of a cleanup policy.
	fieldName     = "name"
	fieldPattern  = "pattern"
	fieldPriority = "priority"
	checked       = "true"
)

// htmxHeader marks a request as sent by htmx.
func htmxHeader() http.Header {
	return http.Header{"Hx-Request": {checked}}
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
		registry.CleanupPolicySpec{Pattern: "images/.*", OlderThanDays: 14, KeepLatest: 5})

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

func (s *fakePolicyStore) DeletePolicy(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.policies[name]; !ok {
		return fmt.Errorf("%w: %s", registry.ErrPolicyNotFound, name)
	}

	delete(s.policies, name)

	return nil
}

// formResponse is the response to a submitted form.
type formResponse struct {
	status int
	header http.Header
	body   string
}

// postForm submits a form without following redirects.
func postForm(t *testing.T, target string, form url.Values, header http.Header) formResponse {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	maps.Copy(req.Header, header)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return formResponse{status: resp.StatusCode, header: resp.Header, body: string(data)}
}

func policyForm(mode, name, pattern string) url.Values {
	return url.Values{
		"mode":          {mode},
		fieldName:       {name},
		fieldPattern:    {pattern},
		"olderThanDays": {"14"},
		"keepLatest":    {""},
		fieldPriority:   {"0"},
		"keepDeployed":  {checked},
		"dryRun":        {checked},
	}
}

func TestSetCleanupPolicy(t *testing.T) {
	t.Parallel()

	htmx := htmxHeader()
	invalid := policyForm("create", "charts", "charts/.*")
	invalid.Set("olderThanDays", "")

	tests := []struct {
		name     string
		form     url.Values
		header   http.Header
		status   int
		redirect string
		want     string
	}{
		{name: "create", form: policyForm("create", "charts", "charts/.*"), header: htmx, status: http.StatusOK},
		{name: "create without htmx", form: policyForm("create", "charts", "charts/.*"), status: http.StatusSeeOther},
		{name: "update", form: policyForm("update", imagesPolicy, "images/up"), header: htmx, status: http.StatusOK},
		{
			name:   "create existing",
			form:   policyForm("create", imagesPolicy, "images/.*"),
			header: htmx,
			status: http.StatusOK,
			want:   "already exists",
		},
		{
			name:   "invalid",
			form:   invalid,
			status: http.StatusBadRequest,
			want:   "at least one of olderThanDays and keepLatest",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newTestServer(t)

			resp := postForm(t, server.URL+"/app/cleanup-policies", test.form, test.header)
			if resp.status != test.status || !strings.Contains(resp.body, test.want) {
				t.Fatalf("got %d %s, want %d containing %q", resp.status, resp.body, test.status, test.want)
			}

			if test.want != "" {
				return
			}

			if got := resp.header.Get("Hx-Redirect") + resp.header.Get("Location"); got != registryPage {
				t.Fatalf("got redirect to %q, want the registry", got)
			}

			name := test.form.Get(fieldName)

			body := get(t, server.URL+"/app/cleanup-policies/"+name)
			if !strings.Contains(body, `value="`+test.form.Get(fieldPattern)+`"`) || !strings.Contains(body, "readonly") {
				t.Fatalf("page of %s does not show the stored policy:\n%s", name, body)
			}
		})
	}
}

func TestDeleteCleanupPolicy(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)
	target := server.URL + "/app/cleanup-policies/" + imagesPolicy

	resp := postForm(t, target+"/delete", nil, htmxHeader())
	if resp.status != http.StatusOK || resp.header.Get("Hx-Redirect") != registryPage {
		t.Fatalf("got %d %s", resp.status, resp.body)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}

	gone, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = gone.Body.Close()

	if gone.StatusCode != http.StatusNotFound {
		t.Fatalf("got status %d for a deleted policy", gone.StatusCode)
	}

	resp = postForm(t, target+"/delete", nil, nil)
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

			resp := postForm(t, server.URL+"/app/cleanup-policies/preview", test.form, nil)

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

func TestCleanupStreams(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	names, data := openStream(t, server.URL+"/app/events/cleanup-policies/"+imagesPolicy).next(t, 3)
	if strings.Join(names, ",") != strings.Join([]string{evCleanupRun, evError, evRevision}, ",") ||
		!strings.Contains(data, "Not applied yet") {
		t.Fatalf("got events %v:\n%s", names, data)
	}

	names, data = openStream(t, server.URL+registryStream).next(t, 2)
	if names[1] != evCleanupPolicies || !strings.Contains(data, "keeps deployed") {
		t.Fatalf("got events %v:\n%s", names, data)
	}
}
