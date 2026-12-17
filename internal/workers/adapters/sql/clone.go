package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
)

// PrepareClone is the workers module's clone hook, in the transaction ctx
// carries: every enabled SCHEDULED_EVENT and AFTER_* worker is switched off
// and named in the report. Those run on their own, from a cron or after a
// committed change, and would call the systems the original calls; a
// BEFORE_* or GENERIC_EVENT worker runs only when a client asks this
// instance for something, so it stays as it is. The next start's schedule
// reconcile switches a disabled worker's schedule off
// (schedule.Scheduler.Reconcile).
func (s *Store) PrepareClone(ctx context.Context, _ instance.Clone, r *instance.CloneReport) error {
	type row struct{ key, action string }
	var off []row
	err := s.Rows(ctx, "clone: list enabled workers",
		"SELECT key, action FROM workers WHERE enabled ORDER BY key", nil,
		func(rs *sql.Rows) error {
			var w row
			if err := rs.Scan(&w.key, &w.action); err != nil {
				return err //nolint:wrapcheck // Rows names the operation
			}
			if name, _ := catalogue.Canonical(w.action); name == "SCHEDULED_EVENT" || strings.HasPrefix(name, "AFTER_") {
				off = append(off, w)
			}
			return nil
		})
	if err != nil {
		return err //nolint:wrapcheck // Rows names the operation
	}
	for _, w := range off {
		if _, err := s.Exec(ctx, "clone: disable worker", "UPDATE workers SET enabled = FALSE WHERE key = ?", w.key); err != nil {
			return err //nolint:wrapcheck // Exec names the operation
		}
		r.Name(instance.CloneDisabled, fmt.Sprintf("worker %s (%s)", w.key, w.action))
	}
	return nil
}
