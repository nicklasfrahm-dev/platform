// Package problem writes RFC 9457 problem details responses.
package problem

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// ContentType is the media type of problem details responses.
const ContentType = "application/problem+json"

// Details is an RFC 9457 problem details object.
type Details struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Write writes a problem details response with the given status and detail.
func Write(writer http.ResponseWriter, status int, detail string) {
	body, err := json.Marshal(Details{
		Title:  http.StatusText(status),
		Status: status,
		Detail: detail,
	})
	if err != nil {
		http.Error(writer, http.StatusText(status), status)

		return
	}

	writer.Header().Set("Content-Type", ContentType)
	writer.WriteHeader(status)
	_, _ = writer.Write(body)
}

// BadRequest reports a malformed request. Its signature matches the request
// error handlers of the generated OpenAPI servers.
func BadRequest(writer http.ResponseWriter, _ *http.Request, err error) {
	Write(writer, http.StatusBadRequest, err.Error())
}

// InternalError logs err and reports an internal error without leaking its
// details. Its signature matches the response error handlers of the generated
// OpenAPI servers.
func InternalError(writer http.ResponseWriter, req *http.Request, err error) {
	slog.ErrorContext(req.Context(), "Failed to handle request",
		slog.String("method", req.Method),
		slog.String("path", req.URL.Path),
		slog.Any("error", err),
	)

	Write(writer, http.StatusInternalServerError, "")
}
