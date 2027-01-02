package port

import "github.com/weaveplatform/artifactweave/internal/platform/tx"

// Store is every store the access module owns. All of them take part in
// the caller's unit of work (tx.Runner), and ReadTx gives an evaluation that
// only reads one state of them (tx.ReadRunner).
type Store interface {
	tx.Runner
	tx.ReadRunner
	Users() UserStore
	Groups() GroupStore
	Permissions() PermissionStore
	Tokens() TokenStore
	Keys() KeyStore
	BundleKeys() BundleKeyStore
	Projects() ProjectStore
	APIRestrictions() APIRestrictionStore
	Origins() OriginStore
	ExternalMemberships() ExternalMembershipStore
	ExternalSubjects() ExternalSubjectStore
	MFA() MFAStore
}
