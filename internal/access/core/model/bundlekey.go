package model

import "time"

// BundleSigningKey is an OpenPGP key that signs release bundle manifests
// (decision 0023). It is stored apart from the SigningKey rows that sign
// access tokens, so making one the default never touches a token key. The
// private key and passphrase are sealed at rest and never serialised.
type BundleSigningKey struct {
	Alias       string
	PublicKey   string
	Fingerprint string
	PrivateKey  string `json:"-"`
	Passphrase  string `json:"-"`
	IsDefault   bool
	Created     time.Time
}
