package app

import (
	"context"
	"database/sql"

	"go.opentelemetry.io/otel/metric"
)

// OBS-04: Database connection pool.
func registerDatabaseMetrics(m metric.Meter, db *sql.DB) {
	active := appMetric(m.Int64ObservableGauge("jfrt_db_connections_active_total"))
	idle := appMetric(m.Int64ObservableGauge("jfrt_db_connections_idle_total"))
	maximum := appMetric(m.Int64ObservableGauge("jfrt_db_connections_max_active_total"))
	wait := appMetric(m.Int64ObservableCounter("artifactweave.db.connections.wait"))
	waitTime := appMetric(m.Float64ObservableCounter("artifactweave.db.connections.wait.duration", metric.WithUnit("s")))
	appMetric(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		stats := db.Stats()
		observer.ObserveInt64(active, int64(stats.InUse))
		observer.ObserveInt64(idle, int64(stats.Idle))
		observer.ObserveInt64(maximum, int64(stats.MaxOpenConnections))
		observer.ObserveInt64(wait, stats.WaitCount)
		observer.ObserveFloat64(waitTime, stats.WaitDuration.Seconds())
		return nil
	}, active, idle, maximum, wait, waitTime))
}
