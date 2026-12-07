package execute

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Activation keeps the sandbox's helpers running exactly while an enabled
// worker exists (RT-03): the pool starts with the first enabled worker and
// drains when the last is disabled or deleted.
type Activation struct {
	Store   port.Store
	Sandbox port.Sandbox
	Log     *slog.Logger

	mu sync.Mutex
	// known is whether active holds what SetActive was last told.
	known, active bool
}

// Sync counts the enabled workers and tells the sandbox when the count
// moved between zero and non-zero, or on the first call. The module calls
// it at start-up.
func (a *Activation) Sync(ctx context.Context) error {
	// The read is under the lock too, so two changes committed together
	// cannot apply their counts out of order.
	a.mu.Lock()
	defer a.mu.Unlock()
	// One row answers whether any is enabled; the count itself is not
	// needed.
	enabled, err := a.Store.Workers().List(ctx, port.WorkerFilter{EnabledOnly: true, Limit: 1})
	if err != nil {
		return fmt.Errorf("count enabled workers: %w", err)
	}
	active := len(enabled) > 0
	if a.known && a.active == active {
		return nil
	}
	a.known, a.active = true, active
	a.Sandbox.SetActive(active)
	return nil
}

// Observe is a definitions.Observer: it syncs after each committed change
// that can move the count, a create, a delete or a change of enabled.
func (a *Activation) Observe(ctx context.Context, before, after *model.Worker) {
	if before != nil && after != nil && before.Enabled == after.Enabled {
		return
	}
	if err := a.Sync(ctx); err != nil && a.Log != nil {
		a.Log.WarnContext(ctx, "worker sandbox activation not updated", "error", err)
	}
}
