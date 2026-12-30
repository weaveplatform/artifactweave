// Package attesttest builds Sigstore bundles and the trust roots that
// verify them, for tests of the evidence module and of the server.
//
// # Role
//
// evidence module, test support for core/attest. Only tests import it.
//
// # Inputs
//
// A Spec per bundle: the certificate authority that issues the signing
// certificate, the identity in it, the statement, the signing time and
// which proofs the bundle carries, or the hint of a key-signed bundle.
//
// # Outputs
//
//   - Services: a transparency log and a timestamp authority, and the
//     bundles built against them, as protobuf or as the JSON a client
//     uploads.
//   - Authority: a certificate authority, with a certificate transparency
//     log on request, and its trusted root document on one line.
//
// # Invariants
//
//   - Nothing here reaches a network: every key, certificate, log entry
//     and timestamp is made in memory.
//   - A fixture that cannot be built panics. It is a fault of the test,
//     never an outcome of the code under test.
//   - A subject that parses as a URI is a URI name in the certificate, and
//     any other an e-mail name, as the public certificate authority has
//     them.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Sigstore bundles".
//   - https://github.com/weaveplatform/artifactweave/issues/2766
//   - https://github.com/weaveplatform/artifactweave/issues/2768
//
// # Status
//
// P23 SIG-03 (#2766) wrote the fixtures inside core/attest's tests; SIG-04
// (#2768) moved them here for core/verify, core/service, the module and
// test/server/evidence, and added the signer identity and the signing key
// to Spec.
//
// # Testing
//
// It has no tests of its own: core/attest's bundle_test.go verifies what
// it builds against the library.
package attesttest
