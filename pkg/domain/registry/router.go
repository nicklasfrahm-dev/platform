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
	service Reader
}

// NewRouter creates a router for the service.
func NewRouter(service Reader) *Router {
	return &Router{service: service}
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
		status, ok := errorStatus(err)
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
		status, ok := errorStatus(err)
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
		status, ok := errorStatus(err)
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

// errorStatus maps domain errors to HTTP status codes. Unknown errors are
// reported as internal errors by the caller.
func errorStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, true
	case errors.Is(err, configuration.ErrUnavailable), errors.Is(err, ErrNotConfigured):
		return http.StatusServiceUnavailable, true
	default:
		return 0, false
	}
}

func newProblem(status int, err error) Problem {
	return Problem{Title: http.StatusText(status), Status: status, Detail: err.Error()}
}
