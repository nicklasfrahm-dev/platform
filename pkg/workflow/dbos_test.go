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
	// testLeaseTTL is the lease of the engines, short so that tests take
	// over the workflows of crashed engines quickly.
	testLeaseTTL = 3 * time.Second
)

// newDBOS creates an engine on the test database. Every test uses its own
// version, so that engines do not resume the workflows of other tests, and
// every engine is an executor of its own, so that an engine takes over the
// workflows of another one only once it released or lost its lease.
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
		ExecutorID:  "test-" + uuid.NewString(),
		LeaseTTL:    testLeaseTTL,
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

	interrupted, err := workflow.Register(first, name, workflow.Versions[string, string]{1: counter.run})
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

	_, err = workflow.Register(second, name, workflow.Versions[string, string]{1: counter.run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, second)
	release()

	status := waitForSucceeded(t, second, interrupted.Name(), run.ID())

	output, err := workflow.Decode[string](status.Output)
	if err != nil || output != key {
		t.Fatalf("got output %s, %v, want %s", status.Output, err, key)
	}

	if counted := counter.counted.Load(); counted != 1 {
		t.Fatalf("got the first step run %d times, want once", counted)
	}
}

// patchable is a workflow whose path after its first step changes: the
// unpatched one runs the step old, the patched one the step new.
type patchable struct {
	patch   bool
	patched atomic.Bool
	oldRuns atomic.Int32
	newRuns atomic.Int32
}

func (p *patchable) run(ctx workflow.Context, key string) (string, error) {
	_, err := workflow.Step(ctx, "first", func(context.Context) (string, error) { return "first", nil })
	if err != nil {
		return "", fmt.Errorf("failed to run first step: %w", err)
	}

	patched := false

	if p.patch {
		patched, err = ctx.Patched("new-step")
		if err != nil {
			return "", fmt.Errorf("failed to check patch: %w", err)
		}

		p.patched.Store(patched)
	}

	step := "old"
	if patched {
		step = "new"
	}

	_, err = workflow.Step(ctx, step, func(context.Context) (string, error) {
		if patched {
			p.newRuns.Add(1)
		} else {
			p.oldRuns.Add(1)
		}

		return step, nil
	})
	if err != nil {
		return "", fmt.Errorf("failed to run %s step: %w", step, err)
	}

	return block(ctx, key)
}

// TestDBOSPatchKeepsOldPath checks that a workflow that passed a patch point
// before the patch existed resumes on the old path.
func TestDBOSPatchKeepsOldPath(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	name := "patch" + suffix
	key := uuid.NewString()
	release := hold(key)

	unpatched := &patchable{}
	first := newDBOS(t, "test"+suffix)

	old, err := workflow.Register(first, name, workflow.Versions[string, string]{1: unpatched.run})
	if err != nil {
		t.Fatal(err)
	}

	err = first.Launch()
	if err != nil {
		t.Fatal(err)
	}

	run, err := old.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	// The old step ran and is recorded right after, while the last step
	// waits.
	waitFor(t, func() bool { return unpatched.oldRuns.Load() == 1 })
	time.Sleep(time.Second)

	_ = first.Shutdown(time.Second)

	patched := &patchable{patch: true}
	second := newDBOS(t, "test"+suffix)

	_, err = workflow.Register(second, name, workflow.Versions[string, string]{1: patched.run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, second)
	release()

	waitForSucceeded(t, second, old.Name(), run.ID())

	if patched.patched.Load() || patched.newRuns.Load() != 0 {
		t.Fatal("got the new path, want the resumed workflow to stay on the old path")
	}
}

// versioned counts the runs of the steps of two versions of a workflow. The
// first version waits until its key is released, the second one does not.
type versioned struct {
	v1Runs atomic.Int32
	v2Runs atomic.Int32
}

func (v *versioned) runV1(ctx workflow.Context, key string) (string, error) {
	_, err := workflow.Step(ctx, "v1", func(context.Context) (int32, error) { return v.v1Runs.Add(1), nil })
	if err != nil {
		return "", fmt.Errorf("failed to run v1 step: %w", err)
	}

	return block(ctx, key)
}

func (v *versioned) runV2(ctx workflow.Context, _ string) (string, error) {
	_, err := workflow.Step(ctx, "v2", func(context.Context) (int32, error) { return v.v2Runs.Add(1), nil })
	if err != nil {
		return "", fmt.Errorf("failed to run v2 step: %w", err)
	}

	return "v2", nil
}

// interruptV1 starts the first version of the versioned workflow on an
// engine that is shut down while the workflow waits, and returns its ID.
func interruptV1(t *testing.T, suffix, name, key string, runs *versioned) string {
	t.Helper()

	engine := newDBOS(t, "test"+suffix)

	old, err := workflow.Register(engine, name, workflow.Versions[string, string]{1: runs.runV1})
	if err != nil {
		t.Fatal(err)
	}

	err = engine.Launch()
	if err != nil {
		t.Fatal(err)
	}

	run, err := old.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return runs.v1Runs.Load() == 1 })

	_ = engine.Shutdown(time.Second)

	return run.ID()
}

// TestDBOSRunsVersionsSideBySide checks that a release with a new version of
// a workflow resumes the workflows in flight with the version they started,
// while it starts new workflows with the new version.
func TestDBOSRunsVersionsSideBySide(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	name := "versioned" + suffix
	key := uuid.NewString()
	release := hold(key)
	runs := &versioned{}
	inFlight := interruptV1(t, suffix, name, key, runs)

	second := newDBOS(t, "test"+suffix)

	current, err := workflow.Register(second, name, workflow.Versions[string, string]{1: runs.runV1, 2: runs.runV2})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, second)

	started, err := current.Start(t.Context(), "new", workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	got, err := started.Result(waitContext(t))
	if err != nil || got != "v2" {
		t.Fatalf("got %s, %v, want a new workflow to run the latest version", got, err)
	}

	release()

	status := waitForSucceeded(t, second, name+"/v1", inFlight)
	if status.Name != name+"/v1" || runs.v1Runs.Load() != 1 || runs.v2Runs.Load() != 1 {
		t.Fatalf("got %s with %d v1 and %d v2 runs, want the workflow in flight to finish with v1",
			status.Name, runs.v1Runs.Load(), runs.v2Runs.Load())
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

// waitForSucceeded waits until a workflow succeeded and returns its status.
func waitForSucceeded(t *testing.T, engine workflow.Engine, name, workflowID string) workflow.Status {
	t.Helper()

	var status workflow.Status

	waitFor(t, func() bool {
		status = find(t, engine, name, workflowID)

		return status.State == workflow.StateSucceeded || status.State == workflow.StateFailed
	})

	if status.State != workflow.StateSucceeded {
		t.Fatalf("got %+v, want %s", status, workflow.StateSucceeded)
	}

	return status
}
