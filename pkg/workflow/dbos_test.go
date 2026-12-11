package workflow_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// envTestDatabaseURL names a throwaway database for the tests of DBOS.
	envTestDatabaseURL = "UP_TEST_DATABASE_URL"
	// shutdownTimeout bounds shutting down an engine.
	shutdownTimeout = 5 * time.Second
)

// newDBOS creates an engine on the test database. Every test uses its own
// version, so that engines do not resume the workflows of other tests.
func newDBOS(t *testing.T, version string) *workflow.DBOS {
	t.Helper()

	url := os.Getenv(envTestDatabaseURL)
	if url == "" {
		t.Skipf("%s is not set", envTestDatabaseURL)
	}

	engine, err := workflow.NewDBOS(context.WithoutCancel(t.Context()), workflow.DBOSConfig{
		AppName:     "up-test",
		DatabaseURL: url,
		Version:     version,
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	return engine
}

// launch launches an engine and shuts it down after the test.
func launch(t *testing.T, engine *workflow.DBOS) {
	t.Helper()

	err := engine.Launch()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = engine.Shutdown(shutdownTimeout) })
}

func TestDBOS(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	engine := newDBOS(t, "test"+suffix)
	fix := register(t, engine, suffix)
	launch(t, engine)

	for name, test := range engineTests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			test(t, fix)
		})
	}
}

// resumable is a workflow that counts its first step and then waits until
// its key is released.
type resumable struct {
	counted atomic.Int32
}

func (r *resumable) run(ctx workflow.Context, key string) (string, error) {
	_, err := workflow.Step(ctx, "count", func(context.Context) (int32, error) {
		return r.counted.Add(1), nil
	})
	if err != nil {
		return "", fmt.Errorf("failed to count: %w", err)
	}

	return block(ctx, key)
}

// TestDBOSResumes checks that a workflow interrupted by a shutdown is
// resumed by the next engine after its last completed step.
func TestDBOSResumes(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	name := "resume" + suffix
	key := uuid.NewString()
	release := hold(key)
	counter := &resumable{}

	first := newDBOS(t, "test"+suffix)

	interrupted, err := workflow.Register(first, name, counter.run)
	if err != nil {
		t.Fatal(err)
	}

	err = first.Launch()
	if err != nil {
		t.Fatal(err)
	}

	run, err := interrupted.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return counter.counted.Load() == 1 })

	// The step waits, so the workflow is still running when the engine
	// stops.
	_ = first.Shutdown(time.Second)

	second := newDBOS(t, "test"+suffix)

	_, err = workflow.Register(second, name, counter.run)
	if err != nil {
		t.Fatal(err)
	}

	launch(t, second)
	release()

	status := waitForState(t, second, name, run.ID(), workflow.StateSucceeded)

	output, err := workflow.Decode[string](status.Output)
	if err != nil || output != key {
		t.Fatalf("got output %s, %v, want %s", status.Output, err, key)
	}

	if counted := counter.counted.Load(); counted != 1 {
		t.Fatalf("got the first step run %d times, want once", counted)
	}
}

// waitFor waits until done reports true.
func waitFor(t *testing.T, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(waitTimeout)

	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// waitForState waits until a workflow is in state and returns its status.
func waitForState(t *testing.T, engine workflow.Engine, name, workflowID string, state workflow.State) workflow.Status {
	t.Helper()

	var status workflow.Status

	waitFor(t, func() bool {
		status = find(t, engine, name, workflowID)

		return status.State == state || status.State == workflow.StateFailed
	})

	if status.State != state {
		t.Fatalf("got %+v, want %s", status, state)
	}

	return status
}
