package sql

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// LeasedWork lists the work items a process still holds at now
// (platform/store/sql.Store.LeasedWork).
func (s *Store) LeasedWork(ctx context.Context, now time.Time) ([]string, error) {
	return s.platform.LeasedWork(ctx, now) //nolint:wrapcheck // the platform store names the operation
}

// PrepareClone runs the clone hook of the platform and of each module that
// holds the original's peer trust or outbound effects, in the canonical
// module order (decision 0044, "Persistence"), in the transaction ctx
// carries: the platform drops the peer streams and the work items whose
// kind starts with one of dropWork, artifacts moves the archives and leaves
// federated repositories alone, access drops peer tokens, federation drops
// peer trust and disables replications, and workers disables the workers
// that run on their own. Notifications, retention and releases keep no
// such rows in their own tables; releases' jobs need its services and are
// prepared by the caller. It stops at the first error, which rolls the
// caller's transaction back.
func (s *Store) PrepareClone(ctx context.Context, c instance.Clone, dropWork []string, r *instance.CloneReport) error {
	for _, hook := range []func(context.Context, instance.Clone, *instance.CloneReport) error{
		func(ctx context.Context, c instance.Clone, r *instance.CloneReport) error {
			return s.platform.PrepareClone(ctx, c, dropWork, r)
		},
		s.artifacts.PrepareClone,
		s.access.PrepareClone,
		s.federation.PrepareClone,
		s.workers.PrepareClone,
	} {
		if err := hook(ctx, c, r); err != nil {
			return err
		}
	}
	return nil
}
