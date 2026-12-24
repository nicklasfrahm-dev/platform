package task

import (
	"context"
	"errors"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

var _ StrictServerInterface = (*Router)(nil)

// Router exposes the task domain via HTTP.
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

// ListTasks implements StrictServerInterface.
func (r *Router) ListTasks(ctx context.Context, _ ListTasksRequestObject) (ListTasksResponseObject, error) {
	tasks, err := r.service.List(ctx)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, err
		}

		return ListTasksdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListTasks200JSONResponse(tasks), nil
}

// CreateTask implements StrictServerInterface.
func (r *Router) CreateTask(ctx context.Context, req CreateTaskRequestObject) (CreateTaskResponseObject, error) {
	if req.Body == nil {
		err := errors.New("missing request body") //nolint:err113 // Only reported to the client.

		return CreateTaskdefaultApplicationProblemPlusJSONResponse{
			StatusCode: http.StatusBadRequest,
			Body:       newProblem(http.StatusBadRequest, err),
		}, nil
	}

	task, err := r.service.Create(ctx, req.Body.Spec)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, err
		}

		return CreateTaskdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return CreateTask201JSONResponse(task), nil
}

// GetTask implements StrictServerInterface.
func (r *Router) GetTask(ctx context.Context, req GetTaskRequestObject) (GetTaskResponseObject, error) {
	task, err := r.service.Get(ctx, req.Id)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, err
		}

		return GetTaskdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetTask200JSONResponse(task), nil
}

// GetTaskStatus implements StrictServerInterface.
func (r *Router) GetTaskStatus(
	ctx context.Context,
	req GetTaskStatusRequestObject,
) (GetTaskStatusResponseObject, error) {
	task, err := r.service.Get(ctx, req.Id)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, err
		}

		return GetTaskStatusdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetTaskStatus200JSONResponse(task.Status), nil
}

// RetryTask implements StrictServerInterface.
func (r *Router) RetryTask(ctx context.Context, req RetryTaskRequestObject) (RetryTaskResponseObject, error) {
	task, err := r.service.Retry(ctx, req.Id)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, err
		}

		return RetryTaskdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return RetryTask201JSONResponse(task), nil
}

// ErrorStatus maps domain errors to HTTP status codes. Unknown errors are
// reported as internal errors by the caller.
func ErrorStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, true
	case errors.Is(err, ErrInvalid):
		return http.StatusUnprocessableEntity, true
	case errors.Is(err, ErrConflict):
		return http.StatusConflict, true
	case errors.Is(err, ErrDisabled), errors.Is(err, configuration.ErrUnavailable),
		errors.Is(err, workflow.ErrUnavailable):
		return http.StatusServiceUnavailable, true
	default:
		return 0, false
	}
}

func newProblem(status int, err error) Problem {
	return Problem{Title: http.StatusText(status), Status: status, Detail: err.Error()}
}
