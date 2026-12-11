// Package task implements the task domain: changes to the platform repository
// that are proposed as pull requests. Every task is backed by its pull
// request, so tasks are shared by all replicas and survive restarts. Only
// tasks that have not opened their pull request yet, or whose change the
// store does not list yet, live in memory.
package task

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
)

const (
	// KindTask is the kind of task resources.
	KindTask = "Task"
	// KindTaskList is the kind of lists of tasks.
	KindTaskList = "TaskList"

	// runTimeout bounds planning a task and opening its pull request.
	runTimeout = 2 * time.Minute
	// listTTL is how long the stored tasks are cached.
	listTTL = 30 * time.Second
	// retention is how long tasks without a pull request are kept in memory.
	retention = 24 * time.Hour
	// eventTTL is how long a task as an event reported it is shown instead
	// of the store listing it differently. The GitHub API lists changes a
	// moment later, while later changes that no event reports, such as an
	// edited title, show up once it expired.
	eventTTL = 2 * time.Minute
)

var (
	// ErrNotFound is returned if a task does not exist.
	ErrNotFound = errors.New("task not found")
	// ErrInvalid is returned if a task cannot be created as specified.
	ErrInvalid = errors.New("invalid task")
	// ErrConflict is returned if an equal task is already open or running.
	ErrConflict = errors.New("task already exists")
	// ErrDisabled is returned if tasks cannot be created without a GitHub App.
	ErrDisabled = errors.New("tasks require a GitHub App")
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
}

// Driver plans the change of a type of task. Errors wrapping ErrInvalid
// mean that the target cannot be changed, such as a chart that is already up
// to date.
type Driver interface {
	Plan(ctx context.Context, target string) (Change, error)
}

// Drivers registers the driver of every supported task type.
type Drivers map[TaskType]Driver

// Store persists tasks as pull requests.
type Store interface {
	// List returns the tasks of all pull requests.
	List(ctx context.Context) ([]Task, error)
	// Get returns the task with the given ID or ErrNotFound.
	Get(ctx context.Context, id string) (Task, error)
	// Open opens the pull request of a task with the change.
	Open(ctx context.Context, task Task, change Change) (PullRequest, error)
	// Rebase replaces the commit of a task's pull request with the change,
	// which is planned on top of the new head of the base branch. It
	// reports false if the pull request is already based on it and fails
	// with ErrDiverged if the branch holds commits the task did not make.
	Rebase(ctx context.Context, task Task, change Change) (bool, error)
	// Cancel closes the pull request of a task that the base branch
	// superseded, explaining why with reason.
	Cancel(ctx context.Context, task Task, reason string) error
}

// Option configures a service.
type Option func(*Service)

// WithPublisher publishes the events of tasks to publisher.
func WithPublisher(publisher eventbus.Publisher) Option {
	return func(s *Service) {
		s.publisher = publisher
	}
}

// Service creates and lists tasks.
type Service struct {
	store     Store
	drivers   Drivers
	logger    *slog.Logger
	now       func() time.Time
	publisher eventbus.Publisher
	// changes notifies subscribers whenever tasks may have changed.
	changes *pubsub.Broker[struct{}]

	// local holds tasks until the store lists them as they are: those
	// created by this replica and those reported by events.
	mu    sync.Mutex
	local map[string]localTask

	cacheMu  sync.Mutex
	cached   []Task
	cachedAt time.Time
}

// NewService creates a service that persists tasks in store. Without a store,
// no tasks can be created.
func NewService(store Store, drivers Drivers, logger *slog.Logger, opts ...Option) *Service {
	service := &Service{
		store:   store,
		drivers: drivers,
		logger:  logger,
		now:     time.Now,
		changes: pubsub.NewBroker[struct{}](),
		local:   make(map[string]localTask),
	}

	for _, opt := range opts {
		opt(service)
	}

	return service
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

// Invalidate makes the next list read the store and notifies the
// subscribers. It is called when an event reports that a task changed.
func (s *Service) Invalidate() {
	s.cacheMu.Lock()
	s.cachedAt = time.Time{}
	s.cacheMu.Unlock()

	s.changes.Publish(struct{}{})
}

// Observe records a task as an event reported it, such as one that another
// replica created, and notifies the subscribers. The store may not list the
// change right away, so the reported task is shown until the store lists it
// as reported, or for eventTTL.
func (s *Service) Observe(task Task) {
	s.track(task)
	s.Invalidate()
}

// Sync reads the store once the cached tasks expired. It publishes the tasks
// that ended and notifies the subscribers if the tasks changed, so that
// changes that no event reported, such as without a webhook, show up, too.
func (s *Service) Sync(ctx context.Context) error {
	_, err := s.List(ctx)

	return err
}

// List returns all tasks, newest first.
func (s *Service) List(ctx context.Context) (TaskList, error) {
	stored, err := s.stored(ctx)
	if err != nil {
		return TaskList{}, err
	}

	return TaskList{
		APIVersion: meta.APIVersion,
		Kind:       KindTaskList,
		Metadata:   meta.ListMeta{},
		Items:      s.merge(stored),
	}, nil
}

// Get returns the task with the given ID.
func (s *Service) Get(ctx context.Context, name string) (Task, error) {
	list, err := s.List(ctx)
	if err != nil {
		return Task{}, err
	}

	for _, task := range list.Items {
		if task.Metadata.Name == name {
			return task, nil
		}
	}

	if s.store == nil || !validID(name) {
		return Task{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	// The task may have been created by another replica since the stored
	// tasks were cached.
	task, err := s.store.Get(ctx, name)
	if err != nil {
		return Task{}, fmt.Errorf("failed to get task %s: %w", name, err)
	}

	return task, nil
}

// Create plans the change of a task and opens its pull request. It returns
// once the pull request has been opened. The work is detached from ctx, so
// that a cancelled request does not leave a half-opened pull request behind.
func (s *Service) Create(ctx context.Context, spec TaskSpec) (Task, error) {
	driver, err := s.driver(ctx, spec)
	if err != nil {
		return Task{}, err
	}

	name, err := newID()
	if err != nil {
		return Task{}, err
	}

	now := s.now()
	task := newTask(name, spec, TaskStatus{Phase: TaskPhaseOpen, CreatedAt: now, UpdatedAt: now})

	err = s.start(task)
	if err != nil {
		return Task{}, err
	}

	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runTimeout)
	defer cancel()

	change, err := driver.Plan(runCtx, spec.Target)
	if errors.Is(err, ErrInvalid) {
		s.forget(name)

		return Task{}, fmt.Errorf("failed to plan task: %w", err)
	}

	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to plan task: %w", err))
	}

	task = s.update(task, TaskPhaseRunning, nil)

	pullRequest, err := s.store.Open(runCtx, task, change)
	if err != nil {
		return s.fail(ctx, task, fmt.Errorf("failed to open pull request: %w", err))
	}

	task = s.update(task, TaskPhaseRunning, &pullRequest)
	s.Invalidate()
	s.publish(runCtx, EventCreated, task, "")

	s.logger.InfoContext(ctx, "Created task",
		slog.String("id", name),
		slog.String("type", string(spec.Type)),
		slog.String("target", spec.Target),
		slog.String("pullRequest", pullRequest.Url),
	)

	return task, nil
}

// Rebase plans the change of every running task again, on top of the
// configuration the service now serves, and rebases its pull request onto
// it. Tasks whose change the base branch already contains are canceled and
// their pull requests closed. Branches with commits that the task did not
// make are left alone. It returns the errors of all tasks that could not be
// rebased, so that the caller can retry.
func (s *Service) Rebase(ctx context.Context) error {
	if s.store == nil {
		return nil
	}

	s.Invalidate()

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

	return errors.Join(errs...)
}

// driver returns the driver of a task that can be created as specified.
//
//nolint:ireturn // Drivers are pluggable.
func (s *Service) driver(ctx context.Context, spec TaskSpec) (Driver, error) {
	if s.store == nil {
		return nil, ErrDisabled
	}

	driver, ok := s.drivers[spec.Type]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported type %q", ErrInvalid, spec.Type)
	}

	if spec.Target == "" {
		return nil, fmt.Errorf("%w: missing target", ErrInvalid)
	}

	existing, err := s.List(ctx)
	if err != nil {
		return nil, err
	}

	if active, ok := Active(existing.Items, spec); ok {
		return nil, fmt.Errorf("%w: %s", ErrConflict, active.Metadata.Name)
	}

	return driver, nil
}

// Active returns the first open or running task with the given spec, if any.
func Active(tasks []Task, spec TaskSpec) (Task, bool) {
	inProgress := InProgress(tasks, spec)
	if len(inProgress) == 0 {
		return Task{}, false
	}

	return inProgress[0], true
}

// InProgress returns the open and running tasks with the given spec, in
// their order in tasks.
func InProgress(tasks []Task, spec TaskSpec) []Task {
	var inProgress []Task

	for _, task := range tasks {
		phase := task.Status.Phase
		if task.Spec == spec && (phase == TaskPhaseOpen || phase == TaskPhaseRunning) {
			inProgress = append(inProgress, task)
		}
	}

	return inProgress
}

// start tracks a new task unless an equal task is already in progress on
// this replica, which the stored tasks may not show yet.
func (s *Service) start(task Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	local := make([]Task, 0, len(s.local))
	for _, t := range s.local {
		local = append(local, t.task)
	}

	if active, ok := Active(local, task.Spec); ok {
		return fmt.Errorf("%w: %s", ErrConflict, active.Metadata.Name)
	}

	s.local[task.Metadata.Name] = localTask{task: task, recordedAt: s.now()}

	return nil
}

// update sets the phase and pull request of a tracked task.
func (s *Service) update(task Task, phase TaskPhase, pullRequest *PullRequest) Task {
	task.Status.Phase = phase
	task.Status.UpdatedAt = s.now()

	if pullRequest != nil {
		task.Status.PullRequest = pullRequest
	}

	s.track(task)
	s.changes.Publish(struct{}{})

	return task
}

// localTask is a task that the store may not list as it is yet.
type localTask struct {
	task Task
	// recordedAt is when the task was recorded.
	recordedAt time.Time
}

// track records a task until the store lists it as it is.
func (s *Service) track(task Task) {
	s.mu.Lock()
	s.local[task.Metadata.Name] = localTask{task: task, recordedAt: s.now()}
	s.mu.Unlock()
}

// fail marks a tracked task as failed and returns err.
func (s *Service) fail(ctx context.Context, task Task, err error) (Task, error) {
	task.Status.Message = err.Error()
	task = s.update(task, TaskPhaseFailed, nil)
	s.publish(context.WithoutCancel(ctx), EventFailed, task, "")

	s.logger.WarnContext(ctx, "Failed to run task",
		slog.String("id", task.Metadata.Name),
		slog.Any("error", err),
	)

	return task, err
}

func (s *Service) forget(id string) {
	s.mu.Lock()
	delete(s.local, id)
	s.mu.Unlock()
}

// merge combines the stored and the local tasks, newest first. A local task
// replaces the stored one until the store lists it as it is, such as shortly
// after its pull request was opened, rebased, merged or reopened, or for
// eventTTL. Tasks that the store does not list are kept for their retention.
// The subscribers are notified if an expired local task differed from the
// stored one, which is shown from now on.
func (s *Service) merge(stored []Task) []Task {
	s.mu.Lock()
	defer s.mu.Unlock()

	items := slices.Clone(stored)
	index := make(map[string]int, len(stored))

	for i, task := range stored {
		index[task.Metadata.Name] = i
	}

	for name, local := range s.local {
		position, listed := index[name]

		switch {
		case listed && sameStatus(items[position].Status, local.task.Status):
			delete(s.local, name)
		case listed && s.now().Sub(local.recordedAt) > eventTTL:
			delete(s.local, name)
			s.changes.Publish(struct{}{})
		case listed:
			items[position] = local.task
		case s.now().Sub(local.task.Status.UpdatedAt) > retention:
			delete(s.local, name)
		default:
			items = append(items, local.task)
		}
	}

	slices.SortFunc(items, func(a, b Task) int {
		return cmp.Or(b.Status.CreatedAt.Compare(a.Status.CreatedAt), cmp.Compare(a.Metadata.Name, b.Metadata.Name))
	})

	return items
}

// sameStatus reports whether two statuses of a task show the same phase and
// pull request. Timestamps are ignored, as replicas and GitHub record them
// with different clocks.
func sameStatus(a, b TaskStatus) bool {
	if a.Phase != b.Phase || (a.PullRequest == nil) != (b.PullRequest == nil) {
		return false
	}

	return a.PullRequest == nil || *a.PullRequest == *b.PullRequest
}

// stored returns the tasks of the store, cached for listTTL. Tasks that
// ended since the previous list are published, which reports merged and
// closed pull requests if no webhook does, and the subscribers are notified
// if the tasks changed.
func (s *Service) stored(ctx context.Context) ([]Task, error) {
	if s.store == nil {
		return nil, nil
	}

	s.cacheMu.Lock()

	if !s.cachedAt.IsZero() && s.now().Sub(s.cachedAt) < listTTL {
		defer s.cacheMu.Unlock()

		return s.cached, nil
	}

	tasks, err := s.store.List(ctx)
	if err != nil {
		s.cacheMu.Unlock()

		return nil, fmt.Errorf("failed to list tasks: %w", err)
	}

	previous := s.cached
	s.cached, s.cachedAt = tasks, s.now()
	s.cacheMu.Unlock()

	s.publishEnded(ctx, previous, tasks)

	if !reflect.DeepEqual(previous, tasks) {
		s.changes.Publish(struct{}{})
	}

	return tasks, nil
}

// publishEnded publishes the terminal event of every task that was running
// in previous and ended in current. Without a previous list, nothing is
// known to have changed.
func (s *Service) publishEnded(ctx context.Context, previous, current []Task) {
	if previous == nil || s.publisher == nil {
		return
	}

	running := make(map[string]bool, len(previous))
	for _, task := range previous {
		running[task.Metadata.Name] = task.Status.Phase == TaskPhaseRunning
	}

	for _, task := range current {
		eventType, terminal := terminalEvent(task.Status.Phase)
		if terminal && running[task.Metadata.Name] {
			s.publish(ctx, eventType, task, "")
		}
	}
}

// publish publishes an event of a task on a best-effort basis: tasks are
// backed by their pull requests, so a lost event only delays other replicas
// noticing the change until their cache expires.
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

	change, err := driver.Plan(ctx, task.Spec.Target)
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

	// The pull request is shared with the cached tasks.
	pull := *task.Status.PullRequest
	pull.Title = change.Title
	task.Status.PullRequest = &pull
	task.Status.UpdatedAt = s.now()
	s.Invalidate()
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

	// The pull request is shared with the cached tasks.
	pull := *task.Status.PullRequest
	pull.State = PullRequestStateClosed
	task.Status.PullRequest = &pull
	task.Status.Phase = TaskPhaseCanceled
	task.Status.Message = canceledMessage
	task.Status.UpdatedAt = s.now()
	s.Invalidate()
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
