package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// WorkQueue returns the persistent work queue (decision 0033).
func (s *Store) WorkQueue() work.WorkQueue { return workQueue{s} }

// workQueue keeps the work_items table (decision 0033).
type workQueue struct{ s *Store }

const workCols = "kind, key, payload, state, attempts, generation, not_before, leased_by, " +
	"lease_until, dirty_since, last_error, enqueued_at, updated_at"

func scanWork(r interface{ Scan(...any) error }) (work.WorkItem, error) {
	var (
		it                           work.WorkItem
		payload                      sql.NullString
		state                        string
		notBefore, enqueued, updated int64
		leaseUntil, dirtySince       sql.NullInt64
	)
	err := r.Scan(&it.Kind, &it.Key, &payload, &state, &it.Attempts, &it.Generation, &notBefore,
		&it.LeasedBy, &leaseUntil, &dirtySince, &it.LastError, &enqueued, &updated)
	if payload.Valid {
		it.Payload = []byte(payload.String)
	}
	it.State = work.WorkState(state)
	it.NotBefore, it.Enqueued, it.Updated = dialect.FromMicros(
		sql.NullInt64{Int64: notBefore, Valid: true},
	),
		dialect.FromMicros(
			sql.NullInt64{Int64: enqueued, Valid: true},
		),
		dialect.FromMicros(
			sql.NullInt64{Int64: updated, Valid: true},
		)
	it.LeaseUntil, it.DirtySince = dialect.FromMicros(leaseUntil), dialect.FromMicros(dirtySince)
	return it, err //nolint:wrapcheck // wrapped by the caller
}

// nullPayload binds an empty payload as NULL.
func nullPayload(p []byte) any {
	if len(p) == 0 {
		return nil
	}
	return string(p)
}

func (w workQueue) Enqueue(
	ctx context.Context,
	kind, key string,
	payload []byte,
	now time.Time,
) error {
	// A pending key keeps its schedule and attempts; a parked one starts over.
	return w.upsert(ctx, "enqueue work "+kind, kind, key, payload, now,
		"attempts = CASE WHEN work_items.state = 'parked' THEN 0 ELSE work_items.attempts END, "+
			"not_before = CASE WHEN work_items.state = 'parked' THEN excluded.not_before "+
			"ELSE work_items.not_before END")
}

// EnqueueNow is one upsert, not Enqueue followed by an expedite UPDATE.
// Run outside a transaction, that UPDATE matched no row when another
// holder had completed and deleted the item since the enqueue (#2273).
// Letting it treat a missing row as done would stop the error, but between
// the two writes the row it found could belong to a run that began after
// this enqueue, or to another caller's later enqueue, and it would reset
// their attempts; one statement resets exactly the item this call asked for.
func (w workQueue) EnqueueNow(
	ctx context.Context,
	kind, key string,
	payload []byte,
	now time.Time,
) error {
	// not_before only matters once a leased item is pending again, which
	// sets it, so every state may take now.
	return w.upsert(ctx, "enqueue work now "+kind, kind, key, payload, now,
		"attempts = 0, not_before = excluded.not_before, last_error = ''")
}

// upsert enqueues kind's work on key, with schedule setting the existing
// row's attempts and not_before (and anything else it resets).
func (w workQueue) upsert(
	ctx context.Context,
	op, kind, key string,
	payload []byte,
	now time.Time,
	schedule string,
) error {
	if err := work.ValidateWork(kind, key, payload); err != nil {
		return err //nolint:wrapcheck // the store's error names the item
	}
	n := now.UnixMicro()
	// One statement, so two enqueues of a key racing on PostgreSQL meet at
	// the conflict and the second applies the rules of the first's row.
	_, err := w.s.Exec(
		ctx,
		op,
		"INSERT INTO work_items ("+workCols+") VALUES (?, ?, ?, 'pending', 0, 0, ?, '', NULL, NULL, '', ?, ?) "+
			"ON CONFLICT (kind, key) DO UPDATE SET "+
			"payload = excluded.payload, "+
			"state = CASE WHEN work_items.state = 'parked' THEN 'pending' ELSE work_items.state END, "+
			schedule+", "+
			"enqueued_at = CASE WHEN work_items.state = 'parked' THEN excluded.enqueued_at "+
			"ELSE work_items.enqueued_at END, "+
			"dirty_since = CASE WHEN work_items.state = 'leased' "+
			"THEN COALESCE(work_items.dirty_since, excluded.enqueued_at) ELSE work_items.dirty_since END, "+
			"updated_at = excluded.updated_at",
		kind,
		key,
		nullPayload(payload),
		n,
		n,
		n,
	)
	return err
}

// dueClause selects the items Lease may take at a time bound twice.
const dueClause = "((state = 'pending' AND not_before <= ?) OR (state = 'leased' AND lease_until <= ?))"

// take leases one selected item and returns it as taken.
func (w workQueue) take(
	ctx context.Context,
	kind, key string,
	req work.WorkLease,
) (work.WorkItem, error) {
	row := w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		"UPDATE work_items SET state = 'leased', leased_by = ?, lease_until = ?, "+
			"generation = generation + 1, attempts = attempts + 1, dirty_since = NULL, updated_at = ? "+
			"WHERE kind = ? AND key = ? RETURNING "+workCols),
		req.Holder, req.Until.UnixMicro(), req.Now.UnixMicro(), kind, key)
	it, err := scanWork(row)
	if err != nil {
		return it, w.s.Wrap("lease work "+kind+"/"+key, err)
	}
	return it, nil
}

func (w workQueue) Lease(ctx context.Context, req work.WorkLease) ([]work.WorkItem, error) {
	if err := work.ValidateLease(req); err != nil {
		return nil, err //nolint:wrapcheck // the store's error names the request
	}
	if req.Limit <= 0 {
		return nil, nil
	}
	// An idle worker asks once a poll interval, and a root transaction on the
	// application store first takes the project authority guard row (and
	// SQLite's write lock). Without this lock-free read every idle poll queued
	// on that guard behind real work and delayed the work behind it: in the
	// PostgreSQL replication suite idle leases spent most of the guard waits
	// (#1882). An item that becomes due just after the read is taken by the
	// next poll or wake-up, as it would be had this poll come a moment earlier.
	if !w.s.InTx(ctx) {
		now := req.Now.UnixMicro()
		q := "SELECT 1 FROM work_items WHERE " + dueClause
		args := []any{now, now}
		if len(req.Kinds) > 0 {
			q += " AND kind IN (" + dialect.Placeholders(len(req.Kinds)) + ")"
			for _, k := range req.Kinds {
				args = append(args, k)
			}
		}
		due, err := w.s.Exists(ctx, "probe due work", q+" LIMIT 1", args...)
		if err != nil {
			return nil, err
		}
		if !due {
			return nil, nil
		}
	}
	var out []work.WorkItem
	err := w.s.Tx(ctx, func(ctx context.Context) error {
		out = nil
		now := req.Now.UnixMicro()
		q := "SELECT kind, key FROM work_items WHERE " + dueClause
		args := []any{now, now}
		if len(req.Kinds) > 0 {
			q += " AND kind IN (" + dialect.Placeholders(len(req.Kinds)) + ")"
			for _, k := range req.Kinds {
				args = append(args, k)
			}
		}
		q += " ORDER BY CASE WHEN state = 'pending' THEN not_before ELSE lease_until END, " +
			"enqueued_at, kind, key LIMIT ?"
		args = append(args, req.Limit)
		// SKIP LOCKED lets several nodes lease at once on PostgreSQL, each
		// passing over the rows another is taking; SQLite's one writer
		// already keeps them apart.
		if lock := w.s.LockClause(ctx); lock != "" {
			q += lock + " SKIP LOCKED"
		}
		type ref struct{ kind, key string }
		var refs []ref
		if err := w.s.Rows(ctx, "lease work", q, args, func(r *sql.Rows) error {
			var x ref
			err := r.Scan(&x.kind, &x.key)
			refs = append(refs, x)
			return err //nolint:wrapcheck // wrapped by Rows
		}); err != nil {
			return err
		}
		for _, x := range refs {
			it, err := w.take(ctx, x.kind, x.key, req)
			if err != nil {
				return err
			}
			out = append(out, it)
		}
		return nil
	})
	return out, err
}

func (w workQueue) LeaseKey(
	ctx context.Context,
	kind, key string,
	req work.WorkLease,
) (work.WorkItem, bool, error) {
	if err := work.ValidateLease(req); err != nil {
		return work.WorkItem{}, false, err //nolint:wrapcheck // the store's error names the request
	}
	var (
		out  work.WorkItem
		took bool
	)
	err := w.s.Tx(ctx, func(ctx context.Context) error {
		took = false
		row := w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
			"SELECT "+workCols+" FROM work_items WHERE kind = ? AND key = ?"+w.s.LockClause(ctx)),
			kind, key)
		it, err := scanWork(row)
		if err != nil {
			return w.s.Wrap("get work "+kind+"/"+key, err)
		}
		out = it
		expired := it.State == work.WorkLeased && it.LeaseUntil.UnixMicro() <= req.Now.UnixMicro()
		if it.State != work.WorkPending && !expired {
			return nil
		}
		if out, err = w.take(ctx, kind, key, req); err != nil {
			return err
		}
		took = true
		return nil
	})
	return out, took, err
}

// held runs one UPDATE or DELETE on the item the run with generation gen
// holds, when cond (if any) also holds; ErrConflict when it matches nothing.
func (w workQueue) held(
	ctx context.Context,
	op, kind, key string,
	gen int64,
	cond, q string,
	args ...any,
) error {
	where := " WHERE kind = ? AND key = ? AND state = 'leased' AND generation = ?"
	if cond != "" {
		where += " AND " + cond
	}
	n, err := w.s.Exec(ctx, op, q+where, append(args, kind, key, gen)...)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("work item %s/%s run %d: %w", kind, key, gen, kernel.ErrConflict)
	}
	return nil
}

func (w workQueue) Extend(
	ctx context.Context,
	kind, key string,
	gen int64,
	until, now time.Time,
) error {
	return w.held(ctx, "extend work "+kind, kind, key, gen, "",
		"UPDATE work_items SET lease_until = ?, updated_at = ?", until.UnixMicro(), now.UnixMicro())
}

func (w workQueue) GuardLease(ctx context.Context, kind, key string, gen int64) (time.Time, error) {
	if !w.s.InTx(ctx) {
		return time.Time{}, fmt.Errorf("work lease guard requires its transaction: %w", kernel.ErrInvalid)
	}
	var until sql.NullInt64
	err := w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		"SELECT lease_until FROM work_items WHERE kind = ? AND key = ? AND state = 'leased' AND generation = ?"+
			w.s.LockClause(ctx)), kind, key, gen).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !until.Valid {
		return time.Time{}, fmt.Errorf("work item %s/%s run %d: %w", kind, key, gen, kernel.ErrConflict)
	}
	if err != nil {
		return time.Time{}, w.s.Wrap("guard work lease "+kind, err)
	}
	return dialect.FromMicros(until), nil
}

// unlease sets a run's item pending again; any work asked for during the
// run folds into the pending item.
const unlease = "state = 'pending', not_before = ?, leased_by = '', lease_until = NULL, " +
	"dirty_since = NULL, updated_at = ?"

func (w workQueue) Complete(
	ctx context.Context,
	kind, key string,
	gen int64,
	now time.Time,
) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		// The item stays only when work was asked for during the run; that
		// work is then owed from when it was asked for.
		err := w.held(
			ctx,
			"complete work "+kind,
			kind,
			key,
			gen,
			"dirty_since IS NOT NULL",
			"UPDATE work_items SET enqueued_at = dirty_since, attempts = 0, last_error = '', "+unlease,
			now.UnixMicro(),
			now.UnixMicro(),
		)
		if !errors.Is(err, kernel.ErrConflict) {
			return err
		}
		return w.held(ctx, "complete work "+kind, kind, key, gen, "", "DELETE FROM work_items")
	})
}

func (w workQueue) Fail(
	ctx context.Context,
	kind, key string,
	gen int64,
	f work.WorkFailure,
) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		// EnqueueNow resets attempts without taking a running item's lease.
		// The old generation's failure cannot back off that fresh request.
		err := w.held(ctx, "fail expedited work "+kind, kind, key, gen,
			"dirty_since IS NOT NULL AND attempts = 0",
			"UPDATE work_items SET enqueued_at = dirty_since, last_error = '', "+unlease,
			f.Now.UnixMicro(), f.Now.UnixMicro())
		if !errors.Is(err, kernel.ErrConflict) {
			return err
		}
		if f.Park {
			// Work asked for during the run is new: it is retried rather
			// than parked with the run that failed.
			err := w.held(ctx, "park work "+kind, kind, key, gen, "dirty_since IS NULL",
				"UPDATE work_items SET state = 'parked', not_before = ?, leased_by = '', "+
					"lease_until = NULL, last_error = ?, updated_at = ?",
				f.Now.UnixMicro(), f.Error, f.Now.UnixMicro())
			if !errors.Is(err, kernel.ErrConflict) {
				return err
			}
		}
		return w.held(ctx, "fail work "+kind, kind, key, gen, "",
			"UPDATE work_items SET last_error = ?, "+unlease,
			f.Error, f.RetryAt.UnixMicro(), f.Now.UnixMicro())
	})
}

func (w workQueue) Release(
	ctx context.Context,
	kind, key string,
	gen int64,
	now time.Time,
) error {
	return w.held(
		ctx,
		"release work "+kind,
		kind,
		key,
		gen,
		"",
		"UPDATE work_items SET attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END, "+unlease,
		now.UnixMicro(),
		now.UnixMicro(),
	)
}

func (w workQueue) Get(ctx context.Context, kind, key string) (work.WorkItem, error) {
	row := w.s.Q(ctx).QueryRowContext(ctx,
		w.s.Dialect().Rebind("SELECT "+workCols+" FROM work_items WHERE kind = ? AND key = ?"),
		kind, key)
	it, err := scanWork(row)
	if err != nil {
		return it, w.s.Wrap("get work "+kind+"/"+key, err)
	}
	return it, nil
}

func (w workQueue) Stats(ctx context.Context) ([]work.WorkStats, error) {
	var out []work.WorkStats
	err := w.s.Rows(ctx, "work stats",
		"SELECT kind, "+
			"SUM(CASE WHEN state = 'pending' THEN 1 ELSE 0 END), "+
			"SUM(CASE WHEN state = 'leased' THEN 1 ELSE 0 END), "+
			"SUM(CASE WHEN state = 'parked' THEN 1 ELSE 0 END), "+
			"MIN(CASE WHEN state = 'pending' THEN enqueued_at END) "+
			"FROM work_items GROUP BY kind ORDER BY kind",
		nil,
		func(r *sql.Rows) error {
			var (
				st     work.WorkStats
				oldest sql.NullInt64
			)
			err := r.Scan(&st.Kind, &st.Pending, &st.Leased, &st.Parked, &oldest)
			st.OldestPending = dialect.FromMicros(oldest)
			out = append(out, st)
			return err //nolint:wrapcheck // wrapped by Rows
		})
	return out, err
}
