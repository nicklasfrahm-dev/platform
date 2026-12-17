package web

import (
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
)

// AdminAs returns the editor without the sign in, serving every request as
// signed in with identity.
func (s *Server) AdminAs(identity auth.Identity) http.Handler {
	mux := s.adminMux()

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		mux.ServeHTTP(writer, req.WithContext(auth.WithIdentity(req.Context(), identity)))
	})
}
