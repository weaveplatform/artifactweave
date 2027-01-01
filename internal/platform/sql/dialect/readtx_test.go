package dialect_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// queryHook is what the SQL function query_hook calls, for a test that acts
// while a query runs. The function is registered before any test opens a
// connection, because a connection has only the functions it opened with.
var queryHook = func() *atomic.Pointer[context.CancelFunc] {
	var hook atomic.Pointer[context.CancelFunc]
	sqlite.MustRegisterScalarFunction("query_hook", 1,
		func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
			if f := hook.Load(); f != nil {
				(*f)()
			}
			return int64(1), nil
		})
	return &hook
}()

// openWAL opens a database as the server's SQLite driver does where ReadTx
// depends on it: in WAL mode, with transactions that begin IMMEDIATE.
func openWAL(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dialect.db")
	db, err := sql.Open("sqlite", "file:"+path+
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mustExec(t, db, itemsTable)
	return db
}

// countIn returns the number of items ctx sees.
func countIn(ctx context.Context, t *testing.T, s *dialect.Store) int {
	t.Helper()
	var n int
	if err := s.Q(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestAccReadTxSeesOneStateBesideAWriter: a read transaction begins and ends
// while another transaction holds the write lock, keeps the state of its
// first read when that transaction commits, and the next one sees the commit.
// A read that waited for the lock could not return before the release, and
// the test would hang.
func TestAccReadTxSeesOneStateBesideAWriter(t *testing.T) {
	s := dialect.New(openWAL(t), sqliteDialect, nil)
	holding, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.Tx(t.Context(), func(ctx context.Context) error {
			if _, err := s.Exec(ctx, "insert", "INSERT INTO items (name) VALUES ('held')"); err != nil {
				return err
			}
			close(holding)
			<-release
			return nil
		})
	}()
	select {
	case <-holding:
	case err := <-done:
		t.Fatal(err)
	}
	err := s.ReadTx(t.Context(), func(ctx context.Context) error {
		if n := countIn(ctx, t, s); n != 0 {
			t.Errorf("first read sees %d items; want none of the uncommitted", n)
		}
		close(release)
		if err := <-done; err != nil {
			t.Errorf("held writer: %v", err)
		}
		if n := countIn(ctx, t, s); n != 0 {
			t.Errorf("second read sees %d items; want the state of the first", n)
		}
		return s.ReadTx(ctx, func(ctx context.Context) error {
			if n := countIn(ctx, t, s); n != 0 {
				t.Errorf("a nested read sees %d items; want the state of the first", n)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(t.Context(), func(ctx context.Context) error {
		if n := countIn(ctx, t, s); n != 1 {
			t.Errorf("the next read transaction sees %d items; want the committed one", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAccReadTxRefusesWrites: every way to write through the store fails in a
// read transaction, a query that writes included, which only the engine can
// tell from a read. The pool has one connection, so the write after each read
// transaction gets the connection that refused.
func TestAccReadTxRefusesWrites(t *testing.T) {
	const add = "INSERT INTO items (name) VALUES ('refused')"
	for name, c := range map[string]struct {
		write func(context.Context, *dialect.Store) error
		// engine: the refusal is SQLite's own.
		engine bool
	}{
		"Tx": {write: func(ctx context.Context, s *dialect.Store) error {
			return s.Tx(ctx, func(context.Context) error { t.Error("a nested transaction ran"); return nil })
		}},
		"Exec": {write: func(ctx context.Context, s *dialect.Store) error {
			_, err := s.Exec(ctx, "add", add)
			return err
		}},
		"ExecOne": {write: func(ctx context.Context, s *dialect.Store) error { return s.ExecOne(ctx, "add", add) }},
		"InsertID": {write: func(ctx context.Context, s *dialect.Store) error {
			_, err := s.InsertID(ctx, "add", add)
			return err
		}},
		"Q": {write: func(ctx context.Context, s *dialect.Store) error {
			_, err := s.Q(ctx).ExecContext(ctx, add)
			return err
		}},
		"query": {engine: true, write: func(ctx context.Context, s *dialect.Store) error {
			var got string
			return s.Q(ctx).QueryRowContext(ctx, add+" RETURNING name").Scan(&got)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			db := openWAL(t)
			db.SetMaxOpenConns(1)
			s := dialect.New(db, sqliteDialect, nil)
			err := s.ReadTx(t.Context(), func(ctx context.Context) error { return c.write(ctx, s) })
			if err == nil || !c.engine && !errors.Is(err, platformtx.ErrReadOnly) {
				t.Errorf("write in a read transaction = %v; want it refused", err)
			}
			if n := count(t, db, "items"); n != 0 {
				t.Errorf("%d items after a refused write; want none", n)
			}
			if err := s.Tx(t.Context(), func(ctx context.Context) error { insert(ctx, t, s, "after"); return nil }); err != nil {
				t.Errorf("write after the read transaction: %v", err)
			}
		})
	}
}

// TestAccReadTxLeavesAWritableConnection: however a read transaction ends,
// its connection, the pool's only one, takes the next write.
func TestAccReadTxLeavesAWritableConnection(t *testing.T) {
	boom := errors.New("boom")
	for name, run := range map[string]func(*testing.T, *dialect.Store){
		"commit": func(t *testing.T, s *dialect.Store) {
			if err := s.ReadTx(t.Context(), func(context.Context) error { return nil }); err != nil {
				t.Error(err)
			}
		},
		"error": func(t *testing.T, s *dialect.Store) {
			if err := s.ReadTx(t.Context(), func(context.Context) error { return boom }); !errors.Is(err, boom) {
				t.Errorf("ReadTx = %v; want its function's error", err)
			}
		},
		"panic": func(t *testing.T, s *dialect.Store) {
			defer func() {
				if got := recover(); got != any(boom) {
					t.Errorf("recovered %v; want the function's panic", got)
				}
			}()
			_ = s.ReadTx(t.Context(), func(context.Context) error { panic(boom) })
		},
		"cancelled": func(t *testing.T, s *dialect.Store) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := s.ReadTx(ctx, func(context.Context) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
				t.Errorf("ReadTx = %v; want the cancellation", err)
			}
		},
		"cancelled during a query": func(t *testing.T, s *dialect.Store) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			queryHook.Store(&cancel)
			defer queryHook.Store(nil)
			// The query has no end of its own, so only the cancellation, which
			// it makes from its first row, can end it.
			if err := s.ReadTx(ctx, func(ctx context.Context) error {
				var n int
				return s.Q(ctx).QueryRowContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n)
					SELECT COUNT(*) FROM n WHERE query_hook(i)`).Scan(&n)
			}); err == nil || ctx.Err() == nil {
				t.Errorf("ReadTx = %v, context %v; want the query cancelled", err, ctx.Err())
			}
		},
		"begin fails": func(t *testing.T, s *dialect.Store) {
			// The connection is already in a transaction, so it takes the
			// pragma and then refuses BEGIN.
			mustExec(t, s.DB(), "BEGIN")
			err := s.ReadTx(t.Context(), func(context.Context) error { t.Error("the function ran"); return nil })
			if !errors.Is(err, dialect.ErrTransaction) {
				t.Errorf("ReadTx = %v; want ErrTransaction", err)
			}
			mustExec(t, s.DB(), "ROLLBACK")
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := openWAL(t)
			db.SetMaxOpenConns(1)
			s := dialect.New(db, sqliteDialect, nil)
			run(t, s)
			insert(t.Context(), t, s, "after")
			if n := count(t, db, "items"); n != 1 {
				t.Errorf("%d items after the write; want one", n)
			}
		})
	}
}

// TestAccReadTxJoinsATransaction: inside a transaction a read transaction
// sees what it wrote, refuses writes of its own, and leaves it able to write;
// an error it returns fails the transaction, as a nested Tx's does.
func TestAccReadTxJoinsATransaction(t *testing.T) {
	db := openWAL(t)
	s := dialect.New(db, sqliteDialect, nil)
	if err := s.Tx(t.Context(), func(ctx context.Context) error {
		insert(ctx, t, s, "before")
		if err := s.ReadTx(ctx, func(ctx context.Context) error {
			if n := countIn(ctx, t, s); n != 1 {
				t.Errorf("the joined read sees %d items; want the transaction's own", n)
			}
			if _, err := s.Exec(ctx, "add", "INSERT INTO items (name) VALUES ('refused')"); !errors.Is(err, platformtx.ErrReadOnly) {
				t.Errorf("write in a joined read = %v; want it refused", err)
			}
			return nil
		}); err != nil {
			return err
		}
		insert(ctx, t, s, "after")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "items"); n != 2 {
		t.Errorf("%d items committed; want both of the transaction's", n)
	}
	boom := errors.New("boom")
	if err := s.Tx(t.Context(), func(ctx context.Context) error {
		insert(ctx, t, s, "lost")
		_ = s.ReadTx(ctx, func(context.Context) error { return boom })
		return nil
	}); !errors.Is(err, boom) || count(t, db, "items") != 2 {
		t.Errorf("a transaction whose joined read failed = %v; want the failure and a rollback", err)
	}
}

// TestAccReadTxRunsNoWritingHooks: the root middleware and before-commit work
// exist to write, so a read transaction runs neither; what it defers until
// after its end runs once the connection is back in the pool.
func TestAccReadTxRunsNoWritingHooks(t *testing.T) {
	db := openWAL(t)
	db.SetMaxOpenConns(1)
	s := dialect.NewWithMiddleware(db, sqliteDialect, nil, func(ctx context.Context, next func(context.Context) error) error {
		t.Error("the middleware ran")
		return next(ctx)
	})
	after := -1
	if err := s.ReadTx(t.Context(), func(ctx context.Context) error {
		if err := platformtx.BeforeCommit(ctx, func(context.Context) error { return nil }); err == nil {
			t.Error("before-commit work was accepted")
		}
		s.AfterCommit(ctx, func() { after = count(t, db, "items") })
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if after != 0 {
		t.Errorf("the deferred function counted %d; want 0 from the released connection", after)
	}
}

// TestAccReadTxReportsAClosedPool: a read transaction that cannot begin is
// the store's own failure, as a Tx that cannot is.
func TestAccReadTxReportsAClosedPool(t *testing.T) {
	db := openWAL(t)
	s := dialect.New(db, sqliteDialect, nil)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	err := s.ReadTx(t.Context(), func(context.Context) error { t.Error("the function ran"); return nil })
	if !errors.Is(err, dialect.ErrTransaction) {
		t.Errorf("ReadTx on a closed pool = %v; want ErrTransaction", err)
	}
}
