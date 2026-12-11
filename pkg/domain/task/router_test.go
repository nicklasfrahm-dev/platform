package task_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// serve sends a request to the routes of service and decodes the response
// into out, unless it is nil, and returns the status code.
func serve(t *testing.T, service *task.Service, method, path, body string, out any) int {
	t.Helper()

	mux := http.NewServeMux()
	task.NewRouter(service).Register(mux)

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)

	if out != nil && recorder.Code < http.StatusBadRequest {
		err := json.NewDecoder(recorder.Body).Decode(out)
		if err != nil {
			t.Fatal(err)
		}
	}

	return recorder.Code
}

func TestRouterCreateTask(t *testing.T) {
	t.Parallel()

	service := newService(t, &fakeStore{}, fakeDriver{})

	var created task.Task

	code := serve(t, service, http.MethodPost, "/api/v1/tasks",
		`{"spec":{"type":"ChartUpgrade","targets":[{"service":"`+target+`"}]}}`, &created)
	if code != http.StatusCreated || created.Status.Phase != task.TaskPhaseOpen {
		t.Fatalf("got status %d with %+v, want 201 with an open task", code, created.Status)
	}

	deadline := time.Now().Add(waitTimeout)

	for {
		var status task.TaskStatus

		code = serve(t, service, http.MethodGet, "/api/v1/tasks/"+created.Metadata.Name+"/status", "", &status)
		if code == http.StatusOK && status.PullRequest != nil {
			return
		}

		if code != http.StatusOK || time.Now().After(deadline) {
			t.Fatalf("got status %d with %+v, want the status to report the pull request", code, status)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestRouterGetTaskStatusNotFound(t *testing.T) {
	t.Parallel()

	service := newService(t, &fakeStore{}, fakeDriver{})

	code := serve(t, service, http.MethodGet, "/api/v1/tasks/019af5d2-3c4e-7a1b-9c2d-000000000000/status", "", nil)
	if code != http.StatusNotFound {
		t.Fatalf("got status %d, want 404", code)
	}
}
