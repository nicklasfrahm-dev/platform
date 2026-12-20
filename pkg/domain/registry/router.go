package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var _ StrictServerInterface = (*Router)(nil)

// Reader provides read access to the registry domain, either directly or from
// the cache.
type Reader interface {
	List(ctx context.Context) (ArtifactList, error)
	Get(ctx context.Context, name string) (Artifact, error)
	Versions(ctx context.Context, name string) (ArtifactVersionList, error)
}

// Watcher is a Reader that announces when published versions were cached.
type Watcher interface {
	Reader
	// Subscribe notifies the subscriber whenever published versions were
	// cached. The returned function cancels the subscription.
	Subscribe() (<-chan struct{}, func())
}

// Router exposes the registry domain via HTTP.
type Router struct {
	service  Reader
	policies PolicyService
}

// NewRouter creates a router for the artifacts of service and the cleanup
// policies of policies.
func NewRouter(service Reader, policies PolicyService) *Router {
	return &Router{service: service, policies: policies}
}

// Register registers the API routes on mux.
func (r *Router) Register(mux *http.ServeMux) {
	strict := NewStrictHandlerWithOptions(r, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  problem.BadRequest,
		ResponseErrorHandlerFunc: problem.InternalError,
	})

	HandlerWithOptions(strict, StdHTTPServerOptions{
		BaseRouter:       mux,
		ErrorHandlerFunc: problem.BadRequest,
	})
}

// ListArtifacts implements StrictServerInterface.
func (r *Router) ListArtifacts(ctx context.Context, _ ListArtifactsRequestObject) (ListArtifactsResponseObject, error) {
	artifacts, err := r.service.List(ctx)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list artifacts: %w", err)
		}

		return ListArtifactsdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListArtifacts200JSONResponse(artifacts), nil
}

// GetArtifact implements StrictServerInterface.
func (r *Router) GetArtifact(ctx context.Context, req GetArtifactRequestObject) (GetArtifactResponseObject, error) {
	artifact, err := r.service.Get(ctx, req.Name)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to get artifact: %w", err)
		}

		return GetArtifactdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetArtifact200JSONResponse(artifact), nil
}

// ListArtifactVersions implements StrictServerInterface.
func (r *Router) ListArtifactVersions(
	ctx context.Context,
	req ListArtifactVersionsRequestObject,
) (ListArtifactVersionsResponseObject, error) {
	versions, err := r.service.Versions(ctx, req.Name)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list versions of artifact: %w", err)
		}

		return ListArtifactVersionsdefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	return ListArtifactVersions200JSONResponse(versions), nil
}

// ListCleanupPolicies implements StrictServerInterface.
func (r *Router) ListCleanupPolicies(
	ctx context.Context,
	_ ListCleanupPoliciesRequestObject,
) (ListCleanupPoliciesResponseObject, error) {
	policies, err := r.policies.List(ctx)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list cleanup policies: %w", err)
		}

		return ListCleanupPoliciesdefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	return ListCleanupPolicies200JSONResponse(policies), nil
}

// GetCleanupPolicy implements StrictServerInterface.
func (r *Router) GetCleanupPolicy(
	ctx context.Context,
	req GetCleanupPolicyRequestObject,
) (GetCleanupPolicyResponseObject, error) {
	policy, err := r.policies.Get(ctx, req.Name)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to get cleanup policy: %w", err)
		}

		return GetCleanupPolicydefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	return GetCleanupPolicy200JSONResponse(policy), nil
}

// SetCleanupPolicy implements StrictServerInterface.
func (r *Router) SetCleanupPolicy(
	ctx context.Context,
	req SetCleanupPolicyRequestObject,
) (SetCleanupPolicyResponseObject, error) {
	if req.Body == nil {
		status := http.StatusBadRequest
		err := fmt.Errorf("%w: missing spec", ErrInvalidPolicy)

		return SetCleanupPolicydefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	policy, err := r.policies.Set(ctx, req.Name, req.Body.Spec)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to set cleanup policy: %w", err)
		}

		return SetCleanupPolicydefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	return SetCleanupPolicy200JSONResponse(policy), nil
}

// DeleteCleanupPolicy implements StrictServerInterface.
func (r *Router) DeleteCleanupPolicy(
	ctx context.Context,
	req DeleteCleanupPolicyRequestObject,
) (DeleteCleanupPolicyResponseObject, error) {
	err := r.policies.Delete(ctx, req.Name)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to delete cleanup policy: %w", err)
		}

		return DeleteCleanupPolicydefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	return DeleteCleanupPolicy204Response{}, nil
}

// ListCleanupRuns implements StrictServerInterface.
func (r *Router) ListCleanupRuns(
	ctx context.Context,
	req ListCleanupRunsRequestObject,
) (ListCleanupRunsResponseObject, error) {
	runs, err := r.policies.Runs(ctx, req.Name)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list runs of cleanup policy: %w", err)
		}

		return ListCleanupRunsdefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	return ListCleanupRuns200JSONResponse(runs), nil
}

// ScheduleCleanupRun implements StrictServerInterface.
func (r *Router) ScheduleCleanupRun(
	ctx context.Context,
	req ScheduleCleanupRunRequestObject,
) (ScheduleCleanupRunResponseObject, error) {
	err := r.policies.ScheduleRun(ctx, req.Name)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to schedule run of cleanup policy: %w", err)
		}

		return ScheduleCleanupRundefaultApplicationProblemPlusJSONResponse{
			StatusCode: status,
			Body:       newProblem(status, err),
		}, nil
	}

	return ScheduleCleanupRun202Response{}, nil
}

// ErrorStatus maps domain errors to HTTP status codes. Unknown errors are
// reported as internal errors by the caller.
func ErrorStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrInvalidPolicy):
		return http.StatusBadRequest, true
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrPolicyNotFound):
		return http.StatusNotFound, true
	case errors.Is(err, ErrCleanupQueued):
		return http.StatusConflict, true
	case errors.Is(err, configuration.ErrUnavailable), errors.Is(err, ErrNotConfigured):
		return http.StatusServiceUnavailable, true
	default:
		return 0, false
	}
}

func newProblem(status int, err error) Problem {
	return Problem{Title: http.StatusText(status), Status: status, Detail: err.Error()}
}
