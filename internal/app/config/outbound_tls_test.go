package config

import (
	"errors"
	"slices"
	"testing"
)

func TestUnitOutboundTLSPrecedence(t *testing.T) {
	file := writeFile(t, "outbound_tls:\n  crl_files: [file.crl]\n  crl_issuer_files: [file.pem]\n")
	env := envOf(map[string]string{"ARTIFACTWEAVE_OUTBOUND_TLS_CRL_FILES": "env.crl, b.crl", "ARTIFACTWEAVE_OUTBOUND_TLS_CRL_ISSUER_FILES": "env.pem"})
	cfg, err := Load(LoadOptions{File: file, Env: env})
	if err != nil || !slices.Equal(cfg.OutboundTLS.CRLFiles, []string{"env.crl", "b.crl"}) || !slices.Equal(cfg.OutboundTLS.CRLIssuerFiles, []string{"env.pem"}) {
		t.Fatal(cfg.OutboundTLS, err)
	}
	cfg, err = Load(LoadOptions{File: file, Env: env, Flags: map[string]string{"outbound_tls.crl_files": " flag.crl, ,", "outbound_tls.crl_issuer_files": "a.pem, b.pem"}})
	if err != nil || !slices.Equal(cfg.OutboundTLS.CRLFiles, []string{"flag.crl"}) || !slices.Equal(cfg.OutboundTLS.CRLIssuerFiles, []string{"a.pem", "b.pem"}) {
		t.Fatal(cfg.OutboundTLS, err)
	}
	if _, err = Load(LoadOptions{Flags: map[string]string{"outbound_tls.crl_issuer_files": "orphan.pem"}}); !errors.Is(err, ErrInvalidValue) {
		t.Fatal(err)
	}
	if _, err = Load(LoadOptions{File: writeFile(t, "outbound_tls:\n  unknown: true\n")}); !errors.Is(err, ErrUnknownKey) {
		t.Fatal(err)
	}
}
