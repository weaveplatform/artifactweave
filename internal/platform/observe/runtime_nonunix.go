//go:build !unix

package observe

import "go.opentelemetry.io/otel/metric"

func registerProcessCPU(metric.Meter) {}
