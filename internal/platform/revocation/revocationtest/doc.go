// Package revocationtest provides disposable TLS chains and signed CRLs.
//
// # Role
//
// Test support for the platform layer and outbound TLS callers.
//
// # Inputs
//
// A testing.TB and the certificates a fixture's CRLs should revoke.
//
// # Outputs
//
// Generated CA keys, peer certificates, temporary files and a private TLS listener.
//
// # References
//
// RFC 5280; docs/implementation/remote-http-transport.md.
//
// # Status
//
// Implemented in P18 (SEC-06). Includes a reload between acquiring a connection and sending the request.
package revocationtest
