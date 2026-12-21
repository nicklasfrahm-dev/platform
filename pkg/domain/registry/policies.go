package registry

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/google/uuid"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
)

const (
	// EventCleanupPolicySet is published when a cleanup policy was created
	// or updated. Its subject is the name of the policy.
	EventCleanupPolicySet = eventbus.TypePrefix + "cleanuppolicy.set.v1"
	// EventCleanupPolicyDeleted is published when a cleanup policy was
	// deleted. Its subject is the name of the policy.
	EventCleanupPolicyDeleted = eventbus.TypePrefix + "cleanuppolicy.deleted.v1"
	// EventCleanupStarted is published when a cleanup started to apply the
	// cleanup policies, which then show their runs in progress. Its data is
	// a CleanupSummary.
	EventCleanupStarted = eventbus.TypePrefix + "cleanup.started.v1"
	// EventCleanupCompleted is published when the cleanup policies were
	// applied. Its data is a CleanupSummary.
	EventCleanupCompleted = eventbus.TypePrefix + "cleanup.completed.v1"
	// PolicyEventSource is the source of all cleanup events.
	PolicyEventSource = "/api/v1/cleanup-policies"
)

// PolicyEventTypes are the types of the events that change what the cleanup
// policies show.
//
//nolint:gochecknoglobals // A fixed list, like the constants it holds.
var PolicyEventTypes = []string{
	EventCleanupPolicySet, EventCleanupPolicyDeleted, EventCleanupStarted, EventCleanupCompleted,
}

// PolicyEventData describes a change of a cleanup policy.
type PolicyEventData struct {
	Name string `json:"name"`
	// Actor is the subject of the user who changed the policy.
	Actor string `json:"actor,omitempty"`
}

// CleanupSummary describes a cleanup.
type CleanupSummary struct {
	StartedAt time.Time `json:"startedAt"`
	// Deleted is the number of tagged versions that were deleted.
	Deleted int `json:"deleted"`
}

// PolicyService manages cleanup policies.
type PolicyService interface {
	List(ctx context.Context) (CleanupPolicyList, error)
	Get(ctx context.Context, name string) (CleanupPolicy, error)
	Set(ctx context.Context, name string, spec CleanupPolicySpec) (CleanupPolicy, error)
	Delete(ctx context.Context, name string) error
	// Runs returns the last runs of a policy, newest first.
	Runs(ctx context.Context, name string) (CleanupRunList, error)
	// AllRuns returns the last runs of all policies, newest first.
	AllRuns(ctx context.Context) (CleanupRunList, error)
	// Runnable reports whether runs can be scheduled.
	Runnable() bool
	// ScheduleRun schedules a run of a policy.
	ScheduleRun(ctx context.Context, name string) error
	// Subscribe notifies the subscriber whenever policies may have changed.
	Subscribe() (<-chan struct{}, func())
}

// PolicyOption configures Policies.
type PolicyOption func(*Policies)

// WithPolicyPublisher publishes the changes of policies to publisher, so that
// all replicas notice them.
func WithPolicyPublisher(publisher eventbus.Publisher) PolicyOption {
	return func(p *Policies) {
		p.publisher = publisher
	}
}

// RunScheduler schedules runs of policies, such as a Cleanup.
type RunScheduler interface {
	Schedule(ctx context.Context, name string) error
}

// WithCleanup lets runs of policies be scheduled with scheduler. Without it,
// there are no artifacts to clean up, such as without a GitHub App.
func WithCleanup(scheduler RunScheduler) PolicyOption {
	return func(p *Policies) {
		p.scheduler = scheduler
	}
}

// Policies manages the cleanup policies in a store.
type Policies struct {
	store     PolicyStore
	logger    *slog.Logger
	publisher eventbus.Publisher
	scheduler RunScheduler
	now       func() time.Time
	changes   *pubsub.Broker[struct{}]
}

var _ PolicyService = (*Policies)(nil)

// NewPolicies creates a service for the policies in store.
func NewPolicies(store PolicyStore, logger *slog.Logger, opts ...PolicyOption) *Policies {
	policies := &Policies{
		store:   store,
		logger:  logger,
		now:     time.Now,
		changes: pubsub.NewBroker[struct{}](),
	}

	for _, opt := range opts {
		opt(policies)
	}

	return policies
}

// List returns all policies in the order they are evaluated.
func (p *Policies) List(ctx context.Context) (CleanupPolicyList, error) {
	policies, err := p.store.ListPolicies(ctx)
	if err != nil {
		return CleanupPolicyList{}, err //nolint:wrapcheck // The store adds the context.
	}

	SortPolicies(policies)

	return CleanupPolicyList{
		APIVersion: meta.APIVersion,
		Kind:       KindCleanupPolicyList,
		Metadata:   meta.List(""),
		Items:      policies,
	}, nil
}

// Get returns a policy.
func (p *Policies) Get(ctx context.Context, name string) (CleanupPolicy, error) {
	return p.store.GetPolicy(ctx, name) //nolint:wrapcheck // The store adds the context.
}

// Set creates or updates a policy.
func (p *Policies) Set(ctx context.Context, name string, spec CleanupPolicySpec) (CleanupPolicy, error) {
	err := ValidatePolicy(name, spec)
	if err != nil {
		return CleanupPolicy{}, err
	}

	policy, err := p.store.SetPolicy(ctx, name, spec)
	if err != nil {
		return CleanupPolicy{}, err //nolint:wrapcheck // The store adds the context.
	}

	p.audit(ctx, "Set cleanup policy", name)
	p.changed(ctx, EventCleanupPolicySet, name, name+"@"+policy.Status.UpdatedAt.Format(time.RFC3339Nano))

	return policy, nil
}

// Delete deletes a policy.
func (p *Policies) Delete(ctx context.Context, name string) error {
	err := p.store.DeletePolicy(ctx, name)
	if err != nil {
		return err //nolint:wrapcheck // The store adds the context.
	}

	p.audit(ctx, "Deleted cleanup policy", name)
	p.changed(ctx, EventCleanupPolicyDeleted, name, uuid.NewString())

	return nil
}

// AllRuns returns the last runs of all policies, newest first.
func (p *Policies) AllRuns(ctx context.Context) (CleanupRunList, error) {
	runs, err := p.store.ListAllRuns(ctx)
	if err != nil {
		return CleanupRunList{}, err //nolint:wrapcheck // The store adds the context.
	}

	return newRunList(runs), nil
}

// newRunList returns runs as a list resource.
func newRunList(runs []CleanupRun) CleanupRunList {
	if runs == nil {
		runs = []CleanupRun{}
	}

	return CleanupRunList{
		APIVersion: meta.APIVersion,
		Kind:       KindCleanupRunList,
		Metadata:   meta.List(""),
		Items:      runs,
	}
}

// Runs returns the last runs of a policy, newest first, or
// ErrPolicyNotFound.
func (p *Policies) Runs(ctx context.Context, name string) (CleanupRunList, error) {
	_, err := p.store.GetPolicy(ctx, name)
	if err != nil {
		return CleanupRunList{}, err //nolint:wrapcheck // The store adds the context.
	}

	runs, err := p.store.ListRuns(ctx, name)
	if err != nil {
		return CleanupRunList{}, err //nolint:wrapcheck // The store adds the context.
	}

	return newRunList(runs), nil
}

// Runnable reports whether runs can be scheduled.
func (p *Policies) Runnable() bool {
	return p.scheduler != nil
}

// ScheduleRun schedules a run of a policy, which one replica applies as soon
// as no other cleanup runs.
func (p *Policies) ScheduleRun(ctx context.Context, name string) error {
	_, err := p.store.GetPolicy(ctx, name)
	if err != nil {
		return err //nolint:wrapcheck // The store adds the context.
	}

	if !p.Runnable() {
		return ErrNotConfigured
	}

	err = p.scheduler.Schedule(ctx, name)
	if err != nil {
		return fmt.Errorf("failed to schedule run of cleanup policy %s: %w", name, err)
	}

	p.audit(ctx, "Scheduled run of cleanup policy", name)

	return nil
}

// Subscribe notifies the subscriber whenever policies may have changed.
func (p *Policies) Subscribe() (<-chan struct{}, func()) {
	return p.changes.Subscribe()
}

// Invalidate notifies the subscribers that policies may have changed, such
// as when another replica changed one or applied them.
func (p *Policies) Invalidate() {
	p.changes.Publish(struct{}{})
}

// audit logs who changed a policy.
func (p *Policies) audit(ctx context.Context, msg, name string) {
	attrs := []any{slog.String("policy", name)}

	if user, ok := auth.FromContext(ctx); ok {
		attrs = append(attrs, slog.String("subject", user.Subject), slog.String("email", user.Email))
	}

	p.logger.InfoContext(ctx, msg, attrs...)
}

// changed notifies the subscribers of this replica and publishes the change
// to the other replicas on a best-effort basis: the change was already
// stored, so a failed event only delays the pages of other replicas.
func (p *Policies) changed(ctx context.Context, eventType, name, eventID string) {
	p.Invalidate()

	if p.publisher == nil {
		return
	}

	data := PolicyEventData{Name: name}
	if user, ok := auth.FromContext(ctx); ok {
		data.Actor = user.Subject
	}

	evt, err := eventbus.New(eventType, PolicyEventSource, eventID, name, p.now(), data)
	if err == nil {
		err = p.publisher.Publish(ctx, evt)
	}

	if err != nil {
		p.logger.WarnContext(ctx, "Failed to publish change of cleanup policy",
			slog.String("policy", name), slog.Any("error", err))
	}
}

// newCleanupEvent creates the event of eventType of a cleanup, identified by
// when it started.
func newCleanupEvent(eventType string, summary CleanupSummary, occurredAt time.Time) (event.Event, error) {
	id := "cleanup@" + summary.StartedAt.UTC().Format(time.RFC3339Nano)
	if eventType == EventCleanupStarted {
		id += "/started"
	}

	evt, err := eventbus.New(eventType, PolicyEventSource, id, "", occurredAt, summary)
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create cleanup event: %w", err)
	}

	return evt, nil
}
