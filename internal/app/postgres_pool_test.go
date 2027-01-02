package app

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	pgdrv "github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// OpenStore sizes the PostgreSQL pool from the database section (#2061),
// and work past the bound queues on the pool instead of opening
// connections the server refuses: sixteen times the bound of concurrent
// statements and store writes all succeed, the pool never holds more than
// the bound, some of them waited for a connection, and the idle setting
// keeps every connection open afterwards rather than database/sql's two. Both
// hold for the pool of a command and for the server's, which keeps its
// connections ready (#2902).
func TestAccPostgresPoolQueuesPastItsBound(t *testing.T) {
	for name, serverLog := range map[string]*slog.Logger{"command": nil, "server": slog.New(slog.DiscardHandler)} {
		t.Run(name, func(t *testing.T) { testPoolBound(t, serverLog) })
	}
}

func testPoolBound(t *testing.T, serverLog *slog.Logger) {
	t.Helper()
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
	s, err := openStore(ctx, cfg, appsql.Options{Keyring: k}, serverLog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	db := s.DB()
	if got := pgdrv.Stats(db).MaxOpenConnections; got != bound {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, bound)
	}

	var peak atomic.Int64
	sampled := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			if n := int64(pgdrv.Stats(db).OpenConnections); n > peak.Load() {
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
	stats := pgdrv.Stats(db)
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

// A burst of requests is admitted while PostgreSQL signs nobody in, because
// the server's connections are open before the requests come. Without that,
// each request that finds no free connection signs in itself and is refused
// at its deadline (#2902). Other work holds all connections but one
// meanwhile, and with none left to open that alone proves that the pool was
// full. Nothing is timed: a sign-in hangs until the gate closes, and the
// deadline is only what such a request would wait for. A pool that is not full
// is not reported as such: its requests then show what it costs, a 503.
//
// With the database gone, admission cannot decide and still answers 503.
func TestAccAdmissionNeedsNoSignIn(t *testing.T) {
	const size, burst = 8, 64
	gate := sqltest.NewGate(t, sqltest.ScratchDSN(t, sqltest.PostgresDSN(t)))
	cfg := testConfig(t)
	cfg.Database.Driver, cfg.Database.DSN = "postgres", gate.DSN
	cfg.Database.MaxOpenConns, cfg.Database.MaxIdleConns = size, size
	store, err := openStore(t.Context(), cfg, appsql.Options{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db := store.DB()
	poolReady(db, size)
	w := newItemWorld(t, false, func(c *RouterConfig) {
		o := apilimit.Default()
		o.BudgetTimeout = 5 * time.Second // the most it may be
		if c.RequestLimits, err = apilimit.New(store, o, time.Now); err != nil {
			t.Fatal(err)
		}
	})
	server := httptest.NewServer(w.h)
	defer server.Close()
	client := loadClient{url: server.URL, password: "pw"}

	gate.Shut()
	hold, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	for range size - 1 {
		held, err := db.Conn(hold)
		if err != nil {
			break
		}
		defer held.Close()
	}
	answers := make(chan loadAnswer, burst)
	for range burst {
		go func() { answers <- client.send(t.Context(), http.MethodGet, loadVersion, "admin", "") }()
	}
	for range burst {
		if a := <-answers; a.err != nil || a.status != http.StatusOK {
			t.Errorf("request in the burst: %d %s %v, want 200", a.status, a.body, a.err)
		}
	}
	if s := pgdrv.Stats(db); s.OpenConnections != size {
		t.Errorf("connections after the burst: %+v, want %d open", s, size)
	}

	gate.Close()
	a := client.send(t.Context(), http.MethodGet, loadVersion, "admin", "")
	if a.err != nil || a.status != http.StatusServiceUnavailable || a.header.Get("Retry-After") != "1" {
		t.Errorf("request without a database: %d %v %s %v, want 503 with Retry-After 1", a.status, a.header, a.body, a.err)
	}
}

// waitReady waits until the pool behind db holds n idle connections.
func waitReady(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	if !poolReady(db, n) {
		t.Fatalf("pool not ready: %+v, want %d idle", pgdrv.Stats(db), n)
	}
}

// poolReady reports whether the pool behind db came to hold n idle
// connections within half a minute.
func poolReady(db *sql.DB, n int) bool {
	for deadline := time.Now().Add(30 * time.Second); pgdrv.Stats(db).Idle != n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}
