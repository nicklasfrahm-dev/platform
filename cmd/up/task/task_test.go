package task_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	"github.com/nicklasfrahm-dev/platform/cmd/up/task"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// waitTimeout bounds how long the test waits for a task.
	waitTimeout = 10 * time.Second
	// certManager is the chart that the test releases.
	certManager = "cert-manager"
)

// memoryStore opens pull requests in memory.
type memoryStore struct {
	mu    sync.Mutex
	tasks []domain.Task
}

func (s *memoryStore) List(context.Context) ([]domain.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]domain.Task(nil), s.tasks...), nil
}

func (s *memoryStore) Get(context.Context, string) (domain.Task, error) {
	return domain.Task{}, domain.ErrNotFound
}

func (*memoryStore) Commit(context.Context, domain.Change) (string, error)     { return "commit", nil }
func (*memoryStore) Branch(context.Context, domain.Task, string) error         { return nil }
func (*memoryStore) Label(context.Context, domain.PullRequest) error           { return nil }
func (*memoryStore) EnableAutoMerge(context.Context, domain.PullRequest) error { return nil }
func (*memoryStore) DeleteBranch(context.Context, domain.Task) error           { return nil }
func (*memoryStore) Cancel(context.Context, domain.Task, string) error         { return nil }
func (*memoryStore) Rebase(context.Context, domain.Task, domain.Change) (bool, error) {
	return false, nil
}

func (*memoryStore) UpdatePullRequests(context.Context) ([]domain.PullRequest, error) {
	return nil, nil
}
func (*memoryStore) Outdated(context.Context) ([]domain.PullRequest, error) { return nil, nil }
func (*memoryStore) UpdatePullRequest(context.Context, int) (bool, error)   { return true, nil }

func (s *memoryStore) OpenPullRequest(
	_ context.Context,
	opened domain.Task,
	_ domain.Change,
) (domain.PullRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	pull := domain.PullRequest{Number: 7, Url: "https://github.com/pr/7", State: domain.PullRequestStateOpen}
	opened.Status.Phase, opened.Status.PullRequest = domain.TaskPhaseRunning, &pull
	s.tasks = append(s.tasks, opened)

	return pull, nil
}

// recordingDriver plans a fixed change and records the spec it planned.
type recordingDriver struct {
	mu   sync.Mutex
	spec domain.TaskSpec
}

func (d *recordingDriver) Plan(_ context.Context, spec domain.TaskSpec) (domain.Change, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.spec = spec

	return domain.Change{Title: "release", Base: "abc", Files: map[string][]byte{"a": []byte("b")}}, nil
}

func (d *recordingDriver) planned() domain.TaskSpec {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.spec
}

// signedIn serves the task API of service and returns the path of a client
// configuration that is signed in to it.
func signedIn(t *testing.T, service *domain.Service) string {
	t.Helper()

	mux := http.NewServeMux()
	domain.NewRouter(service).Register(mux)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+clienttest.IDToken {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)

			return
		}

		mux.ServeHTTP(writer, req)
	}))
	t.Cleanup(server.Close)

	sess, _ := clienttest.NewTestSession(t, clienttest.OIDCServer(server.URL, clienttest.IssuerURL))

	creds := client.Credentials{
		Issuer: clienttest.IssuerURL, ClientID: "up", IDToken: clienttest.IDToken,
		Expiry: time.Now().Add(time.Hour),
	}

	err := creds.Save(client.CredentialsPath(sess.ConfigPath, clienttest.ServerName))
	if err != nil {
		t.Fatal(err)
	}

	return sess.ConfigPath
}

func TestCommands(t *testing.T) {
	t.Parallel()

	driver := &recordingDriver{}

	drivers := domain.Drivers{domain.ChartRelease: driver}

	service, err := domain.NewService(&memoryStore{}, domain.NewMemoryRecords(), drivers,
		workflow.NewMemory(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	config := []string{"--config", signedIn(t, service)}

	out, err := clienttest.Run(t, task.RootCommand(), "", append([]string{
		"create", "--type", "ChartRelease", "--application", certManager,
		"--version", "1.19.1", "--targets", "cert-manager,envoy-gateway:image.tag",
	}, config...)...)
	if err != nil {
		t.Fatal(err)
	}

	clienttest.AssertOutput(t, out, []string{"Created task", "up task status"})

	id := strings.Fields(out)[2]
	id = strings.Trim(id, `".`)

	waitForPullRequest(t, config, id)

	want := domain.TaskSpec{
		Type:        domain.ChartRelease,
		Application: certManager,
		Version:     "1.19.1",
		Targets:     []domain.TaskTarget{{Service: certManager}, {Service: "envoy-gateway", Key: "image.tag"}},
	}
	if got := driver.planned(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got spec %+v, want %+v", got, want)
	}
}

// waitForPullRequest waits until the status of the task shows its pull
// request.
func waitForPullRequest(t *testing.T, config []string, taskID string) {
	t.Helper()

	deadline := time.Now().Add(waitTimeout)

	for {
		out, err := clienttest.Run(t, task.RootCommand(), "", append([]string{"status", taskID}, config...)...)
		if err == nil && strings.Contains(out, "https://github.com/pr/7") {
			clienttest.AssertOutput(t, out, []string{"Phase:", "Running"})

			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("got %q, %v, want the status to show the pull request", out, err)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestCreateInvalidTargets(t *testing.T) {
	t.Parallel()

	_, err := clienttest.Run(t, task.RootCommand(), "", "create", "--type", "ChartRelease",
		"--application", certManager, "--targets", certManager+",")
	clienttest.AssertError(t, err, "Separate targets by commas")
}
