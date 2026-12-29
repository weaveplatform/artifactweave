package app

import (
	"fmt"
	"log/slog"
	"os"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// evidenceTrustRootKey names the setting in every error about its file, so
// an operator reading a failed start knows which path to look at.
const evidenceTrustRootKey = "evidence.trusted_root_file"

// loadEvidenceRoots reads the trust root file once, at start. The roots are
// never refreshed and never fetched: an administrator replaces the file and
// restarts (P23 owner decision 69).
//
// An unset key gives no roots, under which no certificate-signed bundle
// verifies. A set key whose file is missing, empty or invalid is an error
// that stops the start: serving without the roots the operator asked for
// would store every bundle as unverified with nothing to say why.
func loadEvidenceRoots(cfg config.Config) (*attest.Roots, error) {
	path := cfg.Evidence.TrustedRootFile
	if path == "" {
		return nil, nil //nolint:nilnil // no roots is a valid configuration, and Roots.Verify takes a nil receiver
	}
	file, err := os.ReadFile(path) //nolint:gosec // the operator's own path, from application configuration
	if err != nil {
		return nil, fmt.Errorf("%s: %w", evidenceTrustRootKey, err)
	}
	roots, err := attest.LoadRoots(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", evidenceTrustRootKey, path, err)
	}
	return roots, nil
}

// loadTrustFiles loads what the configuration names by path and the server
// reads at start to decide whom it trusts: the evidence trust roots and the
// outbound TLS revocation lists. It is one call so that openRuntime, which
// is at its complexity limit, handles one failure for both. The roots come
// first: reading them has no effect to undo.
func loadTrustFiles(cfg config.Config, meters metric.MeterProvider, log *slog.Logger) (*revocation.Set, *attest.Roots, error) {
	roots, err := loadEvidenceRoots(cfg)
	if err != nil {
		return nil, nil, err
	}
	set, err := loadRevocation(cfg, meters, log)
	if err != nil {
		return nil, nil, err
	}
	return set, roots, nil
}
