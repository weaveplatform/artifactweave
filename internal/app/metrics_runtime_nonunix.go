//go:build !unix

package app

import "go.opentelemetry.io/otel/metric"

func registerProcessCPU(metric.Meter) {}
