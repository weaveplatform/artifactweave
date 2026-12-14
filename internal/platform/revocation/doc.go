// Package revocation checks locally configured certificate revocation lists
// after the TLS client has verified its peer.
//
// # Role
//
// Shared platform layer for outbound TLS clients.
//
// # Inputs
//
// Operator-supplied issuer certificates and complete direct CRLs, in PEM or DER.
//
// # Outputs
//
// A handshake passes when one verified chain passes every configured check.
//
// # Invariants
//
// A restart forgets previously seen CRL numbers. Certificates of unconfigured
// issuers are unchecked: a root CRL alone checks its intermediates, not their
// leaves. A certificate trusted as an anchor is never checked.
//
// # References
//
// RFC 5280 sections 5 and 6.3; docs/implementation/remote-http-transport.md.
//
// # Status
//
// Implemented in P18 (SEC-06). Stale issuers and distinct reload failures
// have separate hourly error limits, including within a single PEM bundle.
// A blocked pool cannot delay publication to the other subscribers.
package revocation
