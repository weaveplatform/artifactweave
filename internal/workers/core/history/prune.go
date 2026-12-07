package history

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// PruneKind is the periodic work item that prunes the execution history.
// The string is persisted in the work queue, so it never changes: an item
// queued under an old kind would never run again.
const PruneKind = "workers.prune-history"

// PruneInterval is how often each node prunes: 7.x's trimIntervalMillis,
// 60000 [D].
const PruneInterval = time.Minute

// DefaultBatch bounds the rows one prune transaction removes.
const DefaultBatch = 500

// Pruner removes the execution history workers.history_max_age and
// workers.history_max_entries no longer keep.
type Pruner struct {
	Store port.Store
	// MaxAge is how long an entry is kept; MaxEntries how many each worker
	// keeps, the newest.
	MaxAge     time.Duration
	MaxEntries int
	// Batch bounds the rows one transaction removes; DefaultBatch when
	// zero.
	Batch int
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

// Prune removes the entries older than MaxAge, oldest first, in batches of
// Batch rows, each its own transaction, then trims each worker to its
// MaxEntries newest, each worker in a transaction of its own. It returns
// how many entries went.
func (p *Pruner) Prune(ctx context.Context) (int64, error) {
	now, batch := time.Now, p.Batch
	if p.Now != nil {
		now = p.Now
	}
	if batch <= 0 {
		batch = DefaultBatch
	}
	ws := p.Store.Workers()
	before := now().Add(-p.MaxAge)
	var total int64
	for {
		n, err := ws.PruneExecutions(ctx, before, batch)
		total += n
		if err != nil {
			return total, fmt.Errorf("prune worker executions: %w", err)
		}
		if n < int64(batch) {
			break
		}
	}
	workers, err := ws.List(ctx, port.WorkerFilter{})
	if err != nil {
		return total, fmt.Errorf("list workers to trim: %w", err)
	}
	for _, w := range workers {
		n, err := ws.TrimExecutions(ctx, w.Key, p.MaxEntries)
		total += n
		if err != nil {
			return total, fmt.Errorf("trim worker %s executions: %w", w.Key, err)
		}
	}
	return total, nil
}
