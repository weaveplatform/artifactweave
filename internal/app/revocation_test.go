package app

import (
	"crypto/tls"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/config"
)

func TestUnitRevocationOffByDefault(t *testing.T) {
	s, err := loadRevocation(config.Default(), nil, nil)
	if err != nil || s.Enabled() {
		t.Fatal(s, err)
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if got := s.Apply(cfg, "peer"); got != cfg || got.VerifyConnection != nil {
		t.Fatal("disabled revocation changed TLS configuration")
	}
}
