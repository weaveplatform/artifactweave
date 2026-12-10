// Command tls-front supplies HTTPS to the release smoke list's native Go client.
//
// # Role
//
// A loopback TLS relay connects go mod download to the release image's HTTP port.
//
// # Inputs
//
// Listen port, backend address, PEM certificate and key, and ready-marker path.
//
// # Outputs
//
// The listener's address in the ready marker and unchanged application bytes in
// both directions. No request or response bytes are logged.
//
// # References
//
// docs/testing/ci.md, Release smoke list (SMK-08).
//
// # Status
//
// Implemented in P18 (issue 2359).
package main
