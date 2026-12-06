package problem_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var errBoom = errors.New("boom")

func TestHandlers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler func(http.ResponseWriter, *http.Request, error)
		status  int
		detail  string
	}{
		{name: "bad request", handler: problem.BadRequest, status: http.StatusBadRequest, detail: "boom"},
		{name: "internal error hides details", handler: problem.InternalError, status: http.StatusInternalServerError},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			testCase.handler(rec, req, errBoom)

			if rec.Code != testCase.status {
				t.Fatalf("got status %d, want %d", rec.Code, testCase.status)
			}

			if got := rec.Header().Get("Content-Type"); got != problem.ContentType {
				t.Fatalf("got content type %q", got)
			}

			var details problem.Details

			err := json.Unmarshal(rec.Body.Bytes(), &details)
			if err != nil {
				t.Fatal(err)
			}

			want := problem.Details{Title: http.StatusText(testCase.status), Status: testCase.status, Detail: testCase.detail}
			if details != want {
				t.Fatalf("got %+v, want %+v", details, want)
			}
		})
	}
}
