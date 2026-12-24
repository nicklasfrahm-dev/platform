// Package task implements the task domain: changes to the platform repository
// that are proposed as pull requests, and changes that are executed on the
// platform directly, such as upgrades of the nodes of a cluster. Tasks open
// their pull request or execute their plan in a durable workflow and are
// listed from records in the database, which all replicas share. The pull
// requests of tasks remain the source of truth, which the records are
// reconciled with.
package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
	"github.com/nicklasfrahm-dev/platform/pkg/workflow"
)

const (
	// KindTask is the kind of task resources.
	KindTask = "Task"
	// KindTaskList is the kind of lists of tasks.
	KindTaskList = "TaskList"

	// retention is how long the workflows of tasks are reconciled with the
	// records, such as those that failed before opening their pull request.
	retention = 24 * time.Hour
	// reconcileInterval is how often a replica reconciles the records with
	// the pull requests on GitHub.
	reconcileInterval = time.Minute
)

var (
	// ErrNotFound is returned if a task does not exist.
	ErrNotFound = errors.New("task not found")
	// ErrDeleted is returned if a task was deleted. It wraps ErrNotFound.
	ErrDeleted = fmt.Errorf("%w: deleted", ErrNotFound)
	// ErrInvalid is returned if a task cannot be created as specified.
	ErrInvalid = errors.New("invalid task")
	// ErrConflict is returned if an equal task is already open or running.
	ErrConflict = errors.New("task already exists")
	// ErrDisabled is returned if tasks cannot be created without a GitHub App.
	ErrDisabled = errors.New("tasks require a GitHub App")
	// ErrDrift is wrapped by the error of executors that executed their plan
	// but skipped the steps they recorded as drifted, which fails the task
	// without failing the step that ran last.
	ErrDrift = errors.New("config drift")
)

// Change is a set of file changes a task proposes in a pull request.
type Change struct {
	// Title is the title of the pull request and the commit message.
	Title string
	// Description is the description of the pull request.
	Description string
	// Base is the commit the change is based on.
	Base string
	// Files maps the paths of regular files to their new content.
	Files map[string][]byte
	// AutoMerge enables auto-merge on the pull request, which squash merges
	// it once its required checks pass.
	AutoMerge bool
}

// Driver plans the change of a type of task, which changes all of its
// targets in a single pull request. Errors wrapping ErrInvalid mean that the
// task cannot change its targets, such as charts that are already up to date.
type Driver interface {
	Plan(ctx context.Context, spec TaskSpec) (Change, error)
}

// Drivers registers the driver of every supported task type.
type Drivers map[TaskType]Driver

// Executor plans and executes a type of task that changes the platform
// directly instead of proposing a pull request. The workflow of a task
// records the plan in a step, then executes it, so that a task that was
// interrupted, such as by a restart or on a host that the task drained,
// resumes with the same plan after its last completed step, also on another
// replica. Errors wrapping ErrInvalid mean that the task has nothing to do,
// such as nodes that already run a version.
type Executor interface {
	// Plan returns the plan of a task.
	Plan(ctx context.Context, spec TaskSpec) (Plan, error)
	// Execute executes the plan of a task in steps of ctx, which must be
	// idempotent, as they run again if they were interrupted. It reports
	// every step of the plan that it starts to progress, in order.
	Execute(ctx workflow.Context, spec TaskSpec, plan json.RawMessage, progress Progress) error
}

// Progress records the progress of an executed task through the steps of its
// plan.
type Progress interface {
	// Start records that the step of the plan at index starts, which
	// completes the step that runs before it. It runs as a step of ctx, so
	// it is called from the workflow, never from inside a step.
	Start(ctx workflow.Context, index int) error
	// Drift records that the step of the plan at index, which runs, could
	// not reach its target, so that a later task executes it. Like Start, it
	// runs as a step of ctx.
	Drift(ctx workflow.Context, index int) error
}

// Plan is the plan of an executed task.
type Plan struct {
	// Commit is the commit of the configuration that the task executes, if
	// any, which titles the task in place of a pull request.
	Commit *TaskCommit `json:"commit,omitempty"`
	// Upgrades are what the plan upgrades, if anything, which the task
	// shows.
	Upgrades []TaskUpgrade `json:"upgrades,omitempty"`
	// Steps are the steps that Execute executes the plan in, in order, which
	// the task shows as pending until Execute starts them.
	Steps []TaskStep `json:"steps,omitempty"`
	// Data is what Execute executes. It is recorded as JSON, so it must hold
	// no secrets.
	Data json.RawMessage `json:"data,omitempty"`
}

// Executors registers the executor of every task type that is executed.
type Executors map[TaskType]Executor

// Store persists tasks as pull requests. A workflow opens the pull request
// of a task in steps, which may run again if they were interrupted, so the
// steps are idempotent.
type Store interface {
	// List returns the tasks of all pull requests.
	List(ctx context.Context) ([]Task, error)
	// Get returns the task with the given ID or ErrNotFound.
	Get(ctx context.Context, id string) (Task, error)
	// Commit creates a commit with the change on top of its base and
	// returns its hash.
	Commit(ctx context.Context, change Change) (string, error)
	// Branch points the branch of a task at commit and creates it if it
	// does not exist.
	Branch(ctx context.Context, task Task, commit string) error
	// OpenPullRequest opens the pull request of a task's branch with the
	// change, or returns the pull request that is already open.
	OpenPullRequest(ctx context.Context, task Task, change Change) (PullRequest, error)
	// Label labels the pull request of a task with Label, which lists it.
	Label(ctx context.Context, pullRequest PullRequest) error
	// DeleteBranch deletes the branch of a task, if it exists.
	DeleteBranch(ctx context.Context, task Task) error
	// Rebase replaces the commit of a task's pull request with the change,
	// which is planned on top of the new head of the base branch. It
	// reports false if the pull request is already based on it and fails
	// with ErrDiverged if the branch holds commits the task did not make.
	Rebase(ctx context.Context, task Task, change Change) (bool, error)
	// Cancel closes the pull request of a task that the base branch
	// superseded, explaining why with reason.
	Cancel(ctx context.Context, task Task, reason string) error

	PullRequests
}

// PullRequests keep all open pull requests with auto-merge, not only those
// of tasks, up to date with the base branch, so that they can merge.
type PullRequests interface {
	// UpdatePullRequests brings the open pull requests with auto-merge up to
	// date with the base branch, by rebasing them onto it or else merging it
	// into them, and returns those that neither works for.
	UpdatePullRequests(ctx context.Context) ([]PullRequest, error)
	// UpdatePullRequest brings a single pull request with auto-merge up to
	// date like UpdatePullRequests and reports false if it is outdated.
	UpdatePullRequest(ctx context.Context, number int) (bool, error)
	// Outdated returns the open pull requests with auto-merge that
	// UpdatePullRequests could not bring up to date and still are not.
	Outdated(ctx context.Context) ([]PullRequest, error)
	// EnableAutoMerge enables auto-merge on the pull request of a task, so
	// that it squash merges once its required checks pass, or merges it if
	// they already passed.
	EnableAutoMerge(ctx context.Context, pullRequest PullRequest) error
}

// Option configures a service.
type Option func(*Service)

// WithExecutors executes the tasks of the types of executors.
func WithExecutors(executors Executors) Option {
	return func(s *Service) {
		s.executors = executors
	}
}

// WithPublisher publishes the events of tasks to publisher.
func WithPublisher(publisher eventbus.Publisher) Option {
	return func(s *Service) {
		s.publisher = publisher
	}
}

// Service creates and lists tasks.
type Service struct {
	store   Store
	records Records
	drivers Drivers
	// executors execute the tasks of their types instead of opening pull
	// requests.
	executors Executors
	engine    workflow.Engine
	workflow  workflow.Workflow[runInput, runOutput]
	// workflows are the names of all registered versions of the workflow,
	// which list the tasks.
	workflows []string
	logger    *slog.Logger
	now       func() time.Time
	publisher eventbus.Publisher
	// changes notifies subscribers whenever tasks may have changed.
	changes *pubsub.Broker[struct{}]

	// reconciledAt is when the records were last reconciled.
	mu           sync.Mutex
	reconciledAt time.Time
	// outdated are the open pull requests with auto-merge that could not be
	// brought up to date with the base branch.
	outdated []PullRequest
}

// NewService creates a service that opens the pull requests of tasks in
// store, in workflows run by engine, and lists the tasks from records. It
// registers the workflow with engine, so it must be created before the
// engine runs workflows. Without a store, no tasks can be created.
func NewService(
	store Store,
	records Records,
	drivers Drivers,
	engine workflow.Engine,
	logger *slog.Logger,
	opts ...Option,
) (*Service, error) {
	service := &Service{
		store:   store,
		records: records,
		drivers: drivers,
		engine:  engine,
		logger:  logger,
		now:     time.Now,
		changes: pubsub.NewBroker[struct{}](),
	}

	for _, opt := range opts {
		opt(service)
	}

	// New tasks start the latest version, while the tasks in flight finish
	// with the version they started, see workflow.Versions.
	run, err := workflow.Register(engine, workflowName, workflow.Versions[runInput, runOutput]{
		1: service.run,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to register task workflow: %w", err)
	}

	service.workflow = run
	service.workflows = run.Names()

	return service, nil
}

// Enabled reports whether tasks can be created.
func (s *Service) Enabled() bool {
	return s.store != nil
}

// Subscribe notifies the subscriber whenever tasks may have changed, such as
// when the pull request of a task was merged. The returned function cancels
// the subscription.
func (s *Service) Subscribe() (<-chan struct{}, func()) {
	return s.changes.Subscribe()
}

// Invalidate notifies the subscribers that tasks may have changed, such as
// when the configuration moved to a commit that merged a pull request.
func (s *Service) Invalidate() {
	s.changes.Publish(struct{}{})
}

// Observe records a task as an event reported it, such as one that another
// replica created or whose pull request was merged, and notifies the
// subscribers if it changed the records. A webhook reports only the pull
// request, so the task keeps what its record knows besides. Deleted tasks
// are not recorded, but notify the subscribers, as the event may report the
// deletion by another replica.
func (s *Service) Observe(ctx context.Context, task Task) error {
	before, err := s.records.Get(ctx, task.Metadata.Name)

	switch {
	case errors.Is(err, ErrDeleted):
		s.changes.Publish(struct{}{})

		return nil
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return fmt.Errorf("failed to read task %s: %w", task.Metadata.Name, err)
	default:
		task = withUntracked(withRecorded(task, before), before)
	}

	_, err = s.put(ctx, task)

	return err
}

// Sync reconciles the records with the pull requests on GitHub and the
// workflows of the tasks, at most once per reconcileInterval, so that
// changes that no event reported, such as without a webhook, show up, too.
// It publishes the tasks whose pull requests ended.
func (s *Service) Sync(ctx context.Context) error {
	if s.store == nil {
		return nil
	}

	s.mu.Lock()

	if s.now().Sub(s.reconciledAt) < reconcileInterval {
		s.mu.Unlock()

		return nil
	}

	s.reconciledAt = s.now()
	s.mu.Unlock()

	return s.reconcile(ctx)
}

// List returns the most recent tasks, newest first.
func (s *Service) List(ctx context.Context) (TaskList, error) {
	tasks, err := s.records.List(ctx, listLimit)
	if err != nil {
		return TaskList{}, fmt.Errorf("failed to list tasks: %w", err)
	}

	return TaskList{
		APIVersion: meta.APIVersion,
		Kind:       KindTaskList,
		Metadata:   meta.ListMeta{},
		Items:      tasks,
	}, nil
}

// Get returns the task with the given ID. A task without a record, such as
// one whose pull request has not been reconciled yet, is read from its pull
// request and recorded. Deleted tasks are not found.
func (s *Service) Get(ctx context.Context, name string) (Task, error) {
	task, err := s.records.Get(ctx, name)
	if !errors.Is(err, ErrNotFound) || errors.Is(err, ErrDeleted) || s.store == nil || !validID(name) {
		return task, err //nolint:wrapcheck // Records describe the error.
	}

	task, err = s.store.Get(ctx, name)
	if err != nil {
		return Task{}, fmt.Errorf("failed to get task %s: %w", name, err)
	}

	_, err = s.put(ctx, task)
	if err != nil {
		return Task{}, err
	}

	return task, nil
}

// Create queues the workflow that plans the change of a task and opens its
// pull request, and returns the open task right away. The workflow runs
// detached from ctx, continues its trace and resumes after a restart. Its
// progress shows in the status of the task. Only one task with the same
// spec runs at a time.
func (s *Service) Create(ctx context.Context, spec TaskSpec) (Task, error) {
	err := s.validate(ctx, spec)
	if err != nil {
		return Task{}, err
	}

	name, err := newID()
	if err != nil {
		return Task{}, err
	}

	return s.create(ctx, name, spec)
}

// CreateOnce creates the task called name like Create, unless it exists, and
// returns it. Name must be a UUID v7, so that replicas that create the same
// task at the same time, such as on a schedule, derive the same name, of
// which only the first workflow runs. A task that was deleted is not created
// again and returned empty.
func (s *Service) CreateOnce(ctx context.Context, name string, spec TaskSpec) (Task, error) {
	if !validID(name) {
		return Task{}, fmt.Errorf("%w: ID %q is not a UUID v7", ErrInvalid, name)
	}

	existing, err := s.records.Get(ctx, name)
	if err == nil || errors.Is(err, ErrDeleted) {
		return existing, nil
	}

	if !errors.Is(err, ErrNotFound) {
		return Task{}, fmt.Errorf("failed to get task %s: %w", name, err)
	}

	err = s.validate(ctx, spec)
	if err != nil {
		return Task{}, err
	}

	return s.create(ctx, name, spec)
}

// Retry creates a new task with the spec of the failed task called name,
// which plans its change again from the configuration that is served now
// instead of resuming the failed workflow. Executed tasks pick up where the
// failed one stopped, as their plan leaves out what is already done, such as
// nodes that run the version of Talos. Unlike Create, a retry is rejected
// while an equal task is open or running, also for executed tasks.
func (s *Service) Retry(ctx context.Context, name string) (Task, error) {
	if s.store == nil {
		return Task{}, ErrDisabled
	}

	failed, err := s.Get(ctx, name)
	if err != nil {
		return Task{}, err
	}

	if failed.Status.Phase != TaskPhaseFailed {
		return Task{}, fmt.Errorf("%w: task %s is %s, only failed tasks can be retried",
			ErrInvalid, name, failed.Status.Phase)
	}

	existing, err := s.List(ctx)
	if err != nil {
		return Task{}, err
	}

	if active, ok := Active(existing.Items, failed.Spec); ok {
		return Task{}, fmt.Errorf("%w: %s is %s", ErrConflict, active.Metadata.Name, active.Status.Phase)
	}

	created, err := s.Create(ctx, failed.Spec)
	if err != nil {
		return Task{}, err
	}

	s.logger.InfoContext(ctx, "Retried task",
		slog.String("id", created.Metadata.Name),
		slog.String("retried", name),
	)

	return created, nil
}

// Delete deletes the task called name once it ended, so that it is no longer
// listed. Its pull request and workflow are left as they are, but do not
// record the task again.
func (s *Service) Delete(ctx context.Context, name string) error {
	deleted, err := s.Get(ctx, name)
	if err != nil {
		return err
	}

	if !Ended(deleted.Status.Phase) {
		return fmt.Errorf("%w: task %s is %s, only tasks that ended can be deleted",
			ErrInvalid, name, deleted.Status.Phase)
	}

	err = s.records.Delete(ctx, name)
	if err != nil {
		return err //nolint:wrapcheck // Records describe the error.
	}

	s.changes.Publish(struct{}{})
	s.publish(ctx, EventDeleted, deleted, "")

	s.logger.InfoContext(ctx, "Deleted task", slog.String("id", name))

	return nil
}

// Ended reports whether a task in phase completed, failed or was canceled.
func Ended(phase TaskPhase) bool {
	_, ended := terminalEvent(phase)

	return ended
}

// Rebase plans the change of every running task again, on top of the
// configuration the service now serves, and rebases its pull request onto
// it. Tasks whose change the base branch already contains are canceled and
// their pull requests closed. Branches with commits that the task did not
// make are left alone. Afterwards, all open pull requests with auto-merge,
// including those, are brought up to date with the base branch, see
// Outdated. It returns the errors of all tasks and pull requests that could
// not be rebased, so that the caller can retry.
func (s *Service) Rebase(ctx context.Context) error {
	if s.store == nil {
		return nil
	}

	list, err := s.List(ctx)
	if err != nil {
		return err
	}

	var errs []error

	for _, task := range list.Items {
		pull := task.Status.PullRequest
		if task.Status.Phase != TaskPhaseRunning || pull == nil || pull.State != PullRequestStateOpen {
			continue
		}

		err := s.rebase(ctx, task)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to rebase task %s: %w", task.Metadata.Name, err))
		}
	}

	outdated, err := s.store.UpdatePullRequests(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to update pull requests: %w", err))
	} else {
		s.setOutdated(ctx, outdated)
	}

	return errors.Join(errs...)
}

// Outdated returns the open pull requests with auto-merge that are behind
// the base branch and could neither be rebased onto it nor have it merged
// into them, so that they wait to be updated by hand. Replicas list them
// when they reconcile the records.
func (s *Service) Outdated() []PullRequest {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.outdated)
}

// UpdatePullRequest brings a pull request that auto-merge was enabled on up
// to date with the base branch, like Rebase does with all of them, so that it
// does not wait for the next commit of the base branch. The pull request is
// listed as outdated if that did not work, and no longer otherwise.
func (s *Service) UpdatePullRequest(ctx context.Context, pull PullRequest) error {
	if s.store == nil {
		return nil
	}

	updated, err := s.store.UpdatePullRequest(ctx, pull.Number)
	if err != nil {
		return fmt.Errorf("failed to update pull request %s: %w", pull.Url, err)
	}

	s.updateOutdated(ctx, func(outdated []PullRequest) []PullRequest {
		outdated = slices.DeleteFunc(outdated, func(p PullRequest) bool { return p.Number == pull.Number })
		if !updated {
			outdated = append(outdated, pull)
		}

		return outdated
	})

	return nil
}

// setOutdated replaces the outdated pull requests and notifies the
// subscribers if they changed.
func (s *Service) setOutdated(ctx context.Context, outdated []PullRequest) {
	s.updateOutdated(ctx, func([]PullRequest) []PullRequest { return outdated })
}

// updateOutdated changes the outdated pull requests with update, which gets
// a copy of them, and notifies the subscribers if they changed.
func (s *Service) updateOutdated(ctx context.Context, update func([]PullRequest) []PullRequest) {
	s.mu.Lock()
	outdated := update(slices.Clone(s.outdated))
	changed := !slices.Equal(s.outdated, outdated)
	s.outdated = outdated
	s.mu.Unlock()

	if !changed {
		return
	}

	for _, pull := range outdated {
		s.logger.InfoContext(ctx, "Pull request with auto-merge is outdated",
			slog.String("pullRequest", pull.Url),
		)
	}

	s.changes.Publish(struct{}{})
}

// create starts the workflow of a valid task called name and records it as
// open.
func (s *Service) create(ctx context.Context, name string, spec TaskSpec) (Task, error) {
	now := s.now()

	created := newTask(name, spec, TaskStatus{Phase: TaskPhaseOpen, CreatedAt: now, UpdatedAt: now})

	_, err := s.workflow.Start(ctx, runInput{Spec: spec, CreatedAt: now}, s.startOptions(name, spec))
	if errors.Is(err, workflow.ErrDuplicate) {
		return Task{}, fmt.Errorf("%w: %s", ErrConflict, deduplicationID(spec))
	}

	if err != nil {
		return Task{}, fmt.Errorf("failed to start task: %w", err)
	}

	// The workflow may already have recorded a later phase, which the open
	// task does not replace.
	_, err = s.put(ctx, created)
	if err != nil {
		return Task{}, err
	}

	s.logger.InfoContext(ctx, "Queued task",
		slog.String("id", name),
		slog.String("type", string(spec.Type)),
		slog.String("application", spec.Application),
		slog.String("version", spec.Version),
		slog.String("targets", FormatTargets(spec.Targets)),
	)

	return created, nil
}

// validate checks that a task can be created as specified and that no task
// that overlaps it is in progress. The workflow checks again, as the records
// may not show a task that another replica created at the same time.
func (s *Service) validate(ctx context.Context, spec TaskSpec) error {
	if s.store == nil {
		return ErrDisabled
	}

	if !s.supports(spec.Type) {
		return fmt.Errorf("%w: unsupported type %q", ErrInvalid, spec.Type)
	}

	err := validateSpec(spec)
	if err != nil {
		return err
	}

	existing, err := s.List(ctx)
	if err != nil {
		return err
	}

	// An executed task conflicts only with an equal one that is still
	// queued, which executes the same configuration once it starts.
	conflicting := Active
	if s.executed(spec.Type) {
		conflicting = queued
	}

	if active, ok := conflicting(existing.Items, spec); ok {
		return fmt.Errorf("%w: %s", ErrConflict, active.Metadata.Name)
	}

	return nil
}

// startOptions returns how the workflow of the task called name is started:
// tasks that open pull requests are rejected while an equal one is queued or
// running, while executed tasks are queued after the running one, as they
// execute the configuration that is served when they start.
func (s *Service) startOptions(name string, spec TaskSpec) workflow.StartOptions {
	if s.executed(spec.Type) {
		return workflow.StartOptions{ID: name, Queue: executionQueue, PartitionKey: deduplicationID(spec)}
	}

	return workflow.StartOptions{ID: name, Queue: queueName, DeduplicationID: deduplicationID(spec)}
}

// executed reports whether tasks of a type are executed instead of opening a
// pull request.
func (s *Service) executed(taskType TaskType) bool {
	_, ok := s.executors[taskType]

	return ok
}

// queued returns the first open task that overlaps spec, if any, which has
// not started yet.
func queued(tasks []Task, spec TaskSpec) (Task, bool) {
	for _, task := range InProgress(tasks, spec) {
		if task.Status.Phase == TaskPhaseOpen {
			return task, true
		}
	}

	return Task{}, false
}

// supports reports whether tasks of a type can be created, as a driver
// plans their pull request or an executor executes them.
func (s *Service) supports(taskType TaskType) bool {
	_, driven := s.drivers[taskType]
	_, executed := s.executors[taskType]

	return driven || executed
}

// Active returns the first open or running task that overlaps spec, if any.
func Active(tasks []Task, spec TaskSpec) (Task, bool) {
	inProgress := InProgress(tasks, spec)
	if len(inProgress) == 0 {
		return Task{}, false
	}

	return inProgress[0], true
}

// InProgress returns the open and running tasks that overlap spec, in their
// order in tasks. See Overlaps.
func InProgress(tasks []Task, spec TaskSpec) []Task {
	var matching []Task

	for _, task := range tasks {
		if Overlaps(task.Spec, spec) && inProgress(task.Status.Phase) {
			matching = append(matching, task)
		}
	}

	return matching
}

// inProgress reports whether a task in phase is open or running.
func inProgress(phase TaskPhase) bool {
	return phase == TaskPhaseOpen || phase == TaskPhaseRunning
}

// put records a task and notifies the subscribers if it changed the records.
func (s *Service) put(ctx context.Context, task Task) (bool, error) {
	stored, err := s.records.Put(ctx, task)
	if err != nil {
		return false, err //nolint:wrapcheck // Records describe the error.
	}

	if stored {
		s.changes.Publish(struct{}{})
	}

	return stored, nil
}

// reconcile records the tasks of the pull requests on GitHub and of the
// workflows that started within the retention, unless their records were
// updated later. It publishes the changes of known records, which reports
// merged and closed pull requests if no webhook does.
func (s *Service) reconcile(ctx context.Context) error {
	current, previous, err := s.reconciled(ctx)
	if err != nil {
		return err
	}

	var errs []error

	for _, task := range current {
		before, known := previous[task.Metadata.Name]
		if known && sameStatus(before.Status, task.Status) {
			continue
		}

		if known {
			task = withUntracked(withRecorded(task, before), before)
		}

		stored, err := s.put(ctx, task)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if stored && known {
			s.publishReconciled(ctx, before, task)
		}
	}

	outdated, err := s.store.Outdated(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to list outdated pull requests: %w", err))
	} else {
		s.setOutdated(ctx, outdated)
	}

	return errors.Join(errs...)
}

// reconciled returns the tasks of the pull requests and of the workflows,
// and the records of the tasks by their ID. A workflow reports the pull
// request as it opened it, so the tasks whose pull requests are listed are
// left out of the workflows, which would otherwise undo what changed since,
// such as auto-merge enabled by hand.
func (s *Service) reconciled(ctx context.Context) ([]Task, map[string]Task, error) {
	listed, err := s.store.List(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list pull requests of tasks: %w", err)
	}

	running, err := s.workflowTasks(ctx)
	if err != nil {
		return nil, nil, err
	}

	running = slices.DeleteFunc(running, func(task Task) bool {
		return slices.ContainsFunc(listed, func(pull Task) bool { return pull.Metadata.Name == task.Metadata.Name })
	})

	recorded, err := s.records.List(ctx, listLimit+len(running))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list tasks: %w", err)
	}

	previous := make(map[string]Task, len(recorded))
	for _, task := range recorded {
		previous[task.Metadata.Name] = task
	}

	return append(listed, running...), previous, nil
}

// publishReconciled publishes how reconciling changed the record of a task,
// so that the other replicas show the change, too: the terminal event of a
// running task whose pull request ended, and an update otherwise.
func (s *Service) publishReconciled(ctx context.Context, before, task Task) {
	eventType, terminal := terminalEvent(task.Status.Phase)

	switch {
	case terminal && before.Status.Phase == TaskPhaseRunning && task.Status.PullRequest != nil:
		s.publish(ctx, eventType, task, "")
	case !terminal:
		s.publish(ctx, EventUpdated, task, "reconciled:"+task.Status.UpdatedAt.UTC().Format(time.RFC3339Nano))
	}
}

// sameStatus reports whether two statuses of a task show the same phase and
// pull request. Timestamps are ignored, as replicas and GitHub record them
// with different clocks.
func sameStatus(a, b TaskStatus) bool {
	if a.Phase != b.Phase || a.Message != b.Message || (a.PullRequest == nil) != (b.PullRequest == nil) {
		return false
	}

	return a.PullRequest == nil || *a.PullRequest == *b.PullRequest
}

// withUntracked dates task no earlier than its record before if they differ
// only in what GitHub does not update a pull request for: whether auto-merge
// is enabled and the state of its checks. A replica dates the record with its
// own clock, often later than GitHub dated the pull request, which would
// otherwise keep these changes from ever being recorded.
func withUntracked(task, before Task) Task {
	if task.Status.UpdatedAt.Before(before.Status.UpdatedAt) && sameStatus(tracked(task.Status), tracked(before.Status)) {
		task.Status.UpdatedAt = before.Status.UpdatedAt
	}

	return task
}

// tracked returns status without what GitHub does not update its pull
// request for.
func tracked(status TaskStatus) TaskStatus {
	if status.PullRequest != nil {
		pull := *status.PullRequest
		pull.AutoMerge, pull.Checks = false, ""
		status.PullRequest = &pull
	}

	return status
}

// publish publishes an event of a task on a best-effort basis: the records
// are reconciled with the pull requests of the tasks, so a lost event only
// delays the change until the next reconciliation.
func (s *Service) publish(ctx context.Context, eventType string, task Task, occurrence string) {
	if s.publisher == nil {
		return
	}

	e, err := NewEvent(eventType, task, occurrence)
	if err == nil {
		err = s.publisher.Publish(ctx, e)
	}

	if err != nil {
		s.logger.WarnContext(ctx, "Failed to publish task event",
			slog.String("id", task.Metadata.Name),
			slog.String("type", eventType),
			slog.Any("error", err),
		)
	}
}

// rebase rebases or cancels a single task.
func (s *Service) rebase(ctx context.Context, task Task) error {
	driver, ok := s.drivers[task.Spec.Type]
	if !ok {
		return nil
	}

	change, err := driver.Plan(ctx, task.Spec)
	if errors.Is(err, ErrInvalid) {
		return s.cancel(ctx, task, err)
	}

	if err != nil {
		return fmt.Errorf("failed to plan task: %w", err)
	}

	rebased, err := s.store.Rebase(ctx, task, change)
	if errors.Is(err, ErrDiverged) {
		s.logger.InfoContext(ctx, "Not rebasing task with foreign commits",
			slog.String("id", task.Metadata.Name),
			slog.Any("reason", err),
		)

		return nil
	}

	if err != nil {
		return fmt.Errorf("failed to rebase pull request: %w", err)
	}

	if !rebased {
		return nil
	}

	// The pull request is shared with the listed tasks.
	pull := *task.Status.PullRequest
	pull.Title = change.Title
	task.Status.PullRequest = &pull
	task.Status.UpdatedAt = s.now()

	_, err = s.put(ctx, task)
	if err != nil {
		return err
	}

	s.publish(ctx, EventUpdated, task, "rebased:"+change.Base)

	s.logger.InfoContext(ctx, "Rebased task",
		slog.String("id", task.Metadata.Name),
		slog.String("base", change.Base),
		slog.String("pullRequest", task.Status.PullRequest.Url),
	)

	return nil
}

// cancel closes the pull request of a task whose change the base branch
// already contains, as explained by cause.
func (s *Service) cancel(ctx context.Context, task Task, cause error) error {
	reason := "The base branch already contains this change, so up closed this pull request " +
		"and canceled its task:\n\n> " + cause.Error() + "\n"

	err := s.store.Cancel(ctx, task, reason)
	if err != nil {
		return fmt.Errorf("failed to cancel task: %w", err)
	}

	// The pull request is shared with the listed tasks.
	pull := *task.Status.PullRequest
	pull.State = PullRequestStateClosed
	task.Status.PullRequest = &pull
	task.Status.Phase = TaskPhaseCanceled
	task.Status.Message = canceledMessage
	task.Status.UpdatedAt = s.now()

	_, err = s.put(ctx, task)
	if err != nil {
		return err
	}

	s.publish(ctx, EventCanceled, task, "")

	s.logger.InfoContext(ctx, "Canceled superseded task",
		slog.String("id", task.Metadata.Name),
		slog.String("pullRequest", task.Status.PullRequest.Url),
		slog.Any("reason", cause),
	)

	return nil
}

// newTask creates a task resource.
func newTask(id string, spec TaskSpec, status TaskStatus) Task {
	return Task{
		APIVersion: meta.APIVersion,
		Kind:       KindTask,
		Metadata:   meta.ObjectMeta{Name: id},
		Spec:       spec,
		Status:     status,
	}
}

// newID returns a task ID: a UUID v7, which sorts by creation time.
func newID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("failed to generate task ID: %w", err)
	}

	return id.String(), nil
}

// validID reports whether id is a task ID: a UUID v7 in its canonical,
// lowercase form, so that every task has exactly one branch name.
func validID(id string) bool {
	parsed, err := uuid.Parse(id)

	return err == nil && parsed.Version() == 7 && parsed.String() == id
}
