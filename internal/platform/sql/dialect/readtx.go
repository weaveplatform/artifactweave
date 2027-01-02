package dialect

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"

	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// readOnlyKey marks a context ReadTx gave its function, for the pool whose
// statements it may only read through. The mark is on the context and not on
// the unit, because a ReadTx that joined a writing transaction must refuse
// writes while the transaction's own code may still write.
type readOnlyKey struct{ db *sql.DB }

// TransactionScoped lets platformtx.WithoutTx hide the mark with the
// transaction it belongs to.
func (readOnlyKey) TransactionScoped() {}

func withReadOnly(ctx context.Context, db *sql.DB) context.Context {
	return context.WithValue(ctx, readOnlyKey{db}, true)
}

func isReadOnly(ctx context.Context, db *sql.DB) bool {
	return ctx.Value(readOnlyKey{db}) == true
}

// readQueryer refuses what can only be a write. A query that writes, such as
// one with a RETURNING clause, looks like any other here, and the engine
// refuses it in a transaction runReadTx opened.
type readQueryer struct{ Queryer }

func (readQueryer) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, platformtx.ErrReadOnly
}

// ReadTx implements platformtx.ReadRunner. On an engine that serialises
// writers (no ForUpdate) a root ReadTx is a deferred transaction that never
// asks for the write lock, so it neither waits for a writer nor makes one
// wait, and it runs no middleware: with nothing written there is nothing to
// account for or publish. In WAL mode its first read fixes the state that
// every later one sees.
//
// On an engine with row locks it is Tx with writes refused. Read committed
// gives each statement a state of its own, so there the guard row the
// function locks is what holds the state still, and other code relies on
// that lock.
func (s *Store) ReadTx(ctx context.Context, fn func(context.Context) error) error {
	if isReadOnly(ctx, s.db) && s.InTx(ctx) {
		return runTx(ctx, s.db, s.d, fn)
	}
	if s.InTx(ctx) || s.d.ForUpdate != "" {
		return s.Tx(ctx, func(ctx context.Context) error { return fn(withReadOnly(ctx, s.db)) })
	}
	return runReadTx(ctx, s.db, s.d, fn)
}

// runReadTx runs fn in a read transaction of its own on db.
func runReadTx(ctx context.Context, db *sql.DB, d Dialect, fn func(context.Context) error) error {
	u := &unit{db: db}
	if err := u.read(ctx, d, fn); err != nil {
		return err
	}
	// Only now is the connection back in the pool. A pool of one connection,
	// as a private in-memory database has, could not serve them before.
	for _, f := range u.commit {
		f()
	}
	return nil
}

// read runs fn in u as a read transaction. The driver begins a ReadOnly
// transaction with a plain BEGIN whatever _txlock says, but does not make it
// refuse writes; PRAGMA query_only does. The pragma belongs to the
// connection and outlives the transaction, so read keeps the connection to
// itself until it has taken the pragma back. With a transaction begun on the
// pool, database/sql would return the connection as soon as ctx ended, and
// the next writer would get it still refusing writes.
func (u *unit) read(ctx context.Context, d Dialect, fn func(context.Context) error) error {
	conn, err := u.db.Conn(ctx)
	if err != nil {
		return beginFailed(ctx, d, err)
	}
	defer releaseReader(ctx, conn)
	if _, err := conn.ExecContext(ctx, "PRAGMA query_only = 1"); err != nil {
		return beginFailed(ctx, d, err)
	}
	u.tx, err = conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return beginFailed(ctx, d, err)
	}
	defer func() { _ = u.tx.Rollback() }()
	// Closed from the start: before-commit work exists to write.
	u.before.Close()
	err = fn(u.before.Bind(withReadOnly(context.WithValue(ctx, unitKey{}, u), u.db)))
	u.mu.Lock()
	err = errors.Join(err, u.err)
	u.mu.Unlock()
	if err != nil {
		return err
	}
	if err := u.tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit: %w", ErrTransaction, errors.Join(d.markBusy(err), ctx.Err()))
	}
	return nil
}

// releaseReader makes conn writable again and returns it to the pool. It
// does so although ctx may have ended, and drops a connection it cannot
// reset: one left read-only would fail whichever writer got it next.
func releaseReader(ctx context.Context, conn *sql.Conn) {
	if _, err := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA query_only = 0"); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	_ = conn.Close()
}

// beginFailed is the error of a transaction that could not begin.
func beginFailed(ctx context.Context, d Dialect, err error) error {
	return fmt.Errorf("%w: begin: %w", ErrTransaction, errors.Join(d.markBusy(err), ctx.Err()))
}
