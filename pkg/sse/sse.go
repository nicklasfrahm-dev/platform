// Package sse implements a minimal writer for server-sent events.
package sse

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Writer writes server-sent events to an HTTP response.
type Writer struct {
	response   http.ResponseWriter
	controller *http.ResponseController
}

// NewWriter prepares response for streaming events. It disables the server's
// write deadline for this response because streams are long-lived.
func NewWriter(response http.ResponseWriter) (*Writer, error) {
	controller := http.NewResponseController(response)

	// Writers without deadline support have no deadline to disable.
	err := controller.SetWriteDeadline(time.Time{})
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return nil, fmt.Errorf("failed to disable write deadline: %w", err)
	}

	header := response.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	response.WriteHeader(http.StatusOK)

	err = controller.Flush()
	if err != nil {
		return nil, fmt.Errorf("failed to flush stream: %w", err)
	}

	return &Writer{response: response, controller: controller}, nil
}

// Event writes a named event. Multi-line data is split into multiple data
// fields, which the client joins with newlines again.
func (s *Writer) Event(name string, data []byte) error {
	return s.EventWithID("", name, data)
}

// EventWithID writes a named event with an ID, which the client sends back
// in the Last-Event-ID header when it reconnects. An empty ID is omitted.
func (s *Writer) EventWithID(id, name string, data []byte) error {
	var buf bytes.Buffer

	if id != "" {
		buf.WriteString("id: ")
		buf.WriteString(id)
		buf.WriteByte('\n')
	}

	buf.WriteString("event: ")
	buf.WriteString(name)
	buf.WriteByte('\n')

	for line := range bytes.Lines(data) {
		buf.WriteString("data: ")
		buf.Write(bytes.TrimRight(line, "\r\n"))
		buf.WriteByte('\n')
	}

	if len(data) == 0 {
		buf.WriteString("data:\n")
	}

	buf.WriteByte('\n')

	return s.write(buf.Bytes())
}

// Comment writes a comment line, which clients ignore. It is used as a
// heartbeat to keep intermediaries from closing idle connections.
func (s *Writer) Comment(text string) error {
	return s.write([]byte(": " + text + "\n\n"))
}

func (s *Writer) write(data []byte) error {
	_, err := s.response.Write(data)
	if err != nil {
		return fmt.Errorf("failed to write event: %w", err)
	}

	err = s.controller.Flush()
	if err != nil {
		return fmt.Errorf("failed to flush event: %w", err)
	}

	return nil
}
