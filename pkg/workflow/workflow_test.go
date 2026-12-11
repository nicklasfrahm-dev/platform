package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// waitTimeout bounds how long the tests wait for a workflow.
	waitTimeout = 30 * time.Second
	// testQueue is the queue the tests start workflows on.
	testQueue = "test"
)

var errBoom = errors.New("boom")

type greeting struct {
	Name string `json:"name"`
}

type reply struct {
	Text  string `json:"text"`
	Steps int    `json:"steps"`
}

// greet is a workflow with two steps that fails for the name "fail".
func greet(ctx workflow.Context, input greeting) (reply, error) {
	text, err := workflow.Step(ctx, "greet", func(context.Context) (string, error) {
		if input.Name == "fail" {
			return "", errBoom
		}

		return "hello " + input.Name, nil
	})
	if err != nil {
		return reply{}, fmt.Errorf("failed to greet: %w", err)
	}

	shout, err := workflow.Step(ctx, "shout", func(context.Context) (string, error) {
		return strings.ToUpper(text), nil
	})
	if err != nil {
		return reply{}, fmt.Errorf("failed to shout: %w", err)
	}

	return reply{Text: shout, Steps: 2}, nil
}

// gates holds the workflows of block until they are released, by input.
var gates sync.Map //nolint:gochecknoglobals // Steps of all engines wait here.

// hold makes the workflows of block with the key wait until the returned
// function is called.
func hold(key string) func() {
	gate := make(chan struct{})
	gates.Store(key, gate)

	return func() { close(gate) }
}

// block is a workflow whose step waits until its key is released.
func block(ctx workflow.Context, key string) (string, error) {
	released, err := workflow.Step(ctx, "wait", func(ctx context.Context) (string, error) {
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
		return "", fmt.Errorf("failed to block: %w", err)
	}

	return released, nil
}

// fixture is an engine with greet and block registered.
type fixture struct {
	engine  workflow.Engine
	greeter workflow.Workflow[greeting, reply]
	blocker workflow.Workflow[string, string]
}

// register registers greet and block with engine under names with suffix,
// as the engines of a database share their workflows.
func register(t *testing.T, engine workflow.Engine, suffix string) fixture {
	t.Helper()

	greeter, err := workflow.Register(engine, "greet"+suffix, greet)
	if err != nil {
		t.Fatal(err)
	}

	blocker, err := workflow.Register(engine, "block"+suffix, block)
	if err != nil {
		t.Fatal(err)
	}

	return fixture{engine: engine, greeter: greeter, blocker: blocker}
}

// engineTest runs a test against an engine.
type engineTest func(t *testing.T, fix fixture)

func engineTests() map[string]engineTest {
	return map[string]engineTest{
		"result":           testResult,
		"failure":          testFailure,
		"deduplication":    testDeduplication,
		"existing ID":      testExistingID,
		"list":             testList,
		"cancelled result": testCancelledResult,
	}
}

func testResult(t *testing.T, fix fixture) {
	t.Helper()

	greeter := fix.greeter

	run, err := greeter.Start(t.Context(), greeting{Name: "up"}, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	got, err := run.Result(waitContext(t))
	if err != nil || got != (reply{Text: "HELLO UP", Steps: 2}) {
		t.Fatalf("got %+v, %v, want the shouted greeting", got, err)
	}
}

func testFailure(t *testing.T, fix fixture) {
	t.Helper()

	engine, greeter := fix.engine, fix.greeter

	run, err := greeter.Start(t.Context(), greeting{Name: "fail"}, workflow.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}

	_, err = run.Result(waitContext(t))
	if err == nil || !strings.Contains(err.Error(), errBoom.Error()) {
		t.Fatalf("got %v, want the workflow to fail with %v", err, errBoom)
	}

	status := find(t, engine, greeter.Name(), run.ID())
	if status.State != workflow.StateFailed || !strings.Contains(status.Error, errBoom.Error()) {
		t.Fatalf("got %+v, want the workflow failed with %v", status, errBoom)
	}
}

func testDeduplication(t *testing.T, fix fixture) {
	t.Helper()

	key := uuid.NewString()
	release := hold(key)
	opts := workflow.StartOptions{Queue: testQueue, DeduplicationID: key}

	first, err := fix.blocker.Start(t.Context(), key, opts)
	if err != nil {
		t.Fatal(err)
	}

	_, err = fix.blocker.Start(t.Context(), key, opts)
	if !errors.Is(err, workflow.ErrDuplicate) {
		t.Fatalf("got %v while an equal workflow runs, want %v", err, workflow.ErrDuplicate)
	}

	release()

	_, err = first.Result(waitContext(t))
	if err != nil {
		t.Fatal(err)
	}

	again, err := fix.blocker.Start(t.Context(), key, opts)
	if err != nil {
		t.Fatalf("got %v, want the deduplication ID to be free once the workflow ended", err)
	}

	_, err = again.Result(waitContext(t))
	if err != nil {
		t.Fatal(err)
	}
}

func testExistingID(t *testing.T, fix fixture) {
	t.Helper()

	greeter := fix.greeter

	workflowID := uuid.NewString()

	first, err := greeter.Start(t.Context(), greeting{Name: "first"}, workflow.StartOptions{ID: workflowID})
	if err != nil {
		t.Fatal(err)
	}

	_, err = first.Result(waitContext(t))
	if err != nil {
		t.Fatal(err)
	}

	again, err := greeter.Start(t.Context(), greeting{Name: "again"}, workflow.StartOptions{ID: workflowID})
	if err != nil {
		t.Fatal(err)
	}

	got, err := again.Result(waitContext(t))
	if err != nil || got.Text != "HELLO FIRST" {
		t.Fatalf("got %+v, %v, want the result of the existing workflow", got, err)
	}
}

func testList(t *testing.T, fix fixture) {
	t.Helper()

	engine, greeter := fix.engine, fix.greeter

	before := time.Now().Add(-time.Second)

	run, err := greeter.Start(t.Context(), greeting{Name: "listed"}, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	_, err = run.Result(waitContext(t))
	if err != nil {
		t.Fatal(err)
	}

	status := find(t, engine, greeter.Name(), run.ID())
	checkListed(t, status, before)

	later, err := engine.List(t.Context(), workflow.Filter{Name: greeter.Name(), CreatedAfter: time.Now().Add(time.Hour)})
	if err != nil || len(later) != 0 {
		t.Fatalf("got %d workflows, %v, want none created in an hour", len(later), err)
	}
}

// checkListed checks the listed status of the workflow of testList.
func checkListed(t *testing.T, status workflow.Status, before time.Time) {
	t.Helper()

	input, err := workflow.Decode[greeting](status.Input)
	if err != nil || input.Name != "listed" {
		t.Fatalf("got input %s, %v, want the greeting", status.Input, err)
	}

	output, err := workflow.Decode[reply](status.Output)
	if err != nil || output.Text != "HELLO LISTED" || status.State != workflow.StateSucceeded {
		t.Fatalf("got %+v with output %s, %v, want the succeeded workflow", status, status.Output, err)
	}

	if status.CreatedAt.Before(before) {
		t.Fatalf("got creation at %s, want after %s", status.CreatedAt, before)
	}
}

func testCancelledResult(t *testing.T, fix fixture) {
	t.Helper()

	greeter := fix.greeter

	run, err := greeter.Start(t.Context(), greeting{Name: "impatient"}, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = run.Result(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want %v", err, context.Canceled)
	}

	_, err = run.Result(waitContext(t))
	if err != nil {
		t.Fatalf("got %v, want the workflow to keep running", err)
	}
}

func TestMemory(t *testing.T) {
	t.Parallel()

	for name, test := range engineTests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			test(t, register(t, workflow.NewMemory(), ""))
		})
	}
}

func TestMemoryRegisterTwice(t *testing.T) {
	t.Parallel()

	engine := workflow.NewMemory()

	_, err := workflow.Register(engine, "greet", greet)
	if err != nil {
		t.Fatal(err)
	}

	_, err = workflow.Register(engine, "greet", greet)
	if err == nil {
		t.Fatal("got no error, want registering a name twice to fail")
	}
}

func TestStepCounts(t *testing.T) {
	t.Parallel()

	engine := workflow.NewMemory()

	var runs atomic.Int32

	counter, err := workflow.Register(engine, "count", func(ctx workflow.Context, _ struct{}) (int, error) {
		return workflow.Step(ctx, "count", func(context.Context) (int, error) {
			return int(runs.Add(1)), nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	run, err := counter.Start(t.Context(), struct{}{}, workflow.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}

	got, err := run.Result(waitContext(t))
	if err != nil || got != 1 {
		t.Fatalf("got %d, %v, want the output of the step", got, err)
	}
}

// waitContext bounds waiting for a workflow.
func waitContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), waitTimeout)
	t.Cleanup(cancel)

	return ctx
}

// find returns the listed status of a workflow.
func find(t *testing.T, engine workflow.Engine, name, workflowID string) workflow.Status {
	t.Helper()

	statuses, err := engine.List(t.Context(), workflow.Filter{Name: name})
	if err != nil {
		t.Fatal(err)
	}

	for _, status := range statuses {
		if status.ID == workflowID {
			return status
		}
	}

	t.Fatalf("got %d workflows without %s", len(statuses), workflowID)

	return workflow.Status{}
}
