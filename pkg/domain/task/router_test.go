package task_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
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
		`{"spec":{"type":"ChartUpgrade","application":"`+target+`"}}`, &created)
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

func TestRouterRetryTask(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		recorded []task.Task
		code     int
	}{
		{
			name:     "failed task",
			recorded: []task.Task{retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseFailed)},
			code:     http.StatusCreated,
		},
		{
			name:     "running task",
			recorded: []task.Task{retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseRunning)},
			code:     http.StatusUnprocessableEntity,
		},
		{
			name: "equal task running",
			recorded: []task.Task{
				retryRecord(retriedTask, upgradeSpec(target), task.TaskPhaseFailed),
				retryRecord(equalTask, upgradeSpec(target), task.TaskPhaseRunning),
			},
			code: http.StatusConflict,
		},
		{name: "unknown task", code: http.StatusNotFound},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			records := task.NewMemoryRecords()
			for _, recorded := range testCase.recorded {
				_, err := records.Put(t.Context(), recorded)
				if err != nil {
					t.Fatal(err)
				}
			}

			service := newRecordingService(t, &fakeStore{}, records, fakeDriver{})

			var retried task.Task

			code := serve(t, service, http.MethodPost, "/api/v1/tasks/"+retriedTask+"/retry", "", &retried)
			if code != testCase.code {
				t.Fatalf("got status %d, want %d", code, testCase.code)
			}

			created := code == http.StatusCreated
			if created && (retried.Metadata.Name == retriedTask || retried.Status.Phase != task.TaskPhaseOpen) {
				t.Fatalf("got %+v, want a new open task", retried)
			}
		})
	}
}

func TestErrorStatus(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err    error
		status int
		ok     bool
	}{
		"not found": {
			err:    fmt.Errorf("failed to get task: %w", task.ErrNotFound),
			status: http.StatusNotFound,
			ok:     true,
		},
		"workflows unavailable": {
			err:    fmt.Errorf("failed to start task: %w", workflow.ErrUnavailable),
			status: http.StatusServiceUnavailable,
			ok:     true,
		},
		"unknown": {
			err: errBoom,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status, ok := task.ErrorStatus(test.err)
			if status != test.status || ok != test.ok {
				t.Fatalf("got %d, %t, want %d, %t", status, ok, test.status, test.ok)
			}
		})
	}
}
