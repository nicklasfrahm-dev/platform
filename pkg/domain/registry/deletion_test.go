package registry_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
)

// fakeActions fakes the actions of the platform repository and the versions of
// the up image: starting the workflow that deletes versions lists a run of it
// that completed.
type fakeActions struct {
	mu         sync.Mutex
	dispatches []map[string]any
}

func (f *fakeActions) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	const workflow = "/repos/nicklasfrahm-dev/platform/actions/workflows/" + registry.DeletionWorkflow

	f.mu.Lock()
	defer f.mu.Unlock()

	switch path := req.URL.EscapedPath(); {
	case req.Method == http.MethodPost && path == workflow+"/dispatches":
		var dispatch map[string]any

		_ = json.NewDecoder(req.Body).Decode(&dispatch)
		f.dispatches = append(f.dispatches, dispatch)

		writer.WriteHeader(http.StatusNoContent)
	case path == workflow+"/runs":
		runs := []map[string]string{{"display_title": "Delete versions of images/up (other)", "status": "completed"}}
		if len(f.dispatches) > 0 {
			runs = append(runs, map[string]string{
				"display_title": "Delete versions of images/up (cleanup-1)", "status": "completed",
				"html_url": "https://github.com/runs/2",
			})
		}

		err := json.NewEncoder(writer).Encode(map[string][]map[string]string{"workflow_runs": runs})
		if err != nil {
			writer.WriteHeader(http.StatusInternalServerError)
		}
	case path == "/orgs/nicklasfrahm-dev/packages/container/images%2Fup/versions/7":
		_, _ = writer.Write([]byte(`{"id": 7}`))
	default:
		writer.WriteHeader(http.StatusNotFound)
	}
}

// newDeletionRepository creates a repository whose actions are faked.
func newDeletionRepository(t *testing.T) (*registry.Repository, *fakeActions) {
	t.Helper()

	actions := &fakeActions{}
	server := httptest.NewServer(actions)
	t.Cleanup(server.Close)

	return registry.NewRepository(staticSource{repository: gitURL}, staticTokens{}, server.URL), actions
}

func TestRepositoryDeleteVersions(t *testing.T) {
	t.Parallel()

	repository, actions := newDeletionRepository(t)

	// A resumed cleanup does not start the workflow again.
	for range 2 {
		err := repository.DeleteVersions(t.Context(), "cleanup-1", upImage, []int64{7, 71, 72})
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(actions.dispatches) != 1 {
		t.Fatalf("dispatched %d times, want once", len(actions.dispatches))
	}

	inputs, _ := actions.dispatches[0]["inputs"].(map[string]any)
	if actions.dispatches[0]["ref"] != "main" || inputs["package"] != upImage || inputs["versions"] != "7,71,72" ||
		inputs["id"] != "cleanup-1" {
		t.Fatalf("dispatched %+v, want the versions of %s for cleanup-1 on main", actions.dispatches[0], upImage)
	}
}

func TestRepositoryAwaitDeletion(t *testing.T) {
	t.Parallel()

	repository, _ := newDeletionRepository(t)

	err := repository.DeleteVersions(t.Context(), "cleanup-1", upImage, []int64{7})
	if err != nil {
		t.Fatal(err)
	}

	run, err := repository.AwaitDeletion(t.Context(), "cleanup-1", upImage)
	if err != nil || run != "https://github.com/runs/2" {
		t.Fatalf("AwaitDeletion() = %q, %v, want the run of %s", run, err, upImage)
	}

	for id, want := range map[int64]bool{7: true, 71: false} {
		exists, err := repository.VersionExists(t.Context(), "nicklasfrahm-dev", upImage, id)
		if err != nil || exists != want {
			t.Fatalf("VersionExists(%d) = %t, %v, want %t", id, exists, err, want)
		}
	}
}
