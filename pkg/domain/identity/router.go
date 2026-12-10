// Package identity serves the identity that the server authenticated a request
// as, so that clients can show who they are signed in as.
package identity

import (
	"context"
	"errors"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

// Kind is the kind of the identity resource.
const Kind = "Identity"

var _ StrictServerInterface = (*Router)(nil)

var errUnauthenticated = errors.New("the request is not authenticated")

// Router exposes the identity of requests via HTTP.
type Router struct{}

// NewRouter creates a router.
func NewRouter() *Router {
	return &Router{}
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

// GetIdentity implements StrictServerInterface. Requests reach it only once
// they are authenticated, so a missing identity is unexpected.
func (r *Router) GetIdentity(ctx context.Context, _ GetIdentityRequestObject) (GetIdentityResponseObject, error) {
	identity, ok := auth.FromContext(ctx)
	if !ok {
		return GetIdentitydefaultApplicationProblemPlusJSONResponse{
			StatusCode: http.StatusUnauthorized,
			Body: Problem{
				Title:  http.StatusText(http.StatusUnauthorized),
				Status: http.StatusUnauthorized,
				Detail: errUnauthenticated.Error(),
			},
		}, nil
	}

	return GetIdentity200JSONResponse(New(identity)), nil
}

// New returns the identity resource of an authenticated user.
func New(identity auth.Identity) Identity {
	groups := identity.Groups
	if groups == nil {
		groups = []string{}
	}

	return Identity{
		APIVersion: meta.APIVersion,
		Kind:       Kind,
		Metadata:   meta.Object(identity.Subject, ""),
		Status: IdentityStatus{
			Name:    identity.Name,
			Email:   identity.Email,
			Groups:  groups,
			Picture: identity.Picture,
			Expiry:  identity.Expiry,
		},
	}
}
