package app

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// OpenStore sizes the PostgreSQL pool from the database section (#2061),
// and work past the bound queues on the pool instead of opening
// connections the server refuses: sixteen times the bound of concurrent
// statements and store writes all succeed, the pool never holds more than
// the bound, some of them waited for a connection, and the idle setting
// keeps every connection open afterwards rather than database/sql's two.
func TestAccPostgresPoolQueuesPastItsBound(t *testing.T) {
	const bound, workers = 4, 64
	ctx := t.Context()
	cfg := config.Default()
	cfg.Database.Driver = "postgres"
	cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	cfg.Database.MaxOpenConns, cfg.Database.MaxIdleConns = bound, bound
	cfg.MasterKey = keyOne
	k, err := Keyring(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(ctx, cfg, appsql.Options{Keyring: k})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	db := s.DB()
	if got := db.Stats().MaxOpenConnections; got != bound {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, bound)
	}

	var peak atomic.Int64
	sampled := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			if n := int64(db.Stats().OpenConnections); n > peak.Load() {
				peak.Store(n)
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			// The sleep holds each connection long enough that the other
			// workers must wait for one.
			if _, err := db.ExecContext(ctx, "SELECT pg_sleep(0.05)"); err != nil {
				errs <- fmt.Errorf("worker %d sleep: %w", i, err)
				return
			}
			if err := s.Settings().Put(ctx, fmt.Sprintf("pool.%d", i), i); err != nil {
				errs <- fmt.Errorf("worker %d put: %w", i, err)
			}
		})
	}
	wg.Wait()
	close(stop)
	<-sampled
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	stats := db.Stats()
	if p := peak.Load(); p > bound || stats.OpenConnections > bound {
		t.Errorf("open connections peaked at %d (now %d), over the bound %d",
			p, stats.OpenConnections, bound)
	}
	if stats.WaitCount == 0 {
		t.Errorf("no statement waited for a connection: %+v", stats)
	}
	if stats.Idle != bound {
		t.Errorf("%d idle connections after the burst, want %d kept", stats.Idle, bound)
	}
	for i := range workers {
		var got int
		if err := s.Settings().Get(ctx, fmt.Sprintf("pool.%d", i), &got); err != nil || got != i {
			t.Fatalf("pool.%d = %d, %v", i, got, err)
		}
	}
}
