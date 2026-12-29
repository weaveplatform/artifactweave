// Package attest parses signed evidence documents and checks their
// signatures: DSSE envelopes, the in-toto statements they carry, and
// Sigstore bundles against trust roots.
//
// # Role
//
// evidence module, core layer. Pure code: it imports no adapter and no other
// module, serves no route, reads no store and no file, and makes no network
// call. The upload path of later tickets finds the key and decides trust;
// this package only says whether a document is well formed, whether a given
// public key made a given signature, and whether a given trust root vouches
// for a bundle and for which signer.
//
// # Inputs
//
//   - The bytes of a DSSE envelope (ParseEnvelope), of its decoded payload
//     (ParseStatement) and of a Sigstore bundle (IsBundle, ParseBundle).
//   - A public key the caller found: *rsa.PublicKey, *ecdsa.PublicKey or
//     ed25519.PublicKey (Envelope.Check).
//   - The bytes of a trust root file (LoadRoots): one Sigstore trusted root
//     JSON document, or several one after another, each on its own line.
//     app reads the file named by evidence.trusted_root_file once, at start.
//
// # Outputs
//
//   - Envelope, Signature, Statement, ResourceDescriptor and AttachmentRef,
//     for reading. The caller keeps the raw body; nothing here re-encodes a
//     document.
//   - PAE, the bytes a signature covers.
//   - Check: nil, ErrSignature or ErrUnsupportedKey.
//   - Bundle, with its Envelope and, for a bundle signed with a key, its
//     KeyHint.
//   - Roots, and Roots.Verify: the Signer (OIDC issuer, subject alternative
//     name and the digest of the root that verified the bundle),
//     ErrSignature or ErrCertificate.
//   - A refusal that matches kernel.ErrInvalid, whose text is the fault
//     alone. LoadRoots' error is for the administrator instead: it names the
//     line on which the faulty root starts and may quote the root.
//
// # Invariants
//
//   - Nothing is reported verified by default: Check returns nil only after
//     a standard library verification succeeded, and every key it has no
//     algorithm for is ErrUnsupportedKey. Verify returns a Signer only after
//     Check and the library both succeeded under one root; a nil Roots, a
//     zero Bundle and every error give ErrSignature or ErrCertificate and an
//     empty Signer.
//   - The key decides the algorithm, never the signature's key id. RSA is
//     PKCS#1 v1.5 or PSS with SHA-256; ECDSA is P-256 with SHA-256, P-384
//     with SHA-384 or P-521 with SHA-512, as ASN.1 DER; Ed25519 is plain. No
//     other pairing of curve and hash is tried.
//   - A signature is checked over the decoded payload bytes as received and
//     the envelope's payload type.
//   - A document is one JSON object without trailing data. A member repeated
//     at any level, or a member that differs from a known one only in case,
//     is refused: two parsers could otherwise read different subjects from
//     one signed document.
//   - payloadType is PayloadType; there is at least one signature; payload
//     and each sig are base64, standard or URL-safe, padded or not, and not
//     empty.
//   - A statement's _type starts with https://in-toto.io/Statement/, it has
//     exactly one subject with a digest whose names and values are not
//     empty, its predicateType is ASCII and not empty, and its predicate is
//     a JSON object.
//   - Unknown members of an envelope and a statement are ignored. A refusal
//     never holds a name or value read from the document.
//   - A bundle is read once, by the Sigstore library, which refuses members
//     it does not know. Its envelope is taken from that reading, so Check
//     and the library verify the same bytes. The envelope has exactly one
//     signature. A bundle without a DSSE envelope is refused, and so is one
//     signed with a key it gives no hint for.
//   - Each root verifies alone, in the file's order; roots are never merged,
//     so a certificate of one root cannot pass with the weaker proof of
//     another. A root that lists transparency logs demands a log entry, a
//     root that lists certificate transparency logs demands an embedded
//     certificate timestamp, and every root demands proof of the signing
//     time. A root with no certificate authority, or with neither a log nor
//     a timestamp authority, fails LoadRoots.
//   - A certificate's validity is judged at the proven signing time, never
//     at the current time.
//   - Verify applies no identity rule and binds no artifact: the caller
//     judges the Signer and the statement's subject.
//   - No root is fetched or refreshed. The library can fetch one; this
//     package calls none of the functions that do, and
//     TestUnitBundleVerificationIsOffline fails on a connection.
//   - No input makes a parser panic; nesting is bounded by encoding/json's
//     own limit.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Signed document", "Body
//     detection", "Keys and algorithms", "Sigstore bundles" and
//     "Artifactweave choices".
//   - DSSE protocol:
//     https://github.com/secure-systems-lab/dsse/blob/master/protocol.md
//   - in-toto Statement v1:
//     https://github.com/in-toto/attestation/blob/main/spec/v1/statement.md
//   - Sigstore verification, as github.com/sigstore/sigstore-go v1.4.2 does
//     it: https://github.com/sigstore/sigstore-go/blob/main/docs/verification.md
//     and its pkg/root, pkg/bundle and pkg/verify. The option and policy
//     names in bundle.go are that release's and have changed between
//     releases.
//   - github.com/jfrog/jfrog-cli-evidence: evidence/dsse/dsse.go,
//     evidence/cryptox/cryptox_rsa.go and
//     evidence/intoto/intoto_statement_v1.go, for what JFrog's client signs.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2764 and
//     https://github.com/weaveplatform/artifactweave/issues/2766
//
// # Status
//
// Implemented P23: envelopes, statements and signature checks (SIG-01,
// #2764); Sigstore bundles and trust roots (SIG-03, #2766). Signer rules and
// the call on upload follow in SIG-04 (#2768).
//
// # Testing
//
//   - attest_test.go: TestUnitEnvelopeVerifies (the DSSE test vector and
//     each key type and curve), TestUnitEnvelopeTampered,
//     TestUnitEnvelopeBase64, TestUnitAttestRefusals,
//     TestUnitEnvelopeAlgorithms and TestUnitStatementParses.
//   - bundle_test.go: TestUnitBundleVerifies, TestUnitBundleRefused,
//     TestUnitBundleSeveralRoots, TestUnitLoadRootsRefusals and
//     TestUnitBundleVerificationIsOffline. sigstore_test.go builds their
//     bundles and roots from a certificate authority and a certificate
//     transparency log of its own, with the library's test transparency log
//     and timestamp authority. testdata holds one real bundle and Sigstore's
//     public root, from the library's test data.
//   - fuzz_test.go: FuzzParseEnvelope, FuzzParseStatement and
//     FuzzParseBundle.
package attest
