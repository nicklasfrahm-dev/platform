package client

import "net/http"

// BearerClient exposes bearerClient to the tests.
func (s *Session) BearerClient(entry Server, token string) (*http.Client, error) {
	return s.bearerClient(entry, token)
}
