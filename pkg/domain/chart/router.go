package chart

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var _ StrictServerInterface = (*Router)(nil)

// Reader provides read access to the chart domain, either directly or from
// the cache.
type Reader interface {
	List(ctx context.Context) (ChartList, error)
	Get(ctx context.Context, name string) (Chart, error)
}

// Router exposes the chart domain via HTTP.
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

// ListCharts implements StrictServerInterface.
func (r *Router) ListCharts(ctx context.Context, _ ListChartsRequestObject) (ListChartsResponseObject, error) {
	charts, err := r.service.List(ctx)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list charts: %w", err)
		}

		return ListChartsdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListCharts200JSONResponse(charts), nil
}

// GetChart implements StrictServerInterface.
func (r *Router) GetChart(ctx context.Context, req GetChartRequestObject) (GetChartResponseObject, error) {
	chart, err := r.service.Get(ctx, req.Name)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to get chart: %w", err)
		}

		return GetChartdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetChart200JSONResponse(chart), nil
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
