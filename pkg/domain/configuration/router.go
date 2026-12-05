package configuration

import (
	"bytes"
	"context"
	"errors"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var _ StrictServerInterface = (*Router)(nil)

// Router exposes the configuration service via HTTP.
type Router struct {
	service *Service
}

// NewRouter creates a router for the service.
func NewRouter(service *Service) *Router {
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

// GetRevision implements StrictServerInterface.
func (r *Router) GetRevision(ctx context.Context, _ GetRevisionRequestObject) (GetRevisionResponseObject, error) {
	revision, err := r.service.Revision(ctx)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, err
		}

		return GetRevisiondefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetRevision200JSONResponse(revision), nil
}

// ListEntries implements StrictServerInterface.
func (r *Router) ListEntries(ctx context.Context, req ListEntriesRequestObject) (ListEntriesResponseObject, error) {
	entries, err := r.service.List(ctx, req.Params.Path)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, err
		}

		return ListEntriesdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListEntries200JSONResponse{Items: entries}, nil
}

// GetFile implements StrictServerInterface.
func (r *Router) GetFile(ctx context.Context, req GetFileRequestObject) (GetFileResponseObject, error) {
	data, err := r.service.ReadFile(ctx, req.Params.Path)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, err
		}

		return GetFiledefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetFile200ApplicationoctetStreamResponse{Body: bytes.NewReader(data), ContentLength: int64(len(data))}, nil
}

// errorStatus maps domain errors to HTTP status codes. Unknown errors are
// reported as internal errors by the caller.
func errorStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, true
	case errors.Is(err, ErrInvalidPath):
		return http.StatusBadRequest, true
	case errors.Is(err, ErrUnavailable):
		return http.StatusServiceUnavailable, true
	default:
		return 0, false
	}
}

func newProblem(status int, err error) Problem {
	return Problem{Title: http.StatusText(status), Status: status, Detail: err.Error()}
}
