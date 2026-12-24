package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	// The test of the recovery runs on SQLite, which needs no database.
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite"
	"github.com/google/uuid"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

// Executors of the tests of staleExecutors.
const (
	executorA    = "up-a"
	executorB    = "up-b"
	selfExecutor = "self"
)

func TestStaleExecutors(t *testing.T) {
	t.Parallel()

	pending := func(executors ...string) []dbos.WorkflowStatus {
		statuses := make([]dbos.WorkflowStatus, 0, len(executors))
		for _, executor := range executors {
			statuses = append(statuses, dbos.WorkflowStatus{ExecutorID: executor})
		}

		return statuses
	}

	tests := map[string]struct {
		pending []dbos.WorkflowStatus
		live    []string
		want    []string
	}{
		"no pending workflows": {
			live: []string{executorA},
		},
		"own workflows": {
			pending: pending(selfExecutor, selfExecutor),
		},
		"workflows of live executors": {
			pending: pending(executorA, executorB),
			live:    []string{executorA, executorB},
		},
		"workflows of executors without lease": {
			pending: pending(executorA, selfExecutor, executorB, executorA, "local"),
			live:    []string{executorB},
			want:    []string{executorA, "local"},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := workflow.StaleExecutors(test.pending, test.live, selfExecutor)
			if !slices.Equal(got, test.want) {
				t.Fatalf("got %v, want %v", got, test.want)
			}
		})
	}
}

// TestDBOSCanRecoverOtherExecutors pins the method of DBOS that recovers the
// workflows of other executors, which is not part of its documented API.
func TestDBOSCanRecoverOtherExecutors(t *testing.T) {
	t.Parallel()

	ctx, err := dbos.NewContext(t.Context(), dbos.Config{
		AppName:     "up-test",
		DatabaseURL: "sqlite::memory:",
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = dbos.Shutdown(ctx, shutdownTimeout) })

	if !workflow.CanRecover(ctx) {
		t.Fatal("got no RecoverPendingWorkflows, want DBOS to recover the workflows of other executors")
	}
}

// attempted is a workflow whose only step counts its attempts and waits
// until its key is released. An executor that takes over the workflow
// attempts the step again, as it was not recorded.
type attempted struct {
	attempts atomic.Int32
}

func (a *attempted) run(ctx workflow.Context, key string) (string, error) {
	released, err := workflow.Step(ctx, "attempt", func(ctx context.Context) (string, error) {
		a.attempts.Add(1)

		value, _ := gates.Load(key)

		gate, ok := value.(chan struct{})
		if !ok {
			return "", errBoom
		}

		select {
		case <-ctx.Done():
			return "", fmt.Errorf("failed to wait for %s: %w", key, ctx.Err())
		case <-gate:
			return key, nil
		}
	})
	if err != nil {
		return "", fmt.Errorf("failed to attempt: %w", err)
	}

	return released, nil
}

// TestDBOSTakesOverStaleExecutor checks that an executor leaves the workflows
// of an executor that holds its lease alone, and takes them over once that
// executor crashed and its lease expired.
func TestDBOSTakesOverStaleExecutor(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	name := "stale" + suffix
	key := uuid.NewString()
	release := hold(key)
	runs := &attempted{}

	first := newDBOS(t, "test"+suffix)

	crashed, err := workflow.Register(first, name, workflow.Versions[string, string]{1: runs.run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, first)

	run, err := crashed.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return runs.attempts.Load() == 1 })

	second := newDBOS(t, "test"+suffix)

	_, err = workflow.Register(second, name, workflow.Versions[string, string]{1: runs.run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, second)

	// The first executor renews its lease, so its workflow stays with it.
	time.Sleep(2 * testLeaseTTL)

	if attempts := runs.attempts.Load(); attempts != 1 {
		t.Fatalf("got %d attempts, want the workflow of a live executor not to be taken over", attempts)
	}

	err = first.Crash(time.Second)
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return runs.attempts.Load() == 2 })
	release()

	status := waitForSucceeded(t, second, crashed.Name(), run.ID())

	output, err := workflow.Decode[string](status.Output)
	if err != nil || output != key {
		t.Fatalf("got output %s, %v, want %s", status.Output, err, key)
	}
}

// TestDBOSFailsStepsOfTakenOverWorkflow checks that a step fails with
// ErrNotOwned once another executor took over its workflow.
func TestDBOSFailsStepsOfTakenOverWorkflow(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	name := "owned" + suffix
	key := uuid.NewString()
	release := hold(key)
	runs := &attempted{}
	errs := make(chan error, 4)

	run := func(ctx workflow.Context, key string) (string, error) {
		output, err := runs.run(ctx, key)
		errs <- err

		return output, err
	}

	first := newDBOS(t, "test"+suffix)

	owned, err := workflow.Register(first, name, workflow.Versions[string, string]{1: run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, first)

	_, err = owned.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return runs.attempts.Load() == 1 })

	// The first executor stops renewing its lease, but its workflow keeps
	// running, like a process that hung, until the second one took over.
	first.StopLease()

	second := newDBOS(t, "test"+suffix)

	_, err = workflow.Register(second, name, workflow.Versions[string, string]{1: run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, second)
	waitFor(t, func() bool { return runs.attempts.Load() == 2 })
	release()

	succeeded, notOwned := countOutcomes(t, errs, 2)
	if succeeded != 1 || notOwned != 1 {
		t.Fatalf("got %d executions that succeeded and %d that were not owned, want one each", succeeded, notOwned)
	}
}

// TestDBOSLaunchesAgainAfterFence checks that an engine that lost its lease
// stops its workflows, starts no new ones and resumes them once it launched
// them again.
func TestDBOSLaunchesAgainAfterFence(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	name := "fenced" + suffix
	key := uuid.NewString()
	release := hold(key)
	runs := &attempted{}

	engine := newDBOS(t, "test"+suffix)

	fenced, err := workflow.Register(engine, name, workflow.Versions[string, string]{1: runs.run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, engine)

	run, err := fenced.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return runs.attempts.Load() == 1 })

	// The handle waits for the workflow while it is stopped and launched
	// again.
	results := make(chan error, 1)
	waiting := waitContext(t)

	go func() {
		output, err := run.Result(waiting)
		if err == nil && output != key {
			err = fmt.Errorf("got output %s, want %s", output, key) //nolint:err113 // The test reports the output.
		}

		results <- err
	}()

	// The lease is not renewed, so that the workflows stay stopped until
	// they are launched again.
	engine.StopLease()

	if !engine.Fence() {
		t.Fatal("got workflows that did not stop, want them to stop")
	}

	_, err = fenced.Start(t.Context(), uuid.NewString(), workflow.StartOptions{Queue: testQueue})
	if !errors.Is(err, workflow.ErrUnavailable) {
		t.Fatalf("got %v, want %v while the workflows are stopped", err, workflow.ErrUnavailable)
	}

	err = engine.Relaunch()
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return runs.attempts.Load() == 2 })
	release()

	err = <-results
	if err != nil {
		t.Fatal(err)
	}
}

// TestDBOSRenewsLeaseAfterFence checks that an engine that lost its lease
// launches its workflows again once it renewed the lease.
func TestDBOSRenewsLeaseAfterFence(t *testing.T) {
	t.Parallel()

	suffix := "-" + uuid.NewString()
	name := "renewed" + suffix
	key := uuid.NewString()
	release := hold(key)
	runs := &attempted{}

	engine := newDBOS(t, "test"+suffix)

	renewed, err := workflow.Register(engine, name, workflow.Versions[string, string]{1: runs.run})
	if err != nil {
		t.Fatal(err)
	}

	launch(t, engine)

	_, err = renewed.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return runs.attempts.Load() == 1 })

	if !engine.Fence() {
		t.Fatal("got workflows that did not stop, want them to stop")
	}

	waitFor(t, func() bool { return runs.attempts.Load() == 2 })
	release()

	// A workflow started after the lease was renewed runs, too. The pending
	// workflows resume before new ones start, so it is started once the
	// engine is available again.
	other := uuid.NewString()
	releaseOther := hold(other)
	releaseOther()

	var run workflow.Run[string]

	waitFor(t, func() bool {
		run, err = renewed.Start(t.Context(), other, workflow.StartOptions{Queue: testQueue})

		return err == nil
	})

	waitForSucceeded(t, engine, renewed.Name(), run.ID())
}

// countOutcomes waits for the errors of n executions and counts those that
// succeeded and those that failed with ErrNotOwned.
func countOutcomes(t *testing.T, errs <-chan error, n int) (int, int) {
	t.Helper()

	var succeeded, notOwned int

	for range n {
		select {
		case err := <-errs:
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, workflow.ErrNotOwned):
				notOwned++
			default:
				t.Fatalf("got %v, want the stale execution to fail with %v", err, workflow.ErrNotOwned)
			}
		case <-time.After(waitTimeout):
			t.Fatal("timed out")
		}
	}

	return succeeded, notOwned
}
