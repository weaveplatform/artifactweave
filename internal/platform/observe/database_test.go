package observe_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
)

// stubConnector opens connections that do nothing, so the pool's own
// accounting is the only thing under test and the test needs no database on
// any OS.
type stubConnector struct{}

func (stubConnector) Connect(context.Context) (driver.Conn, error) { return stubConn{}, nil }
func (stubConnector) Driver() driver.Driver                        { return stubDriver{} }

type stubDriver struct{}

func (stubDriver) Open(string) (driver.Conn, error) { return stubConn{}, nil }

type stubConn struct{}

func (stubConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (stubConn) Close() error                        { return nil }
func (stubConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func TestUnitDatabaseMetrics(t *testing.T) {
	db := sql.OpenDB(stubConnector{})
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	db.SetMaxOpenConns(4)
	held, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	returned, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := returned.Close(); err != nil {
		t.Fatal(err)
	}
	stats := db.Stats()
	if stats.MaxOpenConnections != 4 || stats.InUse != 1 || stats.Idle != 1 {
		t.Fatalf("fixture pool: %+v, want maximum 4, one active and one idle connection", stats)
	}
	tel := observetest.New(t)
	observe.RegisterDatabase(tel.Meters().Meter(collectorScope), db.Stats)
	f := observetest.Collect(t, tel)
	for name, want := range map[string]int{
		"jfrt_db_connections_active_total":     stats.InUse,
		"jfrt_db_connections_idle_total":       stats.Idle,
		"jfrt_db_connections_max_active_total": stats.MaxOpenConnections,
	} {
		f.CheckValue(t, name, nil, float64(want))
		if got := f.Type(name); got != "gauge" {
			t.Errorf("%s: type %q, want gauge", name, got)
		}
	}
	for name, want := range map[string]float64{
		"artifactweave_db_connections_wait_total":                  float64(stats.WaitCount),
		"artifactweave_db_connections_wait_duration_seconds_total": stats.WaitDuration.Seconds(),
	} {
		f.CheckValue(t, name, nil, want)
		if got := f.Type(name); got != "counter" {
			t.Errorf("%s: type %q, want counter", name, got)
		}
	}
	if f.Has("jfrt_db_connections_min_idle_total") {
		t.Error("unsupported JFrog DB pool minimum-idle family")
	}
}
