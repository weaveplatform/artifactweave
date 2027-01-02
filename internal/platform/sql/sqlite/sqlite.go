package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// ErrPathRequired is returned by OpenDB for an empty path.
var ErrPathRequired = errors.New("sqlite: path is required")

// Memory is the path that opens a private in-memory database, which lives as
// long as the pool that OpenDB returns for it.
const Memory = ":memory:"

// Dialect is SQLite's dialect.Dialect, with IsUniqueViolation and IsBusy: "?"
// placeholders, and no row-lock suffix, because IMMEDIATE transactions
// already serialise writers.
var Dialect = dialect.Dialect{
	Name: "sqlite",
	// The table-valued form of PRAGMA table_info, so the table name binds
	// as a parameter.
	Columns:           "SELECT name FROM pragma_table_info(?)",
	IsUniqueViolation: IsUniqueViolation,
	IsBusy:            IsBusy,
}

// IsUniqueViolation reports whether err is, or wraps, a SQLite unique or
// primary-key constraint failure, which the SQL store turns into
// kernel.ErrConflict. Any other error, another constraint failure included,
// reports false.
func IsUniqueViolation(err error) bool {
	var e *msqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	return e.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE ||
		e.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY
}

// IsBusy reports whether err is, or wraps, SQLITE_BUSY in any of its extended
// forms: a lock another connection held past the busy timeout.
func IsBusy(err error) bool {
	var e *msqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_BUSY
}

// Options configures DSN and OpenDB.
type Options struct {
	// BusyTimeout bounds lock waits; 10s when zero.
	BusyTimeout time.Duration
}

// DSN returns the modernc connection string that OpenDB opens for path: the
// busy timeout, 10s unless o sets one, WAL journaling, foreign keys,
// synchronous NORMAL and IMMEDIATE transactions.
func DSN(path string, o Options) string {
	if o.BusyTimeout <= 0 {
		o.BusyTimeout = 10 * time.Second
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout("+strconv.FormatInt(o.BusyTimeout.Milliseconds(), 10)+")")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Set("_txlock", "immediate")
	// The input is a filesystem path, not URI syntax. Quoting also keeps a
	// literal percent escape from naming a different file. A leading // must
	// remain path bytes rather than becoming a URI authority.
	encoded := (&url.URL{Path: path}).EscapedPath()
	if strings.HasPrefix(encoded, "//") {
		encoded = "%2F" + encoded[1:]
	}
	return "file:" + encoded + "?" + q.Encode()
}

// OpenDB returns a pool over the SQLite database at path, through the
// "sqlite" driver that modernc.org/sqlite registers, with the settings of
// DSN. It does not connect: the pool's first connection creates a missing
// database file, and a path that cannot be opened fails there. Memory opens a
// private in-memory database on one connection that the pool never closes
// for age or idleness, because each connection to ":memory:" sees its own
// empty database. A file pool keeps up to IdleConns connections open between
// statements, for IdleTime. OpenDB returns ErrPathRequired for an empty path. It does
// not ping, migrate or wrap the pool in a store; the caller closes the pool.
func OpenDB(path string, o Options) (*sql.DB, error) {
	if path == "" {
		return nil, ErrPathRequired
	}
	db, err := sql.Open("sqlite", DSN(path, o))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	if path == Memory {
		db.SetMaxOpenConns(1)
		db.SetConnMaxIdleTime(0)
		db.SetConnMaxLifetime(0)
		return db, nil
	}
	db.SetMaxIdleConns(IdleConns)
	db.SetConnMaxIdleTime(IdleTime)
	return db, nil
}

// IdleConns is how many connections a file pool keeps open between
// statements, and IdleTime how long an unused one stays open. database/sql
// keeps two by default, so every burst of more than two statements closed
// the rest on return and the next burst reopened them. Opening a connection
// parses the whole schema, about 1.3 ms here, and opens on one process do
// not overlap: 32 at once all finish after about 40 ms. On a loaded runner
// a read that needed a new connection, such as the API restriction lookup
// with its 500 ms deadline, waited for every other open in flight (issue
// 2066). 64 is half the 128 requests the API admission lets a process serve
// at once (apilimit.Default), most of which hold a connection for part of
// their life only. Past it the pool still opens more rather than wait,
// because a cap on open connections would queue reads behind writers
// waiting out the busy timeout. IdleTime gives a burst's surplus back after
// a quiet spell, when reopening delays no one.
const (
	IdleConns = 64
	IdleTime  = 5 * time.Minute
)
