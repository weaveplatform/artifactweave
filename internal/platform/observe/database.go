package observe

import (
	"context"
	"database/sql"

	"go.opentelemetry.io/otel/metric"
)

// RegisterDatabase registers on m the connection pool collectors over stats:
// the active, idle and maximum connection gauges and the wait count and wait
// duration counters, all read from stats at each collection. stats is
// sql.DB.Stats, or what stands in for it where the sql.DB does not keep every
// connection itself.
//
// It panics on a registration error, which means a duplicate or malformed
// instrument name: a programming error, never a runtime condition.
//
// OBS-04: Database connection pool.
func RegisterDatabase(m metric.Meter, stats func() sql.DBStats) {
	active := must(m.Int64ObservableGauge("jfrt_db_connections_active_total"))
	idle := must(m.Int64ObservableGauge("jfrt_db_connections_idle_total"))
	maximum := must(m.Int64ObservableGauge("jfrt_db_connections_max_active_total"))
	wait := must(m.Int64ObservableCounter("artifactweave.db.connections.wait"))
	waitTime := must(m.Float64ObservableCounter("artifactweave.db.connections.wait.duration", metric.WithUnit("s")))
	must(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		stats := stats()
		observer.ObserveInt64(active, int64(stats.InUse))
		observer.ObserveInt64(idle, int64(stats.Idle))
		observer.ObserveInt64(maximum, int64(stats.MaxOpenConnections))
		observer.ObserveInt64(wait, stats.WaitCount)
		observer.ObserveFloat64(waitTime, stats.WaitDuration.Seconds())
		return nil
	}, active, idle, maximum, wait, waitTime))
}
