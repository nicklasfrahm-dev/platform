package machine

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var _ StrictServerInterface = (*Router)(nil)

// Reader provides read access to the machine domain, either directly or from
// the cache.
type Reader interface {
	List(ctx context.Context) (MachineList, error)
	Get(ctx context.Context, name string) (Machine, error)
}

// Router exposes the machine domain via HTTP.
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

// ListMachines implements StrictServerInterface.
func (r *Router) ListMachines(ctx context.Context, _ ListMachinesRequestObject) (ListMachinesResponseObject, error) {
	machines, err := r.service.List(ctx)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list machines: %w", err)
		}

		return ListMachinesdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListMachines200JSONResponse(machines), nil
}

// GetMachine implements StrictServerInterface.
func (r *Router) GetMachine(ctx context.Context, req GetMachineRequestObject) (GetMachineResponseObject, error) {
	machine, err := r.service.Get(ctx, req.Name)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to get machine: %w", err)
		}

		return GetMachinedefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetMachine200JSONResponse(machine), nil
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
