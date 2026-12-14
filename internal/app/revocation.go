package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

func loadRevocation(cfg config.Config, meters metric.MeterProvider, log *slog.Logger) (*revocation.Set, error) {
	set, err := revocation.Load(revocation.Options{CRLFiles: cfg.OutboundTLS.CRLFiles, IssuerFiles: cfg.OutboundTLS.CRLIssuerFiles, Meters: meters, Log: log})
	if err != nil {
		return nil, fmt.Errorf("load outbound TLS revocation lists: %w", err)
	}
	return set, nil
}

func reloadRevocation(ctx context.Context, set *revocation.Set, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// The set records a redacted diagnostic and counter on refusal.
			_, _ = set.Reload()
		}
	}
}

func (rt *Runtime) startCRLReload(ctx context.Context, set *revocation.Set, interval time.Duration) {
	if set.Enabled() {
		rt.loops.Go(func() { reloadRevocation(ctx, set, interval) })
	}
}
