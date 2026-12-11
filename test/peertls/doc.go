// Package peertls supplies a disposable loopback certificate for local peer fixtures.
//
// # Role
//
// The multiprocess peer suite and Terraform federation fixtures use the same
// certificate profile for HTTPS connections to their loopback ingress.
//
// # Inputs
//
// Each invocation obtains a fresh signing key from the system random source.
//
// # Outputs
//
// The server receives a TLS certificate and its private key. Clients receive
// only the public certificate, limited to the IPv4 loopback address.
//
// # References
//
// Decision 0021 and issue 2387.
//
// # Status
//
// SEC-08 exercises the production verifier with an explicitly trusted fixture certificate.
package peertls
