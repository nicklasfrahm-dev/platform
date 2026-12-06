package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var _ StrictServerInterface = (*Router)(nil)

// Reader provides read access to the service domain, either directly or from
// the cache.
type Reader interface {
	List(ctx context.Context) (ServiceList, error)
	Get(ctx context.Context, name string) (Resource, error)
	Instances(ctx context.Context, name string) (InstanceList, error)
}

// Router exposes the service domain via HTTP.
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

// ListServices implements StrictServerInterface.
func (r *Router) ListServices(ctx context.Context, _ ListServicesRequestObject) (ListServicesResponseObject, error) {
	services, err := r.service.List(ctx)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list services: %w", err)
		}

		return ListServicesdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListServices200JSONResponse(services), nil
}

// GetService implements StrictServerInterface.
func (r *Router) GetService(ctx context.Context, req GetServiceRequestObject) (GetServiceResponseObject, error) {
	service, err := r.service.Get(ctx, req.Name)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to get service: %w", err)
		}

		return GetServicedefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetService200JSONResponse(service), nil
}

// ListInstances implements StrictServerInterface.
func (r *Router) ListInstances(
	ctx context.Context,
	req ListInstancesRequestObject,
) (ListInstancesResponseObject, error) {
	instances, err := r.service.Instances(ctx, req.Name)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list instances: %w", err)
		}

		return ListInstancesdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListInstances200JSONResponse(instances), nil
}

// errorStatus maps domain errors to HTTP status codes. Unknown errors are
// reported as internal errors by the caller.
func errorStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, true
	case errors.Is(err, configuration.ErrUnavailable):
		return http.StatusServiceUnavailable, true
	default:
		return 0, false
	}
}

func newProblem(status int, err error) Problem {
	return Problem{Title: http.StatusText(status), Status: status, Detail: err.Error()}
}
