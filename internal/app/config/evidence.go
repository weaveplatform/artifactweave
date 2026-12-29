package config

import "fmt"

// Evidence holds the trust configuration of evidence signatures (P23 owner
// decision 69). It is application configuration and not a stored setting, so
// that changing whom the server trusts takes a restart by an operator of the
// host, not a REST call.
type Evidence struct {
	// TrustedRootFile is the path of a file of Sigstore trusted roots: one
	// JSON document, or several one after another, each on its own line.
	// Empty configures no root, and then no certificate-signed bundle
	// verifies. The file is read once, at start; this package does not open
	// it, so config validate accepts a path that does not exist yet.
	TrustedRootFile string `yaml:"trusted_root_file"`
}

func setEvidence(e *Evidence, sub, key, value string) error {
	if sub == "trusted_root_file" {
		e.TrustedRootFile = value
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnknownKey, key)
}
