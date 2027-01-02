package config

import (
	"fmt"
	"time"
)

// The PostgreSQL pool's defaults (#2061). PostgreSQL's default
// max_connections is 100, three of them reserved for superusers
// (superuser_reserved_connections), so 97 are left for ordinary roles. 25
// per process lets three replicas share a default server (75) and leaves
// room for `artifactweave migrate`, `keys rotate`, monitoring and a
// psql session. A process needs far fewer than its 128 request permits:
// most requests hold a connection for one statement or one short
// transaction, and a request past the bound waits for a connection to come
// back instead of being refused by the server. The server keeps as many ready
// as it may open, so that no request pays for a sign-in within its admission
// deadline (#2902); the idle timeout matters once max_idle_conns is lowered.
const (
	DefaultDatabaseMaxOpenConns    = 25
	DefaultDatabaseMaxIdleConns    = DefaultDatabaseMaxOpenConns
	DefaultDatabaseConnMaxIdleTime = 5 * time.Minute
)

// Database selects the metadata store and, for PostgreSQL, sizes its
// connection pool. SQLite ignores the pool settings: its driver keeps its
// own single-writer pool.
type Database struct {
	Driver string `yaml:"driver"`
	DSN    string `yaml:"dsn"`
	// MaxOpenConns bounds the PostgreSQL pool of one process; past it a
	// statement waits for a connection, within its request's deadline.
	MaxOpenConns int `yaml:"max_open_conns"`
	// MaxIdleConns is how many connections the server keeps open, which it
	// opens in the background. It counts as MaxOpenConns when that is
	// smaller, so lowering max_open_conns alone is enough.
	MaxIdleConns int `yaml:"max_idle_conns"`
	// ConnMaxLifetime replaces a connection that old; 0 keeps connections
	// for as long as they work.
	ConnMaxLifetime time.Duration `yaml:"conn_max_lifetime"`
	// ConnMaxIdleTime closes a connection idle that long where MaxIdleConns
	// is below MaxOpenConns; 0 keeps it. database/sql then also closes some
	// below MaxIdleConns, which the server opens again in the background.
	ConnMaxIdleTime time.Duration `yaml:"conn_max_idle_time"`
}

// setDatabase assigns one key under database; sub is the key without that
// prefix.
func setDatabase(d *Database, sub, key, value string) error {
	switch sub {
	case "driver":
		d.Driver = value
	case "dsn":
		d.DSN = value
	case "max_open_conns":
		return setInt(&d.MaxOpenConns, key, value)
	case "max_idle_conns":
		return setInt(&d.MaxIdleConns, key, value)
	case "conn_max_lifetime":
		return setDuration(&d.ConnMaxLifetime, key, value)
	case "conn_max_idle_time":
		return setDuration(&d.ConnMaxIdleTime, key, value)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	return nil
}

// validate checks the driver and the pool. The pool is checked whatever
// the driver, so a file that switches to postgres later is already valid.
// database/sql reads a zero max_open_conns as no bound, the failure this
// setting exists to prevent, and a zero max_idle_conns as no idle
// connection, which reconnects on every statement; neither is accepted.
func (d Database) validate() []error {
	var errs []error
	switch d.Driver {
	case "sqlite":
	case "postgres":
		if d.DSN == "" {
			errs = append(errs, ErrMissingDSN)
		}
	default:
		errs = append(errs, fmt.Errorf("%w: %q", ErrUnknownDriver, d.Driver))
	}
	if d.MaxOpenConns < 1 || d.MaxIdleConns < 1 {
		errs = append(errs, fmt.Errorf(
			"%w: database.max_open_conns %d and database.max_idle_conns %d must be at least 1",
			ErrInvalidValue, d.MaxOpenConns, d.MaxIdleConns))
	}
	if d.ConnMaxLifetime < 0 || d.ConnMaxIdleTime < 0 {
		errs = append(errs, fmt.Errorf(
			"%w: database.conn_max_lifetime and database.conn_max_idle_time must not be negative",
			ErrInvalidValue))
	}
	return errs
}
