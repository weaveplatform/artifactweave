package model

import "time"

// TrustedKey is a public key an administrator trusts
// (/api/security/keys/trusted): an OpenPGP key, which verifies release
// bundles, or an RSA, ECDSA or Ed25519 key in PEM, which evidence is signed
// with. Kid is server-assigned; the other derived fields are parsed from the
// key at upload.
//
// Type is GPG, RSA, ECDSA or Ed25519, as platform/keymaterial spells them.
// No store holds it: core/trusted derives it from PublicKey on every key it
// returns and clears it before a store call.
type TrustedKey struct {
	Kid         string
	Alias       string
	PublicKey   string
	Fingerprint string
	IssuedOn    time.Time
	IssuedBy    string
	ValidUntil  time.Time
	Type        string
}
