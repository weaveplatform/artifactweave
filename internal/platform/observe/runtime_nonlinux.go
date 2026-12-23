//go:build !linux

package observe

import "go.opentelemetry.io/otel/metric"

func registerLinuxProcess(metric.Meter) {}
