package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
)

// APIError is an error response of the API of a server, with the RFC 9457
// problem details that explain it, if the server sent them.
type APIError struct {
	// Server is the name of the server.
	Server string
	// Status is the status line of the response, such as 404 Not Found.
	Status string
	// StatusCode is the status code of the response.
	StatusCode int
	// Detail explains the problem, or is empty.
	Detail string
}

// Error implements error.
func (e *APIError) Error() string {
	msg := fmt.Sprintf("%v from server %q: %s", errStatus, e.Server, e.Status)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}

	return msg
}

// Unwrap returns the sentinel of unexpected statuses.
func (e *APIError) Unwrap() error {
	return errStatus
}

// problem holds the RFC 9457 problem details of an error response.
type problem struct {
	Detail string `json:"detail"`
}

// API sends a request to the API of the server in use, authenticated as the
// user, at path, such as /api/v1/whoami. body is sent as JSON unless it is
// nil, and a successful response is decoded into out unless it is nil.
// Rejected tokens suggest to sign in again, while all other error responses
// are returned as *APIError.
func (s *Session) API(ctx context.Context, method, path string, body, out any) error {
	cfg, err := LoadConfig(s.ConfigPath)
	if err != nil {
		return err
	}

	entry, err := cfg.Server("")
	if err != nil {
		return err
	}

	token, err := s.BearerToken(ctx, entry)
	if err != nil {
		return err
	}

	client, err := s.bearerClient(entry, token)
	if err != nil {
		return err
	}

	req, err := newJSONRequest(ctx, method, strings.TrimSuffix(entry.URL, "/")+path, body)
	if err != nil {
		return err
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reach server %q: %w", entry.Name, err)
	}

	defer func() { _ = resp.Body.Close() }()

	return decodeResponse(entry, resp, out)
}

// newJSONRequest creates a request that sends body as JSON unless it is nil.
func newJSONRequest(ctx context.Context, method, endpoint string, body any) (*http.Request, error) {
	var reader io.Reader

	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to encode request: %w", err)
		}

		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/json, application/problem+json")

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	return req, nil
}

// decodeResponse decodes a successful response into out unless it is nil,
// and reports error responses.
func decodeResponse(entry Server, resp *http.Response, out any) error {
	reader := io.LimitReader(resp.Body, maxResponseSize)

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return cli.NewError(fmt.Errorf("%w: %s", errRejected, resp.Status)).WithHint(loginHint(entry))
	case resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices:
		var details problem

		// The problem details are optional, the status alone is the error.
		_ = json.NewDecoder(reader).Decode(&details)

		return &APIError{Server: entry.Name, Status: resp.Status, StatusCode: resp.StatusCode, Detail: details.Detail}
	case out == nil:
		return nil
	}

	err := json.NewDecoder(reader).Decode(out)
	if err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	return nil
}
