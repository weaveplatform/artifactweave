package config

import (
	"fmt"
	"strings"
)

// OutboundTLS selects the complete direct lists and CAs used in outbound TLS.
type OutboundTLS struct {
	CRLFiles       []string `yaml:"crl_files"`
	CRLIssuerFiles []string `yaml:"crl_issuer_files"`
}

func (o *OutboundTLS) set(sub, key, value string) error {
	var dst *[]string
	switch sub {
	case "crl_files":
		dst = &o.CRLFiles
	case "crl_issuer_files":
		dst = &o.CRLIssuerFiles
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	*dst = nil
	for entry := range strings.SplitSeq(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			*dst = append(*dst, entry)
		}
	}
	return nil
}
