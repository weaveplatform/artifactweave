package postgres_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// patience bounds every wait for something that must happen. No test here
// passes by being fast, so it is far above what a loaded runner needs.
const patience = time.Minute

// openReady opens a ready pool and its first connection, which the others
// wait for.
func openReady(t *testing.T, dsn string, o postgres.Options) *sql.DB {
	t.Helper()
	db := openUnconnected(t, dsn, o)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	return db
}

func openUnconnected(t *testing.T, dsn string, o postgres.Options) *sql.DB {
	t.Helper()
	o.KeepReady = true
	db, err := postgres.OpenDB(dsn, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func waitFor(t *testing.T, db *sql.DB, what string, ok func(sql.DBStats) bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); !ok(postgres.Stats(db)); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s within %v: %+v", what, patience, postgres.Stats(db))
		}
	}
}

func waitIdle(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	waitFor(t, db, "full pool", func(s sql.DBStats) bool { return s.Idle == want })
}

// borrow takes n connections at once, each of which must be there already or
// be opened within patience.
func borrow(t *testing.T, db *sql.DB, n int) []*sql.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	conns := make([]*sql.Conn, 0, n)
	for i := range n {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatalf("connection %d of %d: %v; stats %+v", i+1, n, err, postgres.Stats(db))
		}
		t.Cleanup(func() { _ = c.Close() })
		conns = append(conns, c)
	}
	return conns
}

// giveUp asks db for a connection that it cannot have, and gives up once
// waiting reports that the request is in place.
func giveUp(t *testing.T, db *sql.DB, what string, waiting func(sql.DBStats) bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		c, err := db.Conn(ctx)
		if err == nil {
			_ = c.Close()
		}
		done <- err
	}()
	waitFor(t, db, what, waiting)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("a connection that was not to be had: %v, want the cancellation", err)
	}
}

// With no sign-in possible any more, every connection of the pool can still
// be borrowed at the same time, so none of them had to be opened for its
// borrower. A pool without KeepReady holds only what earlier callers opened.
// The bound then holds: one caller more waits until it gives up.
func TestAccReadyPoolNeedsNoSignIn(t *testing.T) {
	const size = 6
	gate := sqltest.NewGate(t, sqltest.PostgresDSN(t))
	db := openReady(t, gate.DSN, postgres.Options{MaxOpenConns: size, MaxIdleConns: size})
	waitIdle(t, db, size)
	gate.Shut()
	conns := borrow(t, db, size)
	for _, c := range conns {
		if _, err := c.ExecContext(t.Context(), "SELECT 1"); err != nil {
			t.Fatal(err)
		}
	}
	if s := postgres.Stats(db); s.OpenConnections != size || s.InUse != size || s.Idle != 0 || s.MaxOpenConnections != size {
		t.Errorf("stats with every connection borrowed: %+v", s)
	}
	giveUp(t, db, "waiting caller", func(s sql.DBStats) bool { return s.WaitCount == 1 })
	if s := postgres.Stats(db); s.OpenConnections != size {
		t.Errorf("stats after waiting past the bound: %+v", s)
	}
}

// A caller that gives up does not waste the sign-in it started: the pool
// keeps the connection. database/sql alone cancels the sign-in with its
// caller.
func TestAccReadyPoolKeepsAnAbandonedSignIn(t *testing.T) {
	gate := sqltest.NewGate(t, sqltest.PostgresDSN(t))
	db := openReady(t, gate.DSN, postgres.Options{MaxOpenConns: 2, MaxIdleConns: 1})
	waitIdle(t, db, 1)
	gate.Shut()
	borrow(t, db, 1)
	giveUp(t, db, "sign-in", func(s sql.DBStats) bool { return s.InUse == 2 })
	gate.Open()
	waitFor(t, db, "abandoned connection", func(s sql.DBStats) bool { return s.Idle == 1 && s.InUse == 1 })
}

// A connection that the server ends is replaced without a caller asking, and
// one left inside a transaction is not handed to the next caller.
func TestAccReadyPoolReplacesALostConnection(t *testing.T) {
	db := openReady(t, sqltest.PostgresDSN(t), postgres.Options{MaxOpenConns: 2, MaxIdleConns: 2})
	waitIdle(t, db, 2)
	conns := borrow(t, db, 2)
	lost, open := conns[0], conns[1]
	var pid int
	if err := lost.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := open.ExecContext(t.Context(), "SELECT pg_terminate_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	if _, err := lost.ExecContext(t.Context(), "SELECT 1"); err == nil {
		t.Fatal("the ended session still answers")
	}
	if _, err := open.ExecContext(t.Context(), "BEGIN"); err != nil {
		t.Fatal(err)
	}
	_ = lost.Close()
	_ = open.Close()
	waitIdle(t, db, 2)
	for _, c := range borrow(t, db, 2) {
		// A transaction's now() stands still; outside one each statement has
		// its own, so two equal readings mean an open transaction.
		var a, b time.Time
		if err := c.QueryRowContext(t.Context(), "SELECT now()").Scan(&a); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRowContext(t.Context(), "SELECT now()").Scan(&b); err != nil {
			t.Fatal(err)
		}
		if a.Equal(b) {
			t.Error("a borrowed connection is inside the last borrower's transaction")
		}
	}
}

// The server ends every session of the pool, as a restart or a failover does.
// A caller of a connection that was last handed out over a second ago gets a
// live one and no error, however recently it was returned, as with
// database/sql's own pool. There are more of them than the two that
// database/sql itself would try again.
func TestAccReadyPoolHidesEndedSessions(t *testing.T) {
	const size = 5
	admin, err := postgres.OpenDB(sqltest.PostgresDSN(t), postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	db := openReady(t, sqltest.PostgresDSN(t), postgres.Options{MaxOpenConns: size, MaxIdleConns: size})
	conns := borrow(t, db, size)
	pids := make([]int, size)
	for i, c := range conns {
		if err := c.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&pids[i]); err != nil {
			t.Fatal(err)
		}
	}
	// A slow host only makes the hand-outs older.
	time.Sleep(1100 * time.Millisecond)
	for _, c := range conns {
		_ = c.Close()
	}
	for _, pid := range pids {
		// The timeout makes the function wait for the session's end.
		var ended bool
		if err := admin.QueryRowContext(t.Context(), "SELECT pg_terminate_backend($1, 60000)", pid).Scan(&ended); err != nil || !ended {
			t.Fatalf("end session %d: %v, %v", pid, ended, err)
		}
	}
	for i, c := range borrow(t, db, size) {
		if _, err := c.ExecContext(t.Context(), "SELECT 1"); err != nil {
			t.Errorf("connection %d after the sessions ended: %v", i+1, err)
		}
	}
}

// Only the connections above MaxIdleConns go back to the server when they
// have been idle for ConnMaxIdleTime.
func TestAccReadyPoolReturnsItsSurplus(t *testing.T) {
	db := openReady(t, sqltest.PostgresDSN(t), postgres.Options{
		MaxOpenConns: 4, MaxIdleConns: 1, ConnMaxIdleTime: time.Millisecond,
	})
	for _, c := range borrow(t, db, 4) {
		_ = c.Close()
	}
	waitFor(t, db, "return of the surplus", func(s sql.DBStats) bool { return s.OpenConnections == 1 && s.Idle == 1 })
}

// An expired connection is replaced with no caller asking for one: the
// session that was there at first ends, and the pool is full again.
func TestAccReadyPoolReplacesAnExpiredConnection(t *testing.T) {
	admin, err := postgres.OpenDB(sqltest.PostgresDSN(t), postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	db := openReady(t, sqltest.PostgresDSN(t), postgres.Options{
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Second,
	})
	conn := borrow(t, db, 1)[0]
	var pid int
	if err := conn.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	for deadline := time.Now().Add(2 * patience); ; time.Sleep(100 * time.Millisecond) {
		var n int
		if err := admin.QueryRowContext(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE pid = $1", pid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the expired session is still open")
		}
	}
	waitIdle(t, db, 1)
}

// A server that cannot be reached fails a caller with pgx's own error, which
// does not carry the password.
func TestAccReadyPoolReportsAnUnreachableServer(t *testing.T) {
	db := openUnconnected(t, "postgres://aw:s3cret@127.0.0.1:1/aw", postgres.Options{MaxOpenConns: 2, MaxIdleConns: 2})
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	err := db.PingContext(ctx)
	var connect *pgconn.ConnectError
	if !errors.As(err, &connect) || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("ping of a closed port: %v; want pgx's connect error without the password", err)
	}
}

// Close returns while a sign-in is under way, and the caller that waits for
// it gets an answer.
func TestAccReadyPoolClosesDuringASignIn(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Connections wait in the backlog: accepted by the kernel, never answered.
	t.Cleanup(func() { _ = listener.Close() })
	db := openUnconnected(t, "postgres://aw@"+listener.Addr().String()+"/aw?sslmode=disable&connect_timeout=3600",
		postgres.Options{MaxOpenConns: 2, MaxIdleConns: 2})
	pinged, closed := make(chan error, 1), make(chan error, 1)
	go func() { pinged <- db.PingContext(t.Context()) }()
	waitFor(t, db, "sign-in", func(s sql.DBStats) bool { return s.InUse == 1 })
	go func() { closed <- db.Close() }()
	for what, done := range map[string]chan error{"Close": closed, "the caller": pinged} {
		select {
		case err := <-done:
			if (err != nil) != (what == "the caller") {
				t.Errorf("%s: %v", what, err)
			}
		case <-time.After(patience):
			t.Fatalf("%s waits for the sign-in", what)
		}
	}
}

// A server with fewer free slots than the pool wants still starts, and runs
// with what it gets. Each sign-in that succeeds is kept, and the pool fills
// once there are slots again. The role's own limit stands in for a full
// server, so that the other tests on it keep their slots.
func TestAccReadyPoolStartsWithFewSlots(t *testing.T) {
	const size = 8
	admin, err := postgres.OpenDB(sqltest.PostgresDSN(t), postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	role := "few_" + strings.ToLower(rand.Text())
	if _, err := admin.ExecContext(t.Context(), "CREATE ROLE "+role+" LOGIN PASSWORD 'few' CONNECTION LIMIT 3"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	db := openReady(t, asRole(t, sqltest.PostgresDSN(t), role, "few"), postgres.Options{MaxOpenConns: size, MaxIdleConns: size})
	waitIdle(t, db, 3)
	for _, c := range borrow(t, db, 3) {
		_ = c.Close()
	}
	if _, err := admin.ExecContext(t.Context(), "ALTER ROLE "+role+" CONNECTION LIMIT -1"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, db, size)
}

// asRole returns dsn for another role of its server.
func asRole(t *testing.T, dsn, role, password string) string {
	t.Helper()
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		// pgx keeps the last of a repeated key.
		return dsn + " user=" + role + " password=" + password
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, password)
	return u.String()
}

func TestUnitReadyPoolRefusals(t *testing.T) {
	for _, o := range []postgres.Options{
		{KeepReady: true},
		{KeepReady: true, MaxOpenConns: 2},
		{KeepReady: true, MaxIdleConns: 2},
	} {
		if db, err := postgres.OpenDB("postgres://aw@127.0.0.1:1/aw", o); db != nil || !errors.Is(err, postgres.ErrReadyBounds) {
			t.Errorf("OpenDB with %+v = %v, %v; want ErrReadyBounds", o, db, err)
		}
	}
	db, err := postgres.OpenDB("postgres://%zz", postgres.Options{KeepReady: true, MaxOpenConns: 1, MaxIdleConns: 1})
	if db != nil || err == nil || !strings.HasPrefix(err.Error(), "postgres: parse dsn: ") {
		t.Errorf("OpenDB of a malformed DSN = %v, %v", db, err)
	}
}
