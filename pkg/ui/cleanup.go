package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/pages"
)

const (
	// eventCleanupPolicies renders the cleanup policies on the registry page.
	eventCleanupPolicies = "cleanup-policies"
	// checked is the value of checked checkboxes and of the header that htmx
	// sets on its requests.
	checked = "true"
)

// errPolicyExists is returned if a new cleanup policy has the name of a
// stored one, which the form would otherwise overwrite.
var errPolicyExists = errors.New("a cleanup policy with this name already exists")

// registerCleanupPolicies registers the pages that create and edit the
// cleanup policies of the registry. Their forms are rendered with the page;
// only the last run of a policy is streamed.
func (r *Router) registerCleanupPolicies(mux *http.ServeMux) {
	protect := http.NewCrossOriginProtection()

	mux.HandleFunc("GET "+components.CleanupPoliciesURL, page(func(*http.Request) templ.Component {
		return pages.CleanupPolicy(components.NewCleanupForm())
	}))
	mux.HandleFunc("GET /app/events/cleanup-policies", r.stream(noFragments))
	mux.Handle("POST "+components.CleanupPoliciesURL, protect.Handler(http.HandlerFunc(r.setCleanupPolicy)))
	mux.Handle("POST "+components.CleanupPreviewURL, protect.Handler(http.HandlerFunc(r.previewCleanupPolicy)))

	mux.HandleFunc("GET "+components.CleanupPoliciesURL+"/{name}", r.cleanupPolicyPage)
	mux.HandleFunc("GET /app/events/cleanup-policies/{name}", r.stream(r.cleanupRun, r.policyChanges))
	mux.Handle("POST "+components.CleanupPoliciesURL+"/{name}/delete",
		protect.Handler(http.HandlerFunc(r.deleteCleanupPolicy)))
}

// noFragments renders nothing, for pages that stream no data.
func noFragments(context.Context, *http.Request) ([]fragment, error) {
	return nil, nil
}

// policyChanges subscribes to changes of the cleanup policies.
func (r *Router) policyChanges() (<-chan struct{}, func()) {
	if r.policies == nil {
		return nil, func() {}
	}

	return r.policies.Subscribe()
}

// policyList renders the cleanup policies. Artifacts still render if they
// cannot be listed, which the panel shows instead.
func (r *Router) policyList(ctx context.Context) fragment {
	if r.policies == nil {
		return fragment{event: eventCleanupPolicies, component: templ.NopComponent}
	}

	policies, err := r.policies.List(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "Failed to list cleanup policies", slog.Any("error", err))

		return fragment{event: eventCleanupPolicies, component: components.Alert(err.Error())}
	}

	return fragment{event: eventCleanupPolicies, component: components.CleanupPolicyTable(policies.Items)}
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
	templ.Handler(pages.CleanupPolicy(form)).ServeHTTP(writer, req)
}

// cleanupRun renders the last run of a policy.
func (r *Router) cleanupRun(ctx context.Context, req *http.Request) ([]fragment, error) {
	policy, err := r.policy(ctx, req.PathValue("name"))
	if err != nil {
		return nil, err
	}

	return []fragment{{event: "cleanup-run", component: components.CleanupRunDetail(policy)}}, nil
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

	redirect(writer, req, "/app/registry")
}

// storeCleanupPolicy stores the policy of a submitted form. New policies must
// not overwrite stored ones.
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
		_, err := r.policies.Get(req.Context(), name)
		if err == nil {
			return fmt.Errorf("%w: %w: %s", registry.ErrInvalidPolicy, errPolicyExists, name)
		}

		if !errors.Is(err, registry.ErrPolicyNotFound) {
			return err //nolint:wrapcheck // Rendered for the user as is.
		}
	}

	_, err = r.policies.Set(req.Context(), name, spec)

	return err //nolint:wrapcheck // Rendered for the user as is.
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

	redirect(writer, req, "/app/registry")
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

	name := strings.TrimSpace(req.PostForm.Get("name"))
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

// parseCleanupForm reads the name and spec of a policy from its form. Empty
// numbers are not set.
func parseCleanupForm(form url.Values) (string, registry.CleanupPolicySpec, error) {
	spec := registry.CleanupPolicySpec{
		Pattern:         strings.TrimSpace(form.Get("pattern")),
		IncludeDeployed: form.Get("keepDeployed") != checked,
		DryRun:          form.Get("dryRun") == checked,
	}

	numbers := []struct {
		field string
		value *int
	}{
		{field: "olderThanDays", value: &spec.OlderThanDays},
		{field: "keepLatest", value: &spec.KeepLatest},
		{field: "priority", value: &spec.Priority},
	}

	for _, number := range numbers {
		value := strings.TrimSpace(form.Get(number.field))
		if value == "" {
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
