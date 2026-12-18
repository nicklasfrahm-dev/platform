package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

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

// traceOf is a workflow whose step returns the ID of the trace its context
// belongs to, which the requests and events of a step continue.
func traceOf(ctx workflow.Context, _ struct{}) (string, error) {
	traceID, err := workflow.Step(ctx, "trace", func(ctx context.Context) (string, error) {
		return trace.SpanContextFromContext(ctx).TraceID().String(), nil
	})
	if err != nil {
		return "", fmt.Errorf("failed to read trace: %w", err)
	}

	return traceID, nil
}

// patchedPath is a workflow that reports whether it took the new path of a
// patch.
func patchedPath(ctx workflow.Context, _ struct{}) (bool, error) {
	patched, err := ctx.Patched("new-path")
	if err != nil {
		return false, fmt.Errorf("failed to check patch: %w", err)
	}

	return patched, nil
}

// fixture is an engine with greet, block, traceOf and patchedPath
// registered, which record their spans.
type fixture struct {
	engine   workflow.Engine
	greeter  workflow.Workflow[greeting, reply]
	blocker  workflow.Workflow[string, string]
	tracer   workflow.Workflow[struct{}, string]
	patcher  workflow.Workflow[struct{}, bool]
	provider *sdktrace.TracerProvider
	recorder *tracetest.SpanRecorder
}

// register registers greet and block with engine under names with suffix,
// as the engines of a database share their workflows.
func register(t *testing.T, engine workflow.Engine, suffix string) fixture {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	tracing := []workflow.Option{
		workflow.WithTracerProvider(provider),
		workflow.WithPropagator(propagation.TraceContext{}),
	}

	greeter, err := workflow.Register(engine, "greet"+suffix, workflow.Versions[greeting, reply]{1: greet}, tracing...)
	if err != nil {
		t.Fatal(err)
	}

	blocker, err := workflow.Register(engine, "block"+suffix, workflow.Versions[string, string]{1: block}, tracing...)
	if err != nil {
		t.Fatal(err)
	}

	tracer, err := workflow.Register(engine, "trace"+suffix, workflow.Versions[struct{}, string]{1: traceOf}, tracing...)
	if err != nil {
		t.Fatal(err)
	}

	patcher, err := workflow.Register(engine, "patch"+suffix,
		workflow.Versions[struct{}, bool]{1: patchedPath}, tracing...)
	if err != nil {
		t.Fatal(err)
	}

	return fixture{
		engine:   engine,
		greeter:  greeter,
		blocker:  blocker,
		tracer:   tracer,
		patcher:  patcher,
		provider: provider,
		recorder: recorder,
	}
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
		"traced":           testTraced,
		"traced steps":     testTracedSteps,
		"untraced":         testUntraced,
		"patched":          testPatched,
		"partition":        testPartition,
	}
}

// partitionQueue is the queue of testPartition, which runs one workflow per
// partition key at a time.
const partitionQueue = "test-partitioned"

// testPartition checks that a workflow waits for the workflow started before
// it with the same partition key, while other partitions run alongside.
func testPartition(t *testing.T, fix fixture) {
	t.Helper()

	partition := uuid.NewString()
	first, second, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	releaseFirst, releaseSecond, releaseOther := hold(first), hold(second), hold(other)

	runs := make(map[string]workflow.Run[string], 3)

	// The second workflow of the partition is started after the first.
	for _, start := range [][2]string{{first, partition}, {second, partition}, {other, uuid.NewString()}} {
		run, err := fix.blocker.Start(t.Context(), start[0],
			workflow.StartOptions{Queue: partitionQueue, PartitionKey: start[1]})
		if err != nil {
			t.Fatal(err)
		}

		runs[start[0]] = run
	}

	releaseSecond()
	releaseOther()

	_, err := runs[other].Result(waitContext(t))
	if err != nil {
		t.Fatalf("got %v, want another partition to run alongside", err)
	}

	waiting, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	_, err = runs[second].Result(waiting)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want the second workflow of the partition to wait for the first", err)
	}

	releaseFirst()

	for _, key := range []string{first, second} {
		_, err := runs[key].Result(waitContext(t))
		if err != nil {
			t.Fatal(err)
		}
	}

	_, err = fix.blocker.Start(t.Context(), first, workflow.StartOptions{PartitionKey: partition})
	if !errors.Is(err, workflow.ErrInvalidOptions) {
		t.Fatalf("got %v for a partition key without queue, want %v", err, workflow.ErrInvalidOptions)
	}
}

func testTraced(t *testing.T, fix fixture) {
	t.Helper()

	ctx, request := fix.provider.Tracer("test").Start(t.Context(), "request")

	run, err := fix.greeter.Start(ctx, greeting{Name: "traced"}, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	request.End()

	_, err = run.Result(waitContext(t))
	if err != nil {
		t.Fatal(err)
	}

	spans := spansByName(fix.recorder, request.SpanContext().TraceID())
	name := fix.greeter.Name()
	start, running := spans["start workflow "+name], spans["workflow "+name]

	if start == nil || start.Parent().SpanID() != request.SpanContext().SpanID() {
		t.Fatalf("got spans %v, want the start of the workflow in the request", keys(spans))
	}

	if running == nil || running.Parent().SpanID() != start.SpanContext().SpanID() {
		t.Fatalf("got spans %v, want the workflow to continue the trace of its start", keys(spans))
	}

	for _, step := range []string{"step greet", "step shout"} {
		if spans[step] == nil || spans[step].Parent().SpanID() != running.SpanContext().SpanID() {
			t.Fatalf("got spans %v, want %s in the workflow", keys(spans), step)
		}
	}
}

func testTracedSteps(t *testing.T, fix fixture) {
	t.Helper()

	ctx, request := fix.provider.Tracer("test").Start(t.Context(), "request")
	defer request.End()

	run, err := fix.tracer.Start(ctx, struct{}{}, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	got, err := run.Result(waitContext(t))
	if want := request.SpanContext().TraceID().String(); err != nil || got != want {
		t.Fatalf("got trace %s, %v in the step, want %s", got, err, want)
	}
}

func testPatched(t *testing.T, fix fixture) {
	t.Helper()

	run, err := fix.patcher.Start(t.Context(), struct{}{}, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	patched, err := run.Result(waitContext(t))
	if err != nil || !patched {
		t.Fatalf("got %v, %v, want a new workflow to take the new path", patched, err)
	}
}

func testUntraced(t *testing.T, fix fixture) {
	t.Helper()

	run, err := fix.greeter.Start(t.Context(), greeting{Name: "untraced"}, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	_, err = run.Result(waitContext(t))
	if err != nil {
		t.Fatal(err)
	}

	for _, span := range fix.recorder.Ended() {
		for _, attr := range span.Attributes() {
			if attr.Value.AsString() == run.ID() {
				t.Fatalf("got span %s of the workflow, want none outside of a trace", span.Name())
			}
		}
	}
}

// spansByName returns the ended spans of a trace by their name.
func spansByName(recorder *tracetest.SpanRecorder, traceID trace.TraceID) map[string]sdktrace.ReadOnlySpan {
	spans := make(map[string]sdktrace.ReadOnlySpan)

	for _, span := range recorder.Ended() {
		if span.SpanContext().TraceID() == traceID {
			spans[span.Name()] = span
		}
	}

	return spans
}

func keys(spans map[string]sdktrace.ReadOnlySpan) []string {
	names := make([]string, 0, len(spans))
	for name := range spans {
		names = append(names, name)
	}

	return names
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

	later, err := engine.List(t.Context(), workflow.Filter{
		Names:        []string{greeter.Name()},
		CreatedAfter: time.Now().Add(time.Hour),
	})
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

	// The workflow waits until the result was cancelled, as the result of a
	// workflow that already ended is returned.
	key := uuid.NewString()
	release := hold(key)

	run, err := fix.blocker.Start(t.Context(), key, workflow.StartOptions{Queue: testQueue})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = run.Result(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want %v", err, context.Canceled)
	}

	release()

	got, err := run.Result(waitContext(t))
	if err != nil || got != key {
		t.Fatalf("got %q, %v, want the workflow to keep running", got, err)
	}

	_, err = run.Result(ctx)
	if err != nil {
		t.Fatalf("got %v, want the result of the ended workflow despite the cancelled context", err)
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

// greetV1 is the first version of greet, which only greets.
func greetV1(ctx workflow.Context, input greeting) (reply, error) {
	text, err := workflow.Step(ctx, "greet", func(context.Context) (string, error) {
		return "hello " + input.Name, nil
	})
	if err != nil {
		return reply{}, fmt.Errorf("failed to greet: %w", err)
	}

	return reply{Text: text, Steps: 1}, nil
}

func TestVersions(t *testing.T) {
	t.Parallel()

	engine := workflow.NewMemory()

	greeter, err := workflow.Register(engine, "greet", workflow.Versions[greeting, reply]{1: greetV1, 2: greet})
	if err != nil {
		t.Fatal(err)
	}

	if greeter.Name() != "greet/v2" || !slices.Equal(greeter.Names(), []string{"greet/v1", "greet/v2"}) {
		t.Fatalf("got %s of %v, want greet/v2 of greet/v1 and greet/v2", greeter.Name(), greeter.Names())
	}

	run, err := greeter.Start(t.Context(), greeting{Name: "new"}, workflow.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}

	got, err := run.Result(waitContext(t))
	if err != nil || got.Steps != 2 {
		t.Fatalf("got %+v, %v, want the latest version to run", got, err)
	}

	statuses, err := engine.List(t.Context(), workflow.Filter{Names: greeter.Names()})
	if err != nil || len(statuses) != 1 || statuses[0].Name != greeter.Name() {
		t.Fatalf("got %+v, %v, want the workflow of the latest version", statuses, err)
	}
}

func TestRegisterWithoutVersions(t *testing.T) {
	t.Parallel()

	for _, versions := range []workflow.Versions[greeting, reply]{{}, {0: greet}} {
		_, err := workflow.Register(workflow.NewMemory(), "greet", versions)
		if !errors.Is(err, workflow.ErrInvalidVersion) {
			t.Fatalf("got %v for versions %v, want %v", err, versions, workflow.ErrInvalidVersion)
		}
	}
}

func TestMemoryRegisterTwice(t *testing.T) {
	t.Parallel()

	engine := workflow.NewMemory()

	_, err := workflow.Register(engine, "greet", workflow.Versions[greeting, reply]{1: greet})
	if err != nil {
		t.Fatal(err)
	}

	_, err = workflow.Register(engine, "greet", workflow.Versions[greeting, reply]{1: greet})
	if err == nil {
		t.Fatal("got no error, want registering a name twice to fail")
	}
}

func TestStepCounts(t *testing.T) {
	t.Parallel()

	engine := workflow.NewMemory()

	var runs atomic.Int32

	counter, err := workflow.Register(engine, "count", workflow.Versions[struct{}, int]{
		1: func(ctx workflow.Context, _ struct{}) (int, error) {
			return workflow.Step(ctx, "count", func(context.Context) (int, error) {
				return int(runs.Add(1)), nil
			})
		},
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

	statuses, err := engine.List(t.Context(), workflow.Filter{Names: []string{name}})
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
