package postgres

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	pgdrv "github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
)

// Options configures Open: the store's options, and the driver's, which Open
// passes on.
type Options struct {
	appsql.Options
	// MaxOpenConns bounds the pool; 0 keeps the database/sql default.
	MaxOpenConns int
	// MaxIdleConns is how many idle connections the pool keeps; 0 keeps
	// the database/sql default of two.
	MaxIdleConns int
	// ConnMaxLifetime recycles connections; 0 keeps them.
	ConnMaxLifetime time.Duration
	// ConnMaxIdleTime closes a connection idle that long; 0 keeps it.
	ConnMaxIdleTime time.Duration
	// KeepReady keeps MaxIdleConns connections open and Log receives a warning
	// while that fails, as the driver's options of those names say.
	KeepReady bool
	Log       *slog.Logger
}

// Open opens the composite store on the PostgreSQL database that dsn names:
// the driver's pool with o's pool settings, which appsql.Open pings, migrates
// unless o.SkipMigrate, wraps in the SQL store and closes on failure. The
// driver's errors, ErrDSNRequired among them, are returned as they are, and
// appsql.Open's behind "postgres: ".
func Open(ctx context.Context, dsn string, o Options) (*appsql.Store, error) {
	db, err := pgdrv.OpenDB(dsn, pgdrv.Options{ //nolint:contextcheck // the pool outlives ctx, which is for opening it
		MaxOpenConns:    o.MaxOpenConns,
		MaxIdleConns:    o.MaxIdleConns,
		ConnMaxLifetime: o.ConnMaxLifetime,
		ConnMaxIdleTime: o.ConnMaxIdleTime,
		KeepReady:       o.KeepReady,
		Log:             o.Log,
	})
	if err != nil {
		return nil, err
	}
	s, err := appsql.Open(ctx, db, pgdrv.Dialect, o.Options)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	return s, nil
}
