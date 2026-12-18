package task_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

// fakePublisher records the IDs of published events.
type fakePublisher struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *fakePublisher) Publish(_ context.Context, events ...event.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.events = append(p.events, events...)

	return nil
}

// published returns the types and IDs of the published events as
// <type> <id>.
func (p *fakePublisher) published() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	published := make([]string, 0, len(p.events))
	for _, e := range p.events {
		published = append(published, e.Type()+" "+e.ID())
	}

	return published
}

// switchDriver plans like fakeDriver, but its error can be changed.
type switchDriver struct {
	mu  sync.Mutex
	err error
}

func (d *switchDriver) Plan(ctx context.Context, spec task.TaskSpec) (task.Change, error) {
	d.mu.Lock()
	err := d.err
	d.mu.Unlock()

	return fakeDriver{err: err}.Plan(ctx, spec)
}

func (d *switchDriver) fail(err error) {
	d.mu.Lock()
	d.err = err
	d.mu.Unlock()
}

func newPublishingService(t *testing.T, store task.Store, driver task.Driver) (*task.Service, *fakePublisher) {
	t.Helper()

	publisher := &fakePublisher{}

	return newService(t, store, driver, task.WithPublisher(publisher)), publisher
}

// createRunning creates a task whose pull request is open.
func createRunning(t *testing.T, service *task.Service) task.Task {
	t.Helper()

	created, err := service.Create(t.Context(), upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	return waitForTask(t, service, created.Metadata.Name, opened)
}

func TestNewEvent(t *testing.T) {
	t.Parallel()

	running := newRunningTask()

	tests := []struct {
		eventType, occurrence, wantID string
	}{
		{eventType: task.EventCreated, wantID: taskID + ":created"},
		{eventType: task.EventCompleted, wantID: taskID + ":completed"},
		{eventType: task.EventUpdated, occurrence: "rebased:def", wantID: taskID + ":updated:rebased:def"},
	}

	for _, testCase := range tests {
		evt, err := task.NewEvent(testCase.eventType, running, testCase.occurrence)
		if err != nil {
			t.Fatal(err)
		}

		if evt.ID() != testCase.wantID || evt.Source() != task.EventSource || evt.Subject() != taskID {
			t.Errorf("got event %s/%s about %s, want ID %s", evt.Source(), evt.ID(), evt.Subject(), testCase.wantID)
		}

		var data task.Task

		err = evt.DataAs(&data)
		if err != nil || data.Metadata.Name != taskID || data.Status.PullRequest.Number != 7 {
			t.Errorf("got data %+v, %v, want the task", data, err)
		}
	}
}

// pullRequestPayload returns a pull_request delivery of the test task's
// pull request.
func pullRequestPayload(t *testing.T, action, repository, state, mergedAt string, labels ...string) string {
	t.Helper()

	names := make([]map[string]string, 0, len(labels))
	for _, label := range labels {
		names = append(names, map[string]string{"name": label})
	}

	labelJSON, err := json.Marshal(names)
	if err != nil {
		t.Fatal(err)
	}

	return fmt.Sprintf(`{"action":%q,"repository":{"full_name":%q},"pull_request":{"number":7,"state":%q,
		"merged_at":%s,"body":"%s","labels":%s}}`, action, repository, state, mergedAt, quote(marker), labelJSON)
}

// pullRequestTest is a delivery and the event it must be converted into.
type pullRequestTest struct {
	name, payload, want string
}

func pullRequestTests(t *testing.T) []pullRequestTest {
	t.Helper()

	const repository = "nicklasfrahm-dev/platform"

	merged := `"2026-12-10T12:00:00Z"`

	return []pullRequestTest{
		{
			name:    "merged",
			payload: pullRequestPayload(t, "closed", repository, "closed", merged, task.Label),
			want:    task.EventCompleted + " " + taskID + ":completed",
		},
		{
			name:    "closed",
			payload: pullRequestPayload(t, "closed", repository, "closed", "null", task.Label),
			want:    task.EventFailed + " " + taskID + ":failed",
		},
		{
			name:    "canceled",
			payload: pullRequestPayload(t, "closed", repository, "closed", "null", task.Label, task.LabelCanceled),
			want:    task.EventCanceled + " " + taskID + ":canceled",
		},
		{
			name:    "reopened",
			payload: pullRequestPayload(t, "reopened", repository, "open", "null", task.Label),
			want:    task.EventUpdated + " " + taskID + ":updated:reopened:delivery-1",
		},
		{
			name:    "auto-merge enabled",
			payload: pullRequestPayload(t, "auto_merge_enabled", repository, "open", "null", task.Label),
			want:    task.EventUpdated + " " + taskID + ":updated:auto-merge:delivery-1",
		},
		{
			name:    "auto-merge disabled",
			payload: pullRequestPayload(t, "auto_merge_disabled", repository, "open", "null", task.Label),
			want:    task.EventUpdated + " " + taskID + ":updated:auto-merge:delivery-1",
		},
		{name: "opened", payload: pullRequestPayload(t, "opened", repository, "open", "null", task.Label)},
		{name: "without label", payload: pullRequestPayload(t, "closed", repository, "closed", "null")},
		{
			name:    "other repository",
			payload: pullRequestPayload(t, "closed", "someone/else", "closed", "null", task.Label),
		},
	}
}

func TestPullRequestConverter(t *testing.T) {
	t.Parallel()

	convert, err := task.PullRequestConverter(repositoryURL)
	if err != nil {
		t.Fatal(err)
	}

	for _, testCase := range pullRequestTests(t) {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			events, err := convert(t.Context(), webhook.Delivery{
				ID: "delivery-1", Event: "pull_request", Payload: []byte(testCase.payload),
			})
			if err != nil {
				t.Fatal(err)
			}

			got := ""
			if len(events) == 1 {
				got = events[0].Type() + " " + events[0].ID()
			}

			if len(events) > 1 || got != testCase.want {
				t.Fatalf("got events %v, want %q", events, testCase.want)
			}
		})
	}
}

func TestCreatePublishes(t *testing.T) {
	t.Parallel()

	service, publisher := newPublishingService(t, &fakeStore{}, fakeDriver{})
	created := createRunning(t, service)

	want := []string{task.EventCreated + " " + created.Metadata.Name + ":created"}
	if got := publisher.published(); !slices.Equal(got, want) {
		t.Fatalf("got events %v, want %v", got, want)
	}
}

func TestCreatePublishesFailure(t *testing.T) {
	t.Parallel()

	service, publisher := newPublishingService(t, &fakeStore{openErr: errBoom}, fakeDriver{})

	created, err := service.Create(t.Context(), upgradeSpec(target))
	if err != nil {
		t.Fatal(err)
	}

	waitForTask(t, service, created.Metadata.Name, failed)

	want := []string{task.EventFailed + " " + created.Metadata.Name + ":failed"}
	if got := publisher.published(); !slices.Equal(got, want) {
		t.Fatalf("got events %v, want %v", got, want)
	}
}

func TestRebase(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	service, publisher := newPublishingService(t, store, fakeDriver{})
	created := createRunning(t, service)

	err := service.Rebase(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if change, ok := store.rebased[created.Metadata.Name]; !ok || change.Base != baseCommit {
		t.Fatalf("got rebased changes %v, want the task rebased onto %s", store.rebased, baseCommit)
	}

	want := task.EventUpdated + " " + created.Metadata.Name + ":updated:rebased:" + baseCommit
	if got := publisher.published(); !slices.Contains(got, want) {
		t.Fatalf("got events %v, want %s", got, want)
	}
}

func TestRebaseCancelsSuperseded(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	driver := &switchDriver{}
	service, publisher := newPublishingService(t, store, driver)
	created := createRunning(t, service)

	// The base branch now contains the change, such as an upgrade made by
	// hand.
	driver.fail(fmt.Errorf("%w: up to date", task.ErrInvalid))

	err := service.Rebase(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := store.canceled[created.Metadata.Name]; !ok {
		t.Fatalf("got canceled tasks %v, want the task canceled", store.canceled)
	}

	want := task.EventCanceled + " " + created.Metadata.Name + ":canceled"
	if got := publisher.published(); !slices.Contains(got, want) {
		t.Fatalf("got events %v, want %s", got, want)
	}

	got, err := service.Get(t.Context(), created.Metadata.Name)
	if err != nil || got.Status.Phase != task.TaskPhaseCanceled {
		t.Fatalf("got task %+v, %v, want it canceled", got.Status, err)
	}
}

func TestRebaseSkipsDiverged(t *testing.T) {
	t.Parallel()

	store := &fakeStore{rebaseErr: fmt.Errorf("%w: fixed by hand", task.ErrDiverged)}
	service, publisher := newPublishingService(t, store, fakeDriver{})
	createRunning(t, service)

	err := service.Rebase(t.Context())
	if err != nil {
		t.Fatalf("got %v, want diverged tasks to be skipped", err)
	}

	if got := publisher.published(); len(got) != 1 {
		t.Fatalf("got events %v, want only the creation", got)
	}
}

func TestRebaseReportsFailures(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	driver := &switchDriver{}
	service, _ := newPublishingService(t, store, driver)
	createRunning(t, service)

	driver.fail(errBoom)

	err := service.Rebase(t.Context())
	if err == nil {
		t.Fatal("got no error, want the failure to plan, so that the rebase is retried")
	}
}

func TestSyncPublishesEndedTasks(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	service, publisher := newPublishingService(t, store, fakeDriver{})
	created := createRunning(t, service)

	// The pull request is merged without a webhook reporting it.
	store.mu.Lock()
	store.tasks[0].Status.Phase = task.TaskPhaseCompleted
	store.tasks[0].Status.UpdatedAt = time.Now().Add(time.Minute)
	store.mu.Unlock()

	err := service.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		task.EventCreated + " " + created.Metadata.Name + ":created",
		task.EventCompleted + " " + created.Metadata.Name + ":completed",
	}
	if got := publisher.published(); !slices.Equal(got, want) {
		t.Fatalf("got events %v, want %v", got, want)
	}
}
