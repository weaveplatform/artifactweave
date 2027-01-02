package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// ErrDSNRequired is returned by OpenDB for an empty DSN.
var ErrDSNRequired = errors.New("postgres: dsn is required")

// ErrReadyBounds is returned by OpenDB for KeepReady without a bound on open
// connections or a number to keep.
var ErrReadyBounds = errors.New("postgres: a ready pool needs max open and max idle connections")

const uniqueViolation = "23505"

// Dialect is PostgreSQL's dialect.Dialect, with IsUniqueViolation: $1
// placeholders, and FOR UPDATE row locks inside transactions.
var Dialect = dialect.Dialect{
	Name:      "postgres",
	Dollar:    true,
	ForUpdate: "FOR UPDATE",
	// current_schema() is the first schema of the search_path, the one an
	// unqualified CREATE TABLE writes to, so a scratch schema selected in
	// the DSN sees only its own history table.
	Columns: "SELECT column_name FROM information_schema.columns " +
		"WHERE table_schema = current_schema() AND table_name = ?",
	IsUniqueViolation: IsUniqueViolation,
}

// IsUniqueViolation reports whether err is, or wraps, a PostgreSQL error with
// SQLSTATE 23505, unique_violation, which the SQL store turns into
// kernel.ErrConflict. Any other error reports false.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation
}

// Options configures OpenDB. Each zero value keeps the database/sql
// default, so a test pool opened with Options{} behaves as it always has;
// the server's own pool takes its bounds from the database section of the
// application configuration (#2061).
type Options struct {
	// MaxOpenConns bounds the pool; 0 keeps the database/sql default, no
	// bound. A caller past the bound waits for a connection to come back
	// rather than opening one the server may refuse.
	MaxOpenConns int
	// MaxIdleConns is how many idle connections the pool keeps; 0 keeps
	// the database/sql default of two. database/sql lowers it to
	// MaxOpenConns when that is smaller.
	MaxIdleConns int
	// ConnMaxLifetime recycles connections; 0 keeps them.
	ConnMaxLifetime time.Duration
	// ConnMaxIdleTime closes a connection idle that long; 0 keeps it.
	ConnMaxIdleTime time.Duration
	// KeepReady keeps MaxIdleConns connections open, so that a caller with a
	// short deadline does not pay for a sign-in. The first caller opens the
	// first one; the rest follow in the background, a few at a time, and as
	// many as the server has room for. ConnMaxIdleTime then hands back only
	// what is above that number. Both bounds must be set. For a server; a
	// command that runs one task has no use for it.
	KeepReady bool
	// Log receives a warning while KeepReady cannot open its connections, at
	// most one a minute and without the DSN; nil logs nothing.
	Log *slog.Logger
}

// OpenDB returns a pool over the PostgreSQL database that dsn names, through
// pgx's database/sql adapter, sized and recycled as o says. It returns
// ErrDSNRequired for an empty DSN, and pgx's parse error behind
// "postgres: parse dsn: " for one that pgx cannot parse. It does not wait for
// a connection, so a server that cannot be reached fails at the caller's first
// ping or statement, and it does not migrate or wrap the pool in a store; the
// caller closes the pool.
func OpenDB(dsn string, o Options) (*sql.DB, error) {
	if dsn == "" {
		return nil, ErrDSNRequired
	}
	if o.KeepReady {
		return openReady(dsn, o)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse dsn: %w", err)
	}
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(o.MaxOpenConns)
	if o.MaxIdleConns != 0 {
		// SetMaxIdleConns(0) would keep no idle connection at all, not
		// the default of two that Options{} promises.
		db.SetMaxIdleConns(o.MaxIdleConns)
	}
	db.SetConnMaxLifetime(o.ConnMaxLifetime)
	db.SetConnMaxIdleTime(o.ConnMaxIdleTime)
	return db, nil
}
