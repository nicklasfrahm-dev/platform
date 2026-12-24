package talosrelease

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// DefaultCheck is how often replicas look for a newer stable Talos release.
// Talos releases are cached for hours, so checking more often finds them no
// sooner.
const DefaultCheck = time.Hour

// StatusSource reports whether the patches are outdated, see Service.
type StatusSource interface {
	Organizations(ctx context.Context) ([]string, error)
	Status(ctx context.Context, organization string) (Status, error)
}

// TaskCreator creates the TalosRelease tasks, see task.Service.
type TaskCreator interface {
	CreateOnce(ctx context.Context, name string, spec task.TaskSpec) (task.Task, error)
}

// Scheduler creates the TalosRelease task of every organization whose
// patches a newer stable Talos release is out for, without anyone asking
// for it.
type Scheduler struct {
	patches StatusSource
	tasks   TaskCreator
	logger  *slog.Logger
}

// NewScheduler creates a scheduler that creates the upgrades of patches as
// tasks.
func NewScheduler(patches StatusSource, tasks TaskCreator, logger *slog.Logger) *Scheduler {
	return &Scheduler{patches: patches, tasks: tasks, logger: logger}
}

// Run creates the upgrades of the outdated patches every check until ctx is
// cancelled.
func (s *Scheduler) Run(ctx context.Context, check time.Duration) {
	ticker := time.NewTicker(check)
	defer ticker.Stop()

	for {
		s.Check(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Check creates the upgrade of the patches of every organization that a
// newer stable Talos release is out for. Every replica creates it under an
// ID derived from the organization and the release, so that only the first
// one creates it and it is created once per release, even if it failed or
// its pull request was closed. While the upgrade to an older release is in
// progress, the newer one waits for the next check, as the pull request of
// the older one is rebased onto the newer release anyway.
func (s *Scheduler) Check(ctx context.Context) {
	organizations, err := s.patches.Organizations(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to list patches", slog.Any("error", err))

		return
	}

	for _, organization := range organizations {
		status, err := s.patches.Status(ctx, organization)
		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to check patches", slog.String("organization", organization),
				slog.Any("error", err))

			continue
		}

		if !status.Outdated() {
			continue
		}

		_, err = s.tasks.CreateOnce(ctx, releaseTaskID(organization, status.LatestVersion), Spec(organization))

		switch {
		case err == nil, ctx.Err() != nil:
		case errors.Is(err, task.ErrConflict), errors.Is(err, task.ErrDisabled):
			s.logger.DebugContext(ctx, "Delayed upgrade of patches", slog.String("organization", organization),
				slog.String("version", status.LatestVersion), slog.Any("error", err))
		default:
			s.logger.ErrorContext(ctx, "Failed to create upgrade of patches", slog.String("organization", organization),
				slog.String("version", status.LatestVersion), slog.Any("error", err))
		}
	}
}

// releaseTaskID returns the ID of the upgrade of the patches of
// organization to version: a UUID v7 whose bits are derived from both, so
// that all replicas derive the same ID. Its timestamp carries no meaning, as
// tasks sort by when they were created.
func releaseTaskID(organization, version string) string {
	seed := sha256.Sum256([]byte("dev.nicklasfrahm.up/patch-upgrade/" + organization + "/" + version))

	var taskID uuid.UUID

	copy(taskID[:], seed[:])

	taskID[6] = 0x70 | taskID[6]&0x0f //nolint:mnd // The version 7.
	taskID[8] = 0x80 | taskID[8]&0x3f //nolint:mnd // The variant of RFC 9562.

	return taskID.String()
}
