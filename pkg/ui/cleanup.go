package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/pages"
)

const (
	// checked is the value of checked checkboxes and of the header that htmx
	// sets on its requests.
	checked = "true"
	// policyNameLength is the maximum length of the name of a policy, see
	// registry.ValidatePolicy.
	policyNameLength = 63
	// maxNameAttempts bounds the suffixes tried to find a free name.
	maxNameAttempts = 100
)

var (
	// errNoFreeName is returned if every name derived from a display name is
	// taken.
	errNoFreeName = errors.New("too many cleanup policies have a similar name")
	// errNoDisplayName is returned if a new policy has no display name.
	errNoDisplayName = errors.New("a name must be set")
)

// registerCleanupPolicies registers the pages that create and edit the
// cleanup policies of the registry. Their forms are rendered with the page;
// only the last run of a policy is streamed.
func (r *Router) registerCleanupPolicies(mux *http.ServeMux) {
	protect := http.NewCrossOriginProtection()

	// The policies are listed in a tab of the registry.
	mux.Handle("GET "+components.CleanupPoliciesURL,
		http.RedirectHandler(components.CleanupPoliciesTabURL, http.StatusSeeOther))
	mux.HandleFunc("GET "+components.NewCleanupPolicyURL, page(func(*http.Request) templ.Component {
		return pages.CleanupPolicy(components.NewCleanupForm(), "")
	}))
	mux.HandleFunc("GET /app/events/registry/cleanup-policies", r.stream(noFragments))
	mux.Handle("POST "+components.CleanupPoliciesURL, protect.Handler(http.HandlerFunc(r.setCleanupPolicy)))
	mux.Handle("POST "+components.CleanupPreviewURL, protect.Handler(http.HandlerFunc(r.previewCleanupPolicy)))
	mux.Handle("POST "+components.CleanupNameURL, protect.Handler(http.HandlerFunc(r.previewCleanupName)))

	mux.HandleFunc("GET "+components.CleanupPoliciesURL+"/{name}", r.cleanupPolicyPage)
	// The runs show the cleanups that apply the policy before they record them.
	mux.HandleFunc("GET /app/events/registry/cleanup-policies/{name}",
		r.stream(r.cleanupRuns, r.policyChanges, r.taskChanges))
	mux.Handle("POST "+components.CleanupPoliciesURL+"/{name}/run",
		protect.Handler(http.HandlerFunc(r.scheduleCleanupRun)))
	mux.Handle("POST "+components.CleanupPoliciesURL+"/{name}/delete",
		protect.Handler(http.HandlerFunc(r.deleteCleanupPolicy)))
}

// policyChanges subscribes to changes of the cleanup policies.
func (r *Router) policyChanges() (<-chan struct{}, func()) {
	if r.policies == nil {
		return nil, func() {}
	}

	return r.policies.Subscribe()
}

// registryPolicies lists the cleanup policies of the registry page. Artifacts
// still render if they cannot be listed, which the tab shows instead.
func (r *Router) registryPolicies(ctx context.Context) components.RegistryPolicies {
	if r.policies == nil {
		return components.RegistryPolicies{}
	}

	policies, err := r.policies.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to list cleanup policies", slog.Any("error", err))

		return components.RegistryPolicies{Enabled: true, Problem: err.Error()}
	}

	return components.RegistryPolicies{Enabled: true, Items: policies.Items}
}

// cleanupPolicyPage renders the form of a stored policy.
func (r *Router) cleanupPolicyPage(writer http.ResponseWriter, req *http.Request) {
	policy, err := r.policy(req.Context(), req.PathValue("name"))
	if err != nil {
		status, ok := registry.ErrorStatus(err)
		if !ok {
			status = http.StatusInternalServerError
		}

		http.Error(writer, err.Error(), status)

		return
	}

	form := components.CleanupForm{Name: policy.Metadata.Name, Spec: policy.Spec, Exists: true}
	templ.Handler(pages.CleanupPolicy(form, req.URL.Query().Get(components.TabParam))).ServeHTTP(writer, req)
}

// cleanupRuns renders the last runs of a policy.
func (r *Router) cleanupRuns(ctx context.Context, req *http.Request) ([]fragment, error) {
	if r.policies == nil {
		return nil, fmt.Errorf("%w: %s", registry.ErrPolicyNotFound, req.PathValue("name"))
	}

	policy, err := r.policies.Get(ctx, req.PathValue("name"))
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	runs, err := r.policies.Runs(ctx, policy.Metadata.Name)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	pending := r.pendingCleanups(ctx, policy.Metadata.Name, runs.Items)

	return []fragment{{
		event:     "cleanup-runs",
		component: components.CleanupRuns(policy, runs.Items, pending, r.policies.Runnable()),
	}}, nil
}

// pendingCleanups returns the cleanups in progress that apply the policy
// called name but have not recorded a run of it in runs yet, newest first.
// The runs still render if the tasks cannot be listed.
func (r *Router) pendingCleanups(ctx context.Context, name string, runs []registry.CleanupRun) []task.Task {
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to list cleanups", slog.Any("error", err))

		return nil
	}

	recorded := make(map[string]bool, len(runs))
	for _, run := range runs {
		recorded[run.Task] = true
	}

	var pending []task.Task

	for _, cleanup := range task.InProgress(tasks.Items, registry.CleanupSpec()) {
		if !recorded[cleanup.Metadata.Name] && appliesPolicy(cleanup.Spec, name) {
			pending = append(pending, cleanup)
		}
	}

	return pending
}

// appliesPolicy reports whether a cleanup applies the policy called name,
// which cleanups without targets apply with all others.
func appliesPolicy(spec task.TaskSpec, name string) bool {
	if len(spec.Targets) == 0 {
		return true
	}

	return slices.ContainsFunc(spec.Targets, func(target task.TaskTarget) bool { return target.Service == name })
}

// scheduleCleanupRun schedules a run of a policy and renders the button that
// scheduled it, or why it could not. The runs are rendered again once the run
// finished.
func (r *Router) scheduleCleanupRun(writer http.ResponseWriter, req *http.Request) {
	policy, err := r.policy(req.Context(), req.PathValue("name"))
	if err == nil {
		err = r.policies.ScheduleRun(req.Context(), policy.Metadata.Name)
	}

	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to schedule cleanup run", slog.Any("error", err))
	}

	if req.Header.Get("Hx-Request") != checked {
		if err != nil {
			formError(writer, req, err)

			return
		}

		redirect(writer, req, string(components.CleanupPolicyURL(policy.Metadata.Name))+"?tab=runs")

		return
	}

	problem := ""
	if err != nil {
		problem = err.Error()
	}

	runnable := r.policies != nil && r.policies.Runnable()
	templ.Handler(components.ScheduleRun(policy, runnable, err == nil, problem)).ServeHTTP(writer, req)
}

// policy returns a stored policy.
func (r *Router) policy(ctx context.Context, name string) (registry.CleanupPolicy, error) {
	if r.policies == nil {
		return registry.CleanupPolicy{}, fmt.Errorf("%w: %s", registry.ErrPolicyNotFound, name)
	}

	return r.policies.Get(ctx, name) //nolint:wrapcheck // Rendered for the user as is.
}

// setCleanupPolicy creates or updates a policy from its form and returns to
// the registry. Forms submitted by htmx are redirected via HX-Redirect and
// errors are swapped into the form; plain forms are redirected or receive the
// error as text.
func (r *Router) setCleanupPolicy(writer http.ResponseWriter, req *http.Request) {
	err := r.storeCleanupPolicy(req)
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to set cleanup policy", slog.Any("error", err))
		formError(writer, req, err)

		return
	}

	redirect(writer, req, components.CleanupPoliciesTabURL)
}

// storeCleanupPolicy stores the policy of a submitted form. New policies get
// a free name derived from their display name, so that they never overwrite
// stored ones.
func (r *Router) storeCleanupPolicy(req *http.Request) error {
	if r.policies == nil {
		return registry.ErrNotConfigured
	}

	err := req.ParseForm()
	if err != nil {
		return fmt.Errorf("%w: %w", registry.ErrInvalidPolicy, err)
	}

	name, spec, err := parseCleanupForm(req.PostForm)
	if err != nil {
		return err
	}

	if req.PostForm.Get("mode") == "create" {
		if spec.DisplayName == "" {
			return fmt.Errorf("%w: %w", registry.ErrInvalidPolicy, errNoDisplayName)
		}

		name, err = r.freeName(req.Context(), spec.DisplayName)
		if err != nil {
			return err
		}
	}

	_, err = r.policies.Set(req.Context(), name, spec)

	return err //nolint:wrapcheck // Rendered for the user as is.
}

// freeName returns the name derived from a display name or, if a policy has
// that name, the first free one with a suffix, such as images-2.
func (r *Router) freeName(ctx context.Context, displayName string) (string, error) {
	base := registry.PolicyName(displayName)

	for attempt := 1; attempt <= maxNameAttempts; attempt++ {
		name := base

		if attempt > 1 {
			suffix := "-" + strconv.Itoa(attempt)
			name = strings.TrimRight(base[:min(len(base), policyNameLength-len(suffix))], "-") + suffix
		}

		if registry.ReservedPolicyName(name) {
			continue
		}

		_, err := r.policies.Get(ctx, name)
		if errors.Is(err, registry.ErrPolicyNotFound) {
			return name, nil
		}

		if err != nil {
			return "", err //nolint:wrapcheck // Rendered for the user as is.
		}
	}

	return "", fmt.Errorf("%w: %w", registry.ErrInvalidPolicy, errNoFreeName)
}

// previewCleanupName renders the name that a new policy with the display
// name of the form is saved as.
func (r *Router) previewCleanupName(writer http.ResponseWriter, req *http.Request) {
	err := req.ParseForm()
	displayName := strings.TrimSpace(req.PostForm.Get("displayName"))

	name := components.NamePlaceholder
	if err == nil && displayName != "" && r.policies != nil {
		name = registry.PolicyName(displayName)

		free, err := r.freeName(req.Context(), displayName)
		if err == nil {
			name = free
		}
	}

	templ.Handler(components.NamePreview(name)).ServeHTTP(writer, req)
}

// deleteCleanupPolicy deletes a policy and returns to the registry.
func (r *Router) deleteCleanupPolicy(writer http.ResponseWriter, req *http.Request) {
	err := registry.ErrNotConfigured
	if r.policies != nil {
		err = r.policies.Delete(req.Context(), req.PathValue("name"))
	}

	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to delete cleanup policy", slog.Any("error", err))
		formError(writer, req, err)

		return
	}

	redirect(writer, req, components.CleanupPoliciesTabURL)
}

// previewCleanupPolicy renders the artifacts that the pattern of a form
// matches, and which of them another policy cleans up as it is evaluated
// first.
func (r *Router) previewCleanupPolicy(writer http.ResponseWriter, req *http.Request) {
	matches, problem := r.cleanupMatches(req)
	templ.Handler(components.CleanupPreview(matches, problem)).ServeHTTP(writer, req)
}

func (r *Router) cleanupMatches(req *http.Request) ([]components.CleanupMatch, string) {
	err := req.ParseForm()
	if err != nil {
		return nil, "Invalid form."
	}

	// New policies have no name yet, which orders them among the others.
	name := strings.TrimSpace(req.PostForm.Get("name"))
	if name == "" {
		name = registry.PolicyName(req.PostForm.Get("displayName"))
	}

	spec := registry.CleanupPolicySpec{Pattern: strings.TrimSpace(req.PostForm.Get("pattern"))}
	spec.Priority, _ = strconv.Atoi(req.PostForm.Get("priority"))

	if spec.Pattern == "" {
		return nil, "Enter a pattern to see the artifacts it matches."
	}

	err = registry.ValidatePolicy("preview", registry.CleanupPolicySpec{Pattern: spec.Pattern, KeepLatest: 1})
	if err != nil {
		return nil, err.Error()
	}

	artifacts, err := r.artifacts.List(req.Context())
	if err != nil {
		return nil, err.Error()
	}

	earlier, err := r.earlierPolicies(req.Context(), spec.Priority, name)
	if err != nil {
		return nil, err.Error()
	}

	var matches []components.CleanupMatch

	for _, artifact := range artifacts.Items {
		if registry.Matches(spec, artifact.Metadata.Name) {
			matches = append(matches, components.CleanupMatch{
				Artifact:  artifact.Metadata.Name,
				ClaimedBy: claimedBy(earlier, artifact.Metadata.Name),
			})
		}
	}

	return matches, ""
}

// earlierPolicies returns the stored policies that are evaluated before a
// policy with the given priority and name.
func (r *Router) earlierPolicies(ctx context.Context, priority int, name string) ([]registry.CleanupPolicy, error) {
	if r.policies == nil {
		return nil, nil
	}

	policies, err := r.policies.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // Rendered for the user as is.
	}

	var earlier []registry.CleanupPolicy

	for _, policy := range policies.Items {
		if policy.Metadata.Name != name && evaluatedBefore(policy, priority, name) {
			earlier = append(earlier, policy)
		}
	}

	return earlier, nil
}

// claimedBy returns the first of policies that matches an artifact, or an
// empty string.
func claimedBy(policies []registry.CleanupPolicy, artifact string) string {
	for _, policy := range policies {
		if registry.Matches(policy.Spec, artifact) {
			return policy.Metadata.Name
		}
	}

	return ""
}

// evaluatedBefore reports whether a policy is evaluated before a policy with
// the given priority and name, see registry.SortPolicies.
func evaluatedBefore(policy registry.CleanupPolicy, priority int, name string) bool {
	return cmp.Or(cmp.Compare(policy.Spec.Priority, priority), cmp.Compare(policy.Metadata.Name, name)) < 0
}

// parseCleanupForm reads the name and spec of a policy from its form. The
// numbers of conditions whose checkbox is not checked are not set, nor are
// empty numbers.
func parseCleanupForm(form url.Values) (string, registry.CleanupPolicySpec, error) {
	spec := registry.CleanupPolicySpec{
		DisplayName:     strings.TrimSpace(form.Get("displayName")),
		Pattern:         strings.TrimSpace(form.Get("pattern")),
		IncludeDeployed: form.Get("keepDeployed") != checked,
		DryRun:          form.Get("dryRun") == checked,
	}

	if form.Get("olderThanEnabled") == checked {
		spec.OlderThanUnit = registry.AgeUnit(form.Get("olderThanUnit"))
	}

	numbers := []struct {
		// condition is the checkbox that switches the number on, if any.
		condition string
		field     string
		value     *int
	}{
		{condition: "olderThanEnabled", field: "olderThan", value: &spec.OlderThan},
		{condition: "keepLatestEnabled", field: "keepLatest", value: &spec.KeepLatest},
		{field: "priority", value: &spec.Priority},
	}

	for _, number := range numbers {
		value := strings.TrimSpace(form.Get(number.field))
		if value == "" || (number.condition != "" && form.Get(number.condition) != checked) {
			continue
		}

		parsed, err := strconv.Atoi(value)
		if err != nil {
			return "", registry.CleanupPolicySpec{}, fmt.Errorf("%w: %s must be a whole number", registry.ErrInvalidPolicy,
				number.field)
		}

		*number.value = parsed
	}

	return strings.TrimSpace(form.Get("name")), spec, nil
}

// formError swaps an error into a form submitted by htmx, as htmx only swaps
// successful responses, or responds with it as text to a plain form.
func formError(writer http.ResponseWriter, req *http.Request, err error) {
	if req.Header.Get("Hx-Request") == checked {
		templ.Handler(components.Alert(err.Error())).ServeHTTP(writer, req)

		return
	}

	status, ok := registry.ErrorStatus(err)
	if !ok {
		status = http.StatusInternalServerError
	}

	http.Error(writer, err.Error(), status)
}

// redirect sends a form submitted by htmx to target via HX-Redirect and a
// plain form via a redirect.
func redirect(writer http.ResponseWriter, req *http.Request, target string) {
	if req.Header.Get("Hx-Request") == checked {
		writer.Header().Set("Hx-Redirect", target)
		writer.WriteHeader(http.StatusOK)

		return
	}

	http.Redirect(writer, req, target, http.StatusSeeOther)
}
