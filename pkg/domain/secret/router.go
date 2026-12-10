package secret

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var _ StrictServerInterface = (*Router)(nil)

// Store provides access to the secrets of services.
type Store interface {
	List(ctx context.Context, name, environment string) (SecretList, error)
	Get(ctx context.Context, name, environment, key string) (Secret, error)
	Set(ctx context.Context, name, environment, key, value string) (Secret, error)
	Delete(ctx context.Context, name, environment, key string) error
}

// Router exposes the secret domain via HTTP.
type Router struct {
	secrets Store
}

// NewRouter creates a router for the secrets.
func NewRouter(secrets Store) *Router {
	return &Router{secrets: secrets}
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

// ListSecrets implements StrictServerInterface.
func (r *Router) ListSecrets(ctx context.Context, req ListSecretsRequestObject) (ListSecretsResponseObject, error) {
	secrets, err := r.secrets.List(ctx, req.Service, req.Environment)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list secrets: %w", err)
		}

		return ListSecretsdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListSecrets200JSONResponse(secrets), nil
}

// GetSecret implements StrictServerInterface.
func (r *Router) GetSecret(ctx context.Context, req GetSecretRequestObject) (GetSecretResponseObject, error) {
	secret, err := r.secrets.Get(ctx, req.Service, req.Environment, req.Key)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to get secret: %w", err)
		}

		return GetSecretdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetSecret200JSONResponse(secret), nil
}

// SetSecret implements StrictServerInterface.
func (r *Router) SetSecret(ctx context.Context, req SetSecretRequestObject) (SetSecretResponseObject, error) {
	if req.Body == nil {
		status := http.StatusBadRequest
		err := fmt.Errorf("%w: missing value", ErrInvalid)

		return SetSecretdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	secret, err := r.secrets.Set(ctx, req.Service, req.Environment, req.Key, req.Body.Value)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to set secret: %w", err)
		}

		return SetSecretdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return SetSecret200JSONResponse(secret), nil
}

// DeleteSecret implements StrictServerInterface.
func (r *Router) DeleteSecret(ctx context.Context, req DeleteSecretRequestObject) (DeleteSecretResponseObject, error) {
	err := r.secrets.Delete(ctx, req.Service, req.Environment, req.Key)
	if err != nil {
		status, ok := ErrorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to delete secret: %w", err)
		}

		return DeleteSecretdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return DeleteSecret204Response{}, nil
}

// ErrorStatus maps domain errors to HTTP status codes. Unknown errors are
// reported as internal errors by the caller.
func ErrorStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrInvalid):
		return http.StatusBadRequest, true
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrNotDeployed), errors.Is(err, service.ErrNotFound):
		return http.StatusNotFound, true
	case errors.Is(err, ErrAmbiguous):
		return http.StatusConflict, true
	case errors.Is(err, ErrNotConfigured):
		return http.StatusNotImplemented, true
	case errors.Is(err, ErrProvider):
		return http.StatusBadGateway, true
	case errors.Is(err, configuration.ErrUnavailable):
		return http.StatusServiceUnavailable, true
	default:
		return 0, false
	}
}

func newProblem(status int, err error) Problem {
	return Problem{Title: http.StatusText(status), Status: status, Detail: err.Error()}
}
