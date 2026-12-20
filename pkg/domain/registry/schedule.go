package registry

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// ErrCleanupQueued is returned if a run cannot be scheduled while another
// cleanup is queued.
var ErrCleanupQueued = errors.New("another cleanup is queued")

// TaskCreator creates the RegistryCleanup tasks, see task.Service.
type TaskCreator interface {
	Create(ctx context.Context, spec task.TaskSpec) (task.Task, error)
	CreateOnce(ctx context.Context, name string, spec task.TaskSpec) (task.Task, error)
}

// CleanupScheduler creates the RegistryCleanup tasks that apply the cleanup
// policies: one of every interval, which applies all policies, and one for
// every run of a policy that is scheduled.
type CleanupScheduler struct {
	tasks  TaskCreator
	logger *slog.Logger
	now    func() time.Time
}

var _ RunScheduler = (*CleanupScheduler)(nil)

// NewCleanupScheduler creates a scheduler that creates the cleanups as tasks.
func NewCleanupScheduler(tasks TaskCreator, logger *slog.Logger) *CleanupScheduler {
	return &CleanupScheduler{tasks: tasks, logger: logger, now: time.Now}
}

// Run creates the cleanup of every interval until ctx is cancelled. Every
// replica creates it every check, under an ID derived from the interval, so
// that only the first one creates it, even if replicas restart. A cleanup
// that is still queued delays the one of the interval until the next check.
func (s *CleanupScheduler) Run(ctx context.Context, interval, check time.Duration) {
	ticker := time.NewTicker(check)
	defer ticker.Stop()

	for {
		slot := s.now().UTC().Truncate(interval)

		_, err := s.tasks.CreateOnce(ctx, intervalTaskID(slot), CleanupSpec())

		switch {
		case err == nil, ctx.Err() != nil:
		case errors.Is(err, task.ErrConflict):
			s.logger.DebugContext(ctx, "Delayed cleanup behind a queued one", slog.Any("error", err))
		default:
			s.logger.ErrorContext(ctx, "Failed to create cleanup", slog.Any("error", err))
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Schedule implements RunScheduler. It creates a cleanup that applies the
// policy called name, which is rejected with ErrCleanupQueued while another
// cleanup is queued.
func (s *CleanupScheduler) Schedule(ctx context.Context, name string) error {
	_, err := s.tasks.Create(ctx, CleanupSpec(name))
	if errors.Is(err, task.ErrConflict) {
		return fmt.Errorf("%w, try again once it started", ErrCleanupQueued)
	}

	if err != nil {
		return fmt.Errorf("failed to schedule cleanup: %w", err)
	}

	return nil
}

// CleanupSpec returns the spec of a RegistryCleanup task that applies the
// policies called names, or all policies without names.
func CleanupSpec(names ...string) task.TaskSpec {
	spec := task.TaskSpec{Type: task.RegistryCleanup, Application: CleanupApplication}

	for _, name := range names {
		spec.Targets = append(spec.Targets, task.TaskTarget{Service: name})
	}

	return spec
}

// intervalTaskID returns the ID of the cleanup of the interval that starts at
// slot: a UUID v7 whose timestamp is the start of the interval and whose
// other bits are fixed, so that all replicas derive the same ID and the
// cleanups sort by their interval among other tasks.
func intervalTaskID(slot time.Time) string {
	seed := sha256.Sum256([]byte("dev.nicklasfrahm.up/registry-cleanup"))

	var taskID uuid.UUID

	// The timestamp takes the first 48 bits, which are the last 6 bytes of
	// the milliseconds in big endian.
	binary.BigEndian.PutUint64(taskID[:8], uint64(slot.UnixMilli())<<16) //nolint:mnd // 48 bits.
	copy(taskID[6:], seed[:10])

	taskID[6] = 0x70 | taskID[6]&0x0f //nolint:mnd // The version 7.
	taskID[8] = 0x80 | taskID[8]&0x3f //nolint:mnd // The variant of RFC 9562.

	return taskID.String()
}
