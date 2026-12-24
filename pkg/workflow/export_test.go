package workflow

import (
	"fmt"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
)

// StaleExecutors exposes staleExecutors to tests.
func StaleExecutors(pending []dbos.WorkflowStatus, live []string, self string) []string {
	return staleExecutors(pending, live, self)
}

// CanRecover reports whether ctx recovers the workflows of other executors,
// which the engine relies on to take over the workflows of stale executors.
func CanRecover(ctx dbos.Context) bool {
	_, ok := ctx.(recoverer)

	return ok
}

// StopLease stops renewing the lease of the engine, but not its workflows,
// like a process that hung.
func (d *DBOS) StopLease() {
	d.mu.Lock()
	renewing := d.renewing
	d.mu.Unlock()

	renewing.stop()
}

// Crash stops the workflows of the engine like a crashed process: its lease
// is neither renewed nor released, so that other executors take over its
// workflows once it expired.
func (d *DBOS) Crash(timeout time.Duration) error {
	d.mu.Lock()
	dbosCtx, renewing, reaping := d.ctx, d.renewing, d.reaping
	d.mu.Unlock()

	reaping.stop()
	renewing.stop()

	err := dbos.Shutdown(dbosCtx, timeout)
	if err != nil {
		return fmt.Errorf("failed to crash workflow engine: %w", err)
	}

	return nil
}

// Fence stops the workflows of the engine like a lost lease and reports
// whether they stopped.
func (d *DBOS) Fence() bool {
	return d.fence(ErrFenced)
}

// Relaunch launches the workflows of the engine again like a renewed lease.
func (d *DBOS) Relaunch() error {
	return d.relaunch()
}
