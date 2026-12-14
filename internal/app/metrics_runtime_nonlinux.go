//go:build !linux

package app

import "go.opentelemetry.io/otel/metric"

func registerLinuxProcessMetrics(metric.Meter) {}
