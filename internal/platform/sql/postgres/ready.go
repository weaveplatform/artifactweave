package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	// fillWidth is how many sign-ins the fill runs at once. A server that
	// starts beside others must not take their connection slots, or the
	// database's processors, all in one moment.
	fillWidth = 2
	// keepPeriod is how often the keeper looks for connections to open or to
	// close. database/sql does not say when it closes one.
	keepPeriod = time.Second
	// The pause of the fill after a failure, doubled up to its maximum.
	firstPause = time.Second
	maxPause   = 30 * time.Second
	// logPeriod bounds how often a fill that fails is logged.
	logPeriod = time.Minute
	// unclaimedLimit ends a sign-in that no caller waits for.
	unclaimedLimit = 10 * time.Second
	// staleAfter is the age from which an unclaimed sign-in may make way for
	// a caller that finds every place taken, and how long it is before the
	// next one may. After a silent failover such sign-ins still wait for the
	// old server while the new one answers.
	staleAfter = 2 * time.Second
	// pingLimit ends the check of a ready connection. database/sql's own
	// opener has no deadline, and a server may have gone silent.
	pingLimit = 5 * time.Second
	// pingAfter is how long a connection may lie ready and still be handed
	// over unchecked, the limit that pgx's adapter has for database/sql's own.
	pingAfter = time.Second
)

var (
	errReadyClosed = errors.New("postgres: the pool is closed")
	errConnType    = errors.New("postgres: unexpected connection type")
)

// openReady is OpenDB for Options.KeepReady. database/sql stays the pool.
// What changes is where a new connection comes from: database/sql opens one
// for a caller that finds none free, with that caller's context, so a sign-in
// slower than the caller's deadline is thrown away and the next caller starts
// another (#2902). readyConnector has connections open before they are asked
// for, and keeps one whose caller gave up.
func openReady(dsn string, o Options) (*sql.DB, error) {
	if o.MaxOpenConns < 1 || o.MaxIdleConns < 1 {
		return nil, fmt.Errorf("%w: %d open, %d idle", ErrReadyBounds, o.MaxOpenConns, o.MaxIdleConns)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse dsn: %w", err)
	}
	base := stdlib.GetConnector(*cfg)
	signIn := func(ctx context.Context, closed func()) (driver.Conn, error) {
		conn, err := base.Connect(ctx)
		if err != nil {
			return nil, err //nolint:wrapcheck // the caller gets pgx's own error, as without KeepReady
		}
		return wrap(conn, o.ConnMaxLifetime, closed)
	}
	return newReadyDB(signIn, base.Driver(), unclaimedLimit, o), nil
}

// wrap makes the adapter's connection a pgConn.
func wrap(conn driver.Conn, lifetime time.Duration, closed func()) (driver.Conn, error) {
	pg, ok := conn.(*stdlib.Conn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: %T", errConnType, conn)
	}
	return &pgConn{adapterConn: pg, opened: time.Now(), lifetime: lifetime, closed: closed}, nil
}

// adapterConn names the embedded field of pgConn, which would otherwise be
// called Conn and hide the adapter's method of that name.
type adapterConn = stdlib.Conn

// pgConn is the adapter's connection, with every method of it, and two
// things database/sql cannot know. It drops a connection when it is returned
// broken or inside a transaction: the adapter alone reports that to the next
// caller, and until then the pool counts a dead connection as one it has. And
// its age includes the time that it lay ready, where database/sql counts from
// the moment it got it.
type pgConn struct {
	*adapterConn
	opened   time.Time
	lifetime time.Duration
	closed   func() // called once the connection is closed
}

// What the adapter's connection implements and database/sql looks for.
var (
	_ driver.Pinger             = (*pgConn)(nil)
	_ driver.ExecerContext      = (*pgConn)(nil)
	_ driver.QueryerContext     = (*pgConn)(nil)
	_ driver.ConnPrepareContext = (*pgConn)(nil)
	_ driver.ConnBeginTx        = (*pgConn)(nil)
	_ driver.NamedValueChecker  = (*pgConn)(nil)
	_ driver.SessionResetter    = (*pgConn)(nil)
	_ driver.Validator          = (*pgConn)(nil)
)

func (c *pgConn) expired() bool { return c.lifetime > 0 && time.Since(c.opened) > c.lifetime }

// Close is called once: by database/sql for a connection it has, and by the
// connector for any other.
func (c *pgConn) Close() error {
	defer c.closed()
	return c.adapterConn.Close() //nolint:wrapcheck // as database/sql gets it without KeepReady
}

// IsValid is asked when a connection is returned.
func (c *pgConn) IsValid() bool {
	conn := c.Conn()
	return !c.expired() && !conn.IsClosed() && conn.PgConn().TxStatus() == 'I'
}

// ResetSession is asked before a connection is used again.
func (c *pgConn) ResetSession(ctx context.Context) error {
	if c.expired() {
		return driver.ErrBadConn
	}
	return c.adapterConn.ResetSession(ctx) //nolint:wrapcheck // database/sql compares it
}

// signInFunc opens a connection, which calls closed when it has closed.
type signInFunc func(ctx context.Context, closed func()) (driver.Conn, error)

func newReadyDB(signIn signInFunc, d driver.Driver, limit time.Duration, o Options) *sql.DB {
	c := &readyConnector{
		signIn: signIn, driver: d, log: o.Log,
		most: o.MaxOpenConns, keep: min(o.MaxIdleConns, o.MaxOpenConns),
		lifetime: o.ConnMaxLifetime, idleTime: o.ConnMaxIdleTime, limit: limit,
		dials: map[*dial]struct{}{}, wake: make(chan struct{}, 1),
	}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	// The pool outlives the call that opens it; Close ends the context.
	ctx, stop := context.WithCancel(context.Background())
	c.ctx, c.stop = ctx, stop
	c.db = sql.OpenDB(c)
	c.db.SetMaxOpenConns(c.most)
	c.db.SetMaxIdleConns(c.most)
	c.db.SetConnMaxLifetime(c.lifetime)
	if c.keep < c.most {
		// It closes connections below keep too, which the keeper opens again.
		// Without a surplus there would be nothing to hand back.
		c.db.SetConnMaxIdleTime(c.idleTime)
	}
	go c.run(ctx)
	return c.db
}

// readyConnector is the driver.Connector of a pool that keeps connections
// ready.
//
// # The limit
//
// At any moment let
//
//	held    be the connections that database/sql has, and those that a caller
//	        inside Connect has taken and not yet returned,
//	waiting the callers inside Connect without a connection (waiters), and
//	spare   the connections ready, signing in or closing here.
//
// held + spare must never exceed most. Only dialLocked adds to it, and only
// after roomLocked. Everything else moves a connection between the groups or
// closes one.
//
// database/sql counts a connection in OpenConnections before it calls Connect
// and until after Close returned or Connect failed. So at any moment
//
//	held + waiting ≤ OpenConnections
//
// roomLocked reads OpenConnections under mu, and both held and waiting grow
// only under mu. The reading may be old when the sign-in starts, but until mu
// is released held + waiting cannot have passed it. With
//
//	OpenConnections + spare − waiting + 1 ≤ most
//
// it follows that held + spare + 1 ≤ most, whatever database/sql did since.
type readyConnector struct {
	signIn   signInFunc
	driver   driver.Driver
	log      *slog.Logger
	db       *sql.DB
	most     int // the most connections open
	keep     int // the connections to keep open
	lifetime time.Duration
	idleTime time.Duration
	limit    time.Duration   // of an unclaimed sign-in, 0 for none
	wake     chan struct{}   // tells the keeper that something changed
	ctx      context.Context // the pool's life, which sign-ins without a caller belong to
	stop     context.CancelFunc

	// opened counts the connections signed in and not closed, wherever they
	// are, for Stats. It grows under mu and shrinks without it: a close may
	// come from database/sql, which then holds locks of its own.
	opened atomic.Int64

	// mu is held for no sign-in, ping or close, only for db.Stats, which
	// takes database/sql's own lock. database/sql never calls the connector
	// with that lock held.
	mu      sync.Mutex
	closed  bool
	proven  bool        // a sign-in has succeeded
	ready   []readyConn // the longest ready first
	dials   map[*dial]struct{}
	closing int
	waiters []*waiter // the longest waiting first
	pause   time.Duration
	retryAt time.Time
	logged  time.Time
	probed  time.Time // when endStaleLocked last ended a sign-in
}

type readyConn struct {
	conn          driver.Conn
	opened, since time.Time
}

// waiter is a caller inside Connect that needs a connection. got receives
// once, after the waiter has left waiters.
type waiter struct {
	got chan answer
	own *dial // the sign-in started for it, while that runs
}

type answer struct {
	conn readyConn
	err  error
}

// dial is a sign-in under way. owner is the caller it was started for, nil
// when that caller left or for the fill.
type dial struct {
	owner   *waiter
	fill    bool
	ended   bool // by endStaleLocked
	started time.Time
	cancel  context.CancelFunc
	limit   *time.Timer
}

// Connect returns a ready connection, or waits for one to be opened. A
// caller gets the error of its own sign-in and of no other.
func (c *readyConnector) Connect(ctx context.Context) (driver.Conn, error) {
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, errReadyClosed
		}
		n := len(c.ready)
		if n == 0 {
			break
		}
		got := c.ready[n-1]
		c.ready = c.ready[:n-1]
		c.mu.Unlock()
		if c.usable(ctx, got) {
			return got.conn, nil
		}
		_ = got.conn.Close()
		if err := ctx.Err(); err != nil {
			return nil, err //nolint:wrapcheck // as database/sql returns it
		}
	}
	w := &waiter{got: make(chan answer, 1)}
	c.waiters = append(c.waiters, w)
	c.serveLocked() //nolint:contextcheck // a sign-in belongs to the pool and outlives its caller
	c.mu.Unlock()
	select {
	case a := <-w.got:
		return a.conn.conn, a.err
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if i := slices.Index(c.waiters, w); i >= 0 {
		c.leaveLocked(i)
	} else if a := <-w.got; a.err == nil {
		c.putLocked(a.conn)
	}
	return nil, fmt.Errorf("postgres: wait for a connection: %w", ctx.Err())
}

// usable reports whether got may be handed over: within its lifetime, and
// answering a ping unless it became ready just now.
func (c *readyConnector) usable(ctx context.Context, got readyConn) bool {
	if c.lifetime > 0 && time.Since(got.opened) > c.lifetime {
		return false
	}
	if time.Since(got.since) <= pingAfter {
		return true
	}
	p, ok := got.conn.(driver.Pinger)
	if !ok {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, pingLimit)
	defer cancel()
	return p.Ping(ctx) == nil
}

// putLocked gives a connection to the longest waiting caller, or keeps it
// ready. After Close it closes it.
func (c *readyConnector) putLocked(conn readyConn) {
	if c.closed {
		c.closeLocked(conn)
		return
	}
	if len(c.waiters) > 0 {
		c.leaveLocked(0).got <- answer{conn: conn}
		return
	}
	conn.since = time.Now()
	c.ready = append(c.ready, conn)
}

// leaveLocked takes the waiter at i out. Its sign-in goes on without it, for
// the next caller.
func (c *readyConnector) leaveLocked(i int) *waiter {
	w := c.waiters[i]
	c.waiters = slices.Delete(c.waiters, i, i+1)
	if w.own != nil {
		w.own.owner = nil
		c.limitLocked(w.own)
		w.own = nil
	}
	return w
}

func (c *readyConnector) limitLocked(d *dial) {
	if c.limit > 0 {
		d.limit = time.AfterFunc(c.limit, d.cancel)
	}
}

// serveLocked starts a sign-in for each waiter that has none and that no
// unclaimed one will serve, while there is room. A stale one does not count.
// Without room it may end one of those, whose end comes back here.
//
// No waiter is forgotten: without room OpenConnections + spare − waiting is at
// least most, and OpenConnections is at most that, so as many connections as
// there are waiters are signing in or closing, and the end of each comes back.
func (c *readyConnector) serveLocked() {
	unclaimed := 0
	for d := range c.dials {
		if d.owner == nil && time.Since(d.started) <= staleAfter {
			unclaimed++
		}
	}
	for _, w := range c.waiters {
		if w.own != nil {
			continue
		}
		if unclaimed > 0 {
			unclaimed--
			continue
		}
		if !c.roomLocked() {
			c.endStaleLocked()
			return
		}
		c.dialLocked(&dial{owner: w})
	}
}

// endStaleLocked ends one stale sign-in, as a probe whether a new one fares
// better, and no other for staleAfter. Where every sign-in is that slow the
// rest must come to their end, or none ever would. So it takes the youngest
// and never the last one: the oldest always runs on, to its own end or its
// limit.
func (c *readyConnector) endStaleLocked() {
	if time.Since(c.probed) < staleAfter {
		return
	}
	var youngest *dial
	stale := 0
	for d := range c.dials {
		if d.owner != nil || d.ended || time.Since(d.started) <= staleAfter {
			continue
		}
		stale++
		if youngest == nil || d.started.After(youngest.started) {
			youngest = d
		}
	}
	if stale < 2 {
		return
	}
	c.probed = time.Now()
	youngest.ended = true
	youngest.cancel()
}

// openLocked is OpenConnections + spare − waiting: no less than the
// connections open or being opened.
func (c *readyConnector) openLocked() int {
	return c.db.Stats().OpenConnections + len(c.ready) + len(c.dials) + c.closing - len(c.waiters)
}

// roomLocked reports whether one more sign-in keeps the limit.
func (c *readyConnector) roomLocked() bool { return c.openLocked() < c.most }

// dialLocked starts the sign-in d. The caller has asked roomLocked under the
// same hold of mu.
func (c *readyConnector) dialLocked(d *dial) {
	ctx, cancel := context.WithCancel(c.ctx)
	d.cancel, d.started = cancel, time.Now()
	if d.owner != nil {
		d.owner.own = d
	} else {
		c.limitLocked(d)
	}
	c.dials[d] = struct{}{}
	go func() {
		defer cancel()
		conn, err := c.signIn(ctx, func() { c.opened.Add(-1) })
		c.dialed(d, conn, err) //nolint:contextcheck // a sign-in belongs to the pool and outlives its caller
	}()
}

// dialed takes the result of d.
func (c *readyConnector) dialed(d *dial, conn driver.Conn, err error) {
	c.mu.Lock()
	report := c.settleLocked(d, conn, err)
	open := c.openLocked()
	c.mu.Unlock()
	if report {
		c.log.Warn("cannot keep the configured number of PostgreSQL connections open; still trying",
			"open", open, "wanted", c.keep, "reason", signInFailure(err))
	}
	c.wakeKeeper()
}

// settleLocked reports whether the failure of d is to be logged.
func (c *readyConnector) settleLocked(d *dial, conn driver.Conn, err error) bool {
	delete(c.dials, d)
	if d.limit != nil {
		d.limit.Stop()
	}
	owner := d.owner
	if owner != nil {
		owner.own = nil
	}
	report := false
	switch {
	case err == nil:
		c.opened.Add(1)
		c.proven = true
		c.pause, c.retryAt = 0, time.Time{}
		c.putLocked(readyConn{conn: conn, opened: time.Now()})
	case c.closed:
	case owner != nil:
		c.leaveLocked(slices.Index(c.waiters, owner)).got <- answer{err: err}
	case d.fill:
		report = c.fillFailedLocked()
	}
	if !c.closed {
		c.serveLocked()
	}
	return report
}

func (c *readyConnector) fillFailedLocked() bool {
	now := time.Now()
	c.pause = min(max(2*c.pause, firstPause), maxPause)
	c.retryAt = now.Add(c.pause)
	if now.Sub(c.logged) < logPeriod {
		return false
	}
	c.logged = now
	return true
}

// signInFailure says why a sign-in failed without what pgx's own text has:
// the address, the database and the user.
func signInFailure(err error) string {
	var pg *pgconn.PgError
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.As(err, &pg):
		return "SQLSTATE " + pg.Code
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), pgconn.Timeout(err):
		return "no answer in time"
	case errors.As(err, &dns):
		return "the host name does not resolve"
	case errors.As(err, &op) && op.Err != nil:
		return op.Err.Error()
	}
	return "the sign-in failed"
}

func (c *readyConnector) wakeKeeper() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// run is the keeper: it opens connections up to keep and closes the ready
// ones that have served their time, until Close.
func (c *readyConnector) run(ctx context.Context) {
	tick := time.NewTicker(keepPeriod)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-c.wake:
		}
		c.mu.Lock()
		if !c.closed {
			c.serveLocked() //nolint:contextcheck // a sign-in belongs to the pool and outlives its caller
			c.retireLocked(time.Now())
			c.fillLocked(time.Now()) //nolint:contextcheck // a sign-in belongs to the pool and outlives its caller
		}
		c.mu.Unlock()
	}
}

// fillLocked starts sign-ins while fewer than keep connections are open. The
// first connection comes from a caller, so that a start needs one free slot
// and fails for that caller's own reason.
func (c *readyConnector) fillLocked(now time.Time) {
	if !c.proven || now.Before(c.retryAt) {
		return
	}
	running := 0
	for d := range c.dials {
		if d.fill {
			running++
		}
	}
	// keep ≤ most, so below keep there is room.
	for ; running < fillWidth && c.openLocked() < c.keep; running++ {
		c.dialLocked(&dial{fill: true})
	}
}

// retireLocked closes the ready connections that are past their lifetime, and
// the longest ready one when it is a surplus one that lay idle for idleTime.
func (c *readyConnector) retireLocked(now time.Time) {
	kept := c.ready[:0]
	for _, r := range c.ready {
		if c.lifetime > 0 && now.Sub(r.opened) > c.lifetime {
			c.closeLocked(r)
		} else {
			kept = append(kept, r)
		}
	}
	clear(c.ready[len(kept):])
	c.ready = kept
	// Those closing are on their way out and make no surplus.
	if len(kept) > 0 && c.idleTime > 0 && c.openLocked()-c.closing > c.keep && now.Sub(kept[0].since) > c.idleTime {
		oldest := kept[0]
		c.ready = slices.Delete(c.ready, 0, 1)
		c.closeLocked(oldest)
	}
}

// closeLocked closes conn outside mu. It counts until it is closed.
func (c *readyConnector) closeLocked(conn readyConn) {
	c.closing++
	go func() {
		_ = conn.conn.Close()
		c.mu.Lock()
		c.closing--
		c.mu.Unlock()
		c.wakeKeeper()
	}()
}

// Driver lets Stats find the connector: a sql.DB exposes its driver and not
// its connector.
func (c *readyConnector) Driver() driver.Driver { return readyDriver{Driver: c.driver, connector: c} }

// Close closes the ready connections and ends the sign-ins. database/sql
// calls it when the sql.DB closes, after its own idle connections; one in use
// closes when its user returns it, as without KeepReady.
func (c *readyConnector) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	ready := c.ready
	c.ready = nil
	for len(c.waiters) > 0 {
		c.leaveLocked(0).got <- answer{err: errReadyClosed}
	}
	c.mu.Unlock()
	c.stop()
	// Together, because a server that has gone silent can hold up each one.
	var closing sync.WaitGroup
	for _, r := range ready {
		closing.Go(func() { _ = r.conn.Close() })
	}
	closing.Wait()
	return nil
}

type readyDriver struct {
	driver.Driver
	connector *readyConnector
}

// Stats returns db.Stats() and, for a pool opened with KeepReady, counts the
// connections that are ready and not with database/sql yet as idle ones. Its
// OpenConnections is the connector's own count, of those open and those
// signing in, and not what the limit allows.
func Stats(db *sql.DB) sql.DBStats {
	d, ok := db.Driver().(readyDriver)
	if !ok {
		return db.Stats()
	}
	c := d.connector
	c.mu.Lock()
	defer c.mu.Unlock()
	s := db.Stats()
	s.Idle += len(c.ready)
	// Not database/sql's count plus the ready ones: that has a caller twice
	// which is about to take a ready one.
	s.OpenConnections = int(c.opened.Load()) + len(c.dials)
	return s
}
