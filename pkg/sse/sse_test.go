package sse_test

import (
	"net/http/httptest"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/sse"
)

func TestWriter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		event string
		data  string
		want  string
	}{
		{name: "single line", event: "a", data: "<p>x</p>", want: "event: a\ndata: <p>x</p>\n\n"},
		{name: "multiple lines", event: "b", data: "1\r\n2\n3", want: "event: b\ndata: 1\ndata: 2\ndata: 3\n\n"},
		{name: "empty", event: "c", data: "", want: "event: c\ndata:\n\n"},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()

			writer, err := sse.NewWriter(rec)
			if err != nil {
				t.Fatal(err)
			}

			err = writer.Event(testCase.event, []byte(testCase.data))
			if err != nil {
				t.Fatal(err)
			}

			if got := rec.Body.String(); got != testCase.want {
				t.Fatalf("got %q, want %q", got, testCase.want)
			}

			if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
				t.Fatalf("got content type %q", got)
			}
		})
	}
}
