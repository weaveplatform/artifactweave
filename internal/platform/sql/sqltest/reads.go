package sqltest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqlite"
	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Read is a function that only reads a store, in more than one statement
// unless it says Single, for RunReads. Prepare fills an empty store and
// returns a call of the function and a change to what that call returns.
// RunReads makes the change inside a transaction, and may make it again after
// a rollback.
type Read[S platformtx.Runner] struct {
	Name string
	// Single is for a function that may need only one statement, which gives
	// one state by itself: no change has to commit during it.
	Single  bool
	Prepare func(t *testing.T, s S) (read func(context.Context) (any, error), change func(context.Context) error)
}

var (
	errUndo      = errors.New("roll the change back")
	errPlainConn = errors.New("sqltest: the SQLite driver's connection lacks a context method")
)

// RunReads checks that each function of reads takes the state it returns from
// one read transaction (dialect.Store.ReadTx), on SQLite in a file:
//
//   - beside a transaction that holds the writer it returns the committed
//     state;
//   - inside that transaction it returns the transaction's own changes;
//   - a change that commits after its first statement does not show in the
//     answer, and shows in the next one;
//
// and in a private in-memory database, whose one connection it must share with
// a transaction and give back. Nothing here waits: the pool's busy timeout is
// one millisecond, so a function that asks for the writer fails at once.
func RunReads[S platformtx.Runner](
	t *testing.T, mods []dialect.Module, open func(*dialect.Store) S, reads []Read[S],
) {
	t.Helper()
	for _, r := range reads {
		t.Run(r.Name+"/file", func(t *testing.T) { readInFile(t, mods, open, r) })
		t.Run(r.Name+"/memory", func(t *testing.T) { readInMemory(t, mods, open, r) })
	}
}

// OpenImpatient returns open's store over a migrated SQLite database in a file
// whose statements wait one millisecond for a lock. It is for a function that
// RunReads cannot call, because it refuses a caller's transaction or returns
// nothing that changes: the test calls it while a transaction of its own holds
// the writer, and a function that asks for the writer fails at once.
func OpenImpatient[S any](t *testing.T, mods []dialect.Module, open func(*dialect.Store) S) S {
	t.Helper()
	db, _ := watchedDB(t, filepath.Join(t.TempDir(), "impatient.db"))
	return open(migrated(t, db, sqlite.Dialect, mods, testKeyring(t)))
}

func readInFile[S platformtx.Runner](
	t *testing.T, mods []dialect.Module, open func(*dialect.Store) S, r Read[S],
) {
	t.Helper()
	ctx := t.Context()
	db, statements := watchedDB(t, filepath.Join(t.TempDir(), "reads.db"))
	s := open(migrated(t, db, sqlite.Dialect, mods, testKeyring(t)))
	read, change := r.Prepare(t, s)
	before := mustRead(ctx, t, "before the change", read)

	var beside, own any
	err := s.Tx(ctx, func(tx context.Context) error {
		if err := change(tx); err != nil {
			return err
		}
		var err error
		// ctx carries no transaction, so this read takes a connection of its own
		// while tx holds the writer.
		if beside, err = read(ctx); err != nil {
			return err
		}
		if own, err = read(tx); err != nil {
			return err
		}
		return errUndo
	})
	if !errors.Is(err, errUndo) {
		t.Fatalf("reading beside the writer and in its transaction: %v", err)
	}
	same(t, "beside the writer", beside, before)
	if reflect.DeepEqual(own, before) {
		t.Fatalf("in the transaction that made the change the read returned the old state: %+v", own)
	}

	changed := false
	statements.beforeSecond(func() {
		changed = true
		if err := s.Tx(ctx, change); err != nil {
			t.Errorf("commit the change during the read: %v", err)
		}
	})
	during := mustRead(ctx, t, "while the change commits", read)
	if !changed && !r.Single {
		t.Fatal("the read ran a single statement, so no change could commit during it")
	}
	same(t, "while the change commits", during, before)
	if !changed {
		statements.beforeSecond(nil)
		if err := s.Tx(ctx, change); err != nil {
			t.Fatalf("commit the change after the read: %v", err)
		}
	}
	same(t, "after the change", mustRead(ctx, t, "after the change", read), own)
}

func readInMemory[S platformtx.Runner](
	t *testing.T, mods []dialect.Module, open func(*dialect.Store) S, r Read[S],
) {
	t.Helper()
	ctx := t.Context()
	s := open(OpenSQLite(t, mods...))
	read, change := r.Prepare(t, s)
	before := mustRead(ctx, t, "before the change", read)
	var own any
	// The read before this left the only connection to a transaction that
	// writes.
	if err := s.Tx(ctx, func(tx context.Context) error {
		if err := change(tx); err != nil {
			return err
		}
		var err error
		own, err = read(tx)
		return err
	}); err != nil {
		t.Fatalf("change and read in one transaction: %v", err)
	}
	if reflect.DeepEqual(own, before) {
		t.Fatalf("in the transaction that made the change the read returned the old state: %+v", own)
	}
	same(t, "after the change", mustRead(ctx, t, "after the change", read), own)
}

func mustRead(ctx context.Context, t *testing.T, when string, read func(context.Context) (any, error)) any {
	t.Helper()
	v, err := read(ctx)
	if err != nil {
		t.Fatalf("read %s: %v", when, err)
	}
	return v
}

func same(t *testing.T, when string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read %s:\n got %+v\nwant %+v", when, got, want)
	}
}

// watchedDB opens the SQLite database at path as sqlite.OpenDB does, through a
// driver connection that reports each query to the watch it returns.
func watchedDB(t *testing.T, path string) (*sql.DB, *queryWatch) {
	t.Helper()
	o := sqlite.Options{BusyTimeout: time.Millisecond}
	plain, err := sqlite.OpenDB(path, o)
	if err != nil {
		t.Fatal(err)
	}
	// Only its driver is used; it never connects.
	defer func() { _ = plain.Close() }()
	watch := &queryWatch{}
	db := sql.OpenDB(watchedConnector{drv: plain.Driver(), dsn: sqlite.DSN(path, o), watch: watch})
	t.Cleanup(func() { _ = db.Close() })
	return db, watch
}

// queryWatch runs a function between two queries of a read. It is not safe for
// concurrent use: RunReads runs everything on the test's goroutine.
type queryWatch struct {
	fn   func()
	seen int
}

// beforeSecond runs fn once, before the second query from now on.
func (w *queryWatch) beforeSecond(fn func()) { w.fn, w.seen = fn, 0 }

func (w *queryWatch) query() {
	w.seen++
	if w.fn == nil || w.seen < 2 {
		return
	}
	// Cleared first, because fn runs queries too.
	fn := w.fn
	w.fn = nil
	fn()
}

type watchedConnector struct {
	drv   driver.Driver
	dsn   string
	watch *queryWatch
}

func (c watchedConnector) Driver() driver.Driver { return c.drv }

func (c watchedConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err //nolint:wrapcheck // the driver's own error, which the dialect recognises
	}
	full, ok := conn.(sqliteConn)
	if !ok {
		_ = conn.Close()
		return nil, errPlainConn
	}
	return watchedConn{full, c.watch}, nil
}

// sqliteConn is what database/sql uses of the SQLite driver's connection. A
// method missing here would be hidden by watchedConn, and database/sql would
// quietly take another path than in the server.
type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type watchedConn struct {
	sqliteConn
	watch *queryWatch
}

func (c watchedConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.watch.query()
	return c.sqliteConn.QueryContext(ctx, q, args) //nolint:wrapcheck // the driver's own error
}
