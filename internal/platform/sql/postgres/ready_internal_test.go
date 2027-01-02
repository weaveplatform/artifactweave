package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// patience bounds waits for what must happen; no test passes by being fast.
const patience = time.Minute

// fakeServer stands in for PostgreSQL. It counts a connection from the start
// of its sign-in to its Close, both inside the calls that the pool makes, so
// the count is exact and no delay of a real server blurs it.
type fakeServer struct {
	// answer decides the nth sign-in, counted from 1; nil lets all succeed.
	answer func(ctx context.Context, n int) error

	mu                               sync.Mutex
	signIns, signingIn, open         int
	mostOpen, mostSigningIn, pingBad int
}

func (s *fakeServer) signIn(ctx context.Context, closed func()) (driver.Conn, error) {
	s.mu.Lock()
	s.signIns++
	n := s.signIns
	s.signingIn++
	s.open++
	s.mostOpen, s.mostSigningIn = max(s.mostOpen, s.open), max(s.mostSigningIn, s.signingIn)
	s.mu.Unlock()
	var err error
	if s.answer != nil {
		err = s.answer(ctx, n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signingIn--
	if err != nil {
		s.open--
		return nil, err
	}
	return &fakeConn{server: s, closed: closed}, nil
}

func (s *fakeServer) read(f func(*fakeServer) int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return f(s)
}

type fakeConn struct {
	server *fakeServer
	closed func()
	once   sync.Once
}

func (c *fakeConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *fakeConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *fakeConn) Close() error {
	c.once.Do(func() {
		c.server.mu.Lock()
		defer c.server.mu.Unlock()
		c.server.open--
		c.closed()
	})
	return nil
}

// Ping fails as often as the server's pingBad says.
func (c *fakeConn) Ping(context.Context) error {
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	if c.server.pingBad > 0 {
		c.server.pingBad--
		return driver.ErrBadConn
	}
	return nil
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // it never fails
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func openFake(t *testing.T, s *fakeServer, limit time.Duration, o Options) (*sql.DB, *readyConnector) {
	t.Helper()
	db := newReadyDB(s.signIn, nil, limit, o)
	t.Cleanup(func() { _ = db.Close() })
	d, ok := db.Driver().(readyDriver)
	if !ok {
		t.Fatalf("driver %T", db.Driver())
	}
	return db, d.connector
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s within %v", what, patience)
		}
	}
}

func (c *readyConnector) read(f func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return f()
}

// Callers with short deadlines, sign-ins that are slow, fail or come too
// late, connections that break, expire and lie idle: the connections open at
// the server never pass the limit, and Close leaves none. Both are counted
// exactly, and neither depends on how the goroutines are scheduled.
func TestUnitReadyPoolKeepsItsLimit(t *testing.T) {
	const most = 4
	for _, keep := range []int{1, 3, most} {
		t.Run(fmt.Sprintf("keep %d", keep), func(t *testing.T) {
			s := &fakeServer{answer: func(ctx context.Context, n int) error {
				select {
				case <-time.After(time.Duration(n%4) * 300 * time.Microsecond):
				case <-ctx.Done():
					return ctx.Err()
				}
				if n%3 == 0 {
					return errors.New("refused")
				}
				return nil
			}}
			db, c := openFake(t, s, time.Millisecond, Options{
				MaxOpenConns: most, MaxIdleConns: keep,
				ConnMaxLifetime: 20 * time.Millisecond, ConnMaxIdleTime: 3 * time.Millisecond,
			})
			// The first sign-in succeeds, which starts the fill.
			if err := db.PingContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			var callers sync.WaitGroup
			for i := range 24 {
				callers.Go(func() {
					r := rand.New(rand.NewPCG(uint64(i), 2902)) //nolint:gosec // a repeatable mix, not a secret
					for range 150 {
						ctx, cancel := context.WithTimeout(t.Context(), time.Duration(r.IntN(1500))*time.Microsecond)
						c, err := db.Conn(ctx)
						if err == nil {
							time.Sleep(time.Duration(r.IntN(200)) * time.Microsecond)
							if r.IntN(4) == 0 {
								_ = c.Raw(func(any) error { return driver.ErrBadConn })
							}
							_ = c.Close()
						}
						cancel()
					}
				})
			}
			callers.Wait()
			if got := s.read(func(s *fakeServer) int { return s.mostOpen }); got > most {
				t.Errorf("%d connections at once, over the limit of %d", got, most)
			}
			if got := s.read(func(s *fakeServer) int { return s.signIns }); got < 2 {
				t.Errorf("only %d sign-ins; the test proved nothing", got)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			eventually(t, "end of every connection", func() bool { return s.read(func(s *fakeServer) int { return s.open }) == 0 })
			if got := c.opened.Load(); got != 0 {
				t.Errorf("the pool counts %d connections after the last one closed", got)
			}
		})
	}
}

// The first sign-in is alone, so a start needs one slot. The fill then has
// two under way at most, keeps what succeeds when others fail, and goes on
// when slots come free.
func TestUnitReadyPoolFillsGently(t *testing.T) {
	const size, slots = 8, 3
	first := make(chan struct{})
	var s *fakeServer
	limited := true
	s = &fakeServer{answer: func(_ context.Context, n int) error {
		if n == 1 {
			<-first
			return nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if limited && s.open > slots {
			return &pgconn.PgError{Code: "53300", Message: `too many connections for role "aw"`}
		}
		return nil
	}}
	var logs lockedBuffer
	db, c := openFake(t, s, 0, Options{
		MaxOpenConns: size, MaxIdleConns: size, Log: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	pinged := make(chan error, 1)
	go func() { pinged <- db.PingContext(t.Context()) }()
	eventually(t, "first sign-in", func() bool { return s.read(func(s *fakeServer) int { return s.signIns }) == 1 })
	// The keeper has run and found nothing to do before the first succeeds.
	c.wakeKeeper()
	eventually(t, "run of the keeper", func() bool { return len(c.wake) == 0 })
	if got := s.read(func(s *fakeServer) int { return s.signIns }); got != 1 {
		t.Errorf("%d sign-ins before the first succeeded, want 1", got)
	}
	close(first)
	if err := <-pinged; err != nil {
		t.Fatal(err)
	}
	eventually(t, "use of the free slots", func() bool { return Stats(db).Idle == slots })
	eventually(t, "pause after a failure", func() bool { return c.read(func() bool { return c.pause > 0 }) })
	s.mu.Lock()
	limited = false
	s.mu.Unlock()
	eventually(t, "full pool", func() bool { return Stats(db).Idle == size })
	if got := s.read(func(s *fakeServer) int { return s.mostSigningIn }); got > fillWidth {
		t.Errorf("%d sign-ins at once, want at most %d", got, fillWidth)
	}
	if !c.read(func() bool { return c.pause == 0 }) {
		t.Error("a success did not reset the pause")
	}
	_ = db.Close()
	eventually(t, "log of the failures", func() bool { return logs.String() != "" })
	if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "SQLSTATE 53300") || strings.Contains(got, `"aw`) {
		t.Errorf("log of the failures, want one line with the code and not the user:\n%s", got)
	}
}

// A caller gets the error of its own sign-in. One that waits for a sign-in
// that an earlier caller left gets a sign-in of its own when that one fails.
func TestUnitReadyPoolErrors(t *testing.T) {
	errOwn, errOther := errors.New("own"), errors.New("other")
	t.Run("own", func(t *testing.T) {
		db, _ := openFake(t, &fakeServer{answer: func(context.Context, int) error { return errOwn }}, 0,
			Options{MaxOpenConns: 2, MaxIdleConns: 2})
		if err := db.PingContext(t.Context()); !errors.Is(err, errOwn) {
			t.Errorf("ping: %v, want the sign-in's error", err)
		}
	})
	t.Run("other", func(t *testing.T) {
		fail := make(chan struct{})
		db, c := openFake(t, &fakeServer{answer: func(_ context.Context, n int) error {
			if n == 1 {
				<-fail
				return errOther
			}
			return nil
		}}, 0, Options{MaxOpenConns: 1, MaxIdleConns: 1})
		abandon(t, db, c, 1)
		got := make(chan error, 1)
		go func() { got <- db.PingContext(t.Context()) }()
		eventually(t, "second caller", func() bool { return c.read(func() bool { return len(c.waiters) == 1 }) })
		close(fail)
		if err := <-got; err != nil {
			t.Errorf("second caller: %v", err)
		}
	})
}

// abandon starts n sign-ins through db at once and gives up on them.
func abandon(t *testing.T, db *sql.DB, c *readyConnector, n int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, n)
	for range n {
		go func() { done <- db.PingContext(ctx) }()
	}
	eventually(t, "sign-ins", func() bool { return c.read(func() bool { return len(c.dials) == n }) })
	cancel()
	for range n {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned ping: %v", err)
		}
	}
}

// After a silent failover the abandoned sign-ins still wait for the old
// server. Where they hold every place, one makes way for the next caller,
// with no limit of their own to help.
func TestUnitReadyPoolStaleSignInMakesWay(t *testing.T) {
	const most = 2
	s := &fakeServer{answer: func(ctx context.Context, n int) error {
		if n <= most {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	db, c := openFake(t, s, 0, Options{MaxOpenConns: most, MaxIdleConns: most})
	abandon(t, db, c, most)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Errorf("caller behind dead sign-ins: %v", err)
	}
}

// Where every sign-in is slow, ending the stale ones one after another would
// let none finish. Only one ends at a time, and the oldest never.
func TestUnitReadyPoolLetsSlowSignInsFinish(t *testing.T) {
	const most = 4
	s := &fakeServer{answer: func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() }}
	db, c := openFake(t, s, 0, Options{MaxOpenConns: most, MaxIdleConns: most})
	abandon(t, db, c, most)
	// Under one hold of mu no sign-in leaves dials, so the count is exact.
	c.mu.Lock()
	defer c.mu.Unlock()
	var oldest *dial
	for d := range c.dials {
		d.started = time.Now().Add(-time.Minute)
		oldest = d
	}
	oldest.started = time.Now().Add(-time.Hour)
	ended := func() int {
		n := 0
		for d := range c.dials {
			if d.ended {
				n++
			}
		}
		return n
	}
	c.endStaleLocked()
	if got := ended(); got != 1 {
		t.Fatalf("%d sign-ins ended at first, want 1", got)
	}
	// In the future, so that a slow host cannot let the time pass.
	c.probed = time.Now().Add(time.Hour)
	c.endStaleLocked()
	if got := ended(); got != 1 {
		t.Errorf("%d sign-ins ended within staleAfter, want 1", got)
	}
	for range most {
		c.probed = time.Time{}
		c.endStaleLocked()
	}
	if got := ended(); got != most-1 || oldest.ended {
		t.Errorf("%d of %d sign-ins ended, the oldest %v; want all but the oldest", got, most, oldest.ended)
	}
}

// An abandoned sign-in ends at its limit.
func TestUnitReadyPoolLimitsAbandonedSignIns(t *testing.T) {
	s := &fakeServer{answer: func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() }}
	db, c := openFake(t, s, time.Millisecond, Options{MaxOpenConns: 1, MaxIdleConns: 1})
	abandon(t, db, c, 1)
	eventually(t, "end of the sign-in", func() bool { return s.read(func(s *fakeServer) int { return s.open }) == 0 })
}

// A ready connection that is too old is never handed over, and one that does
// not answer is closed and the next one tried.
func TestUnitReadyPoolChecksWhatItHandsOver(t *testing.T) {
	const size = 4
	s := &fakeServer{}
	db, c := openFake(t, s, 0, Options{MaxOpenConns: size, MaxIdleConns: size, ConnMaxLifetime: time.Hour})
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	// database/sql has the first; the fill opens the others.
	eventually(t, "full reserve", func() bool { return c.read(func() bool { return len(c.ready) == size-1 }) })
	held, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	c.mu.Lock()
	// The keeper may close the old one first, but opens none meanwhile.
	c.proven = false
	good := c.ready[0].conn
	c.ready[1].since = time.Now().Add(-time.Minute)
	c.ready[2].opened = time.Now().Add(-2 * time.Hour)
	c.mu.Unlock()
	s.mu.Lock()
	s.pingBad = 1
	s.mu.Unlock()
	got, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if err := got.Raw(func(conn any) error {
		if conn != good {
			t.Error("got a connection that is too old or does not answer")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "close of the two that were not good", func() bool { return s.read(func(s *fakeServer) int { return s.open }) == 2 })
}

// A ready connection past its lifetime is replaced without a caller.
func TestUnitReadyPoolReplacesAnExpiredConnection(t *testing.T) {
	s := &fakeServer{}
	db, c := openFake(t, s, 0, Options{MaxOpenConns: 2, MaxIdleConns: 2, ConnMaxLifetime: time.Hour})
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "ready connection", func() bool { return c.read(func() bool { return len(c.ready) == 1 }) })
	c.mu.Lock()
	old := c.ready[0].conn
	c.ready[0].opened = time.Now().Add(-2 * time.Hour)
	c.mu.Unlock()
	eventually(t, "replacement", func() bool {
		return c.read(func() bool { return len(c.ready) == 1 && c.ready[0].conn != old })
	})
}

// Only the adapter's own connection can be wrapped; another is closed.
func TestUnitWrapRefusesAnotherConnection(t *testing.T) {
	s := &fakeServer{}
	conn, err := s.signIn(t.Context(), func() {})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrap(conn, 0, func() {}); !errors.Is(err, errConnType) || s.open != 0 {
		t.Errorf("wrap: %v with %d connections open, want an error and none", err, s.open)
	}
}

func TestUnitSignInFailure(t *testing.T) {
	for want, err := range map[string]error{
		"SQLSTATE 28P01":                 &pgconn.PgError{Code: "28P01", Message: `password authentication failed for user "aw"`},
		"no answer in time":              fmt.Errorf("user=aw: %w", context.DeadlineExceeded),
		"the host name does not resolve": &net.OpError{Op: "dial", Err: &net.DNSError{Name: "db.internal", Err: "no such host"}},
		syscall.ECONNREFUSED.Error():     fmt.Errorf("user=aw: %w", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}),
		"the sign-in failed":             errors.New("user=aw database=aw"),
	} {
		if got := signInFailure(err); got != want {
			t.Errorf("signInFailure(%v) = %q, want %q", err, got, want)
		}
	}
}
