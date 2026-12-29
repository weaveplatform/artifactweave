// Package attest parses signed evidence documents and checks their
// signatures: DSSE envelopes and the in-toto statements they carry.
//
// # Role
//
// evidence module, core layer. Pure code: it imports no adapter and no other
// module, serves no route and reads no store. The upload path of later
// tickets finds the key and decides trust; this package only says whether a
// document is well formed and whether a given public key made a given
// signature.
//
// # Inputs
//
//   - The bytes of a DSSE envelope (ParseEnvelope) and of its decoded
//     payload (ParseStatement).
//   - A public key the caller found: *rsa.PublicKey, *ecdsa.PublicKey or
//     ed25519.PublicKey (Envelope.Check).
//
// # Outputs
//
//   - Envelope, Signature, Statement, ResourceDescriptor and AttachmentRef,
//     for reading. The caller keeps the raw body; nothing here re-encodes a
//     document.
//   - PAE, the bytes a signature covers.
//   - Check: nil, ErrSignature or ErrUnsupportedKey.
//   - A refusal that matches kernel.ErrInvalid, whose text is the fault
//     alone.
//
// # Invariants
//
//   - Nothing is reported verified by default: Check returns nil only after
//     a standard library verification succeeded, and every key it has no
//     algorithm for is ErrUnsupportedKey.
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
//   - Unknown members are ignored. A refusal never holds a name or value
//     read from the document.
//   - No input makes a parser panic; nesting is bounded by encoding/json's
//     own limit.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Signed document", "Body
//     detection", "Keys and algorithms" and "Artifactweave choices".
//   - DSSE protocol:
//     https://github.com/secure-systems-lab/dsse/blob/master/protocol.md
//   - in-toto Statement v1:
//     https://github.com/in-toto/attestation/blob/main/spec/v1/statement.md
//   - github.com/jfrog/jfrog-cli-evidence: evidence/dsse/dsse.go,
//     evidence/cryptox/cryptox_rsa.go and
//     evidence/intoto/intoto_statement_v1.go, for what JFrog's client signs.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2764
//
// # Status
//
// Implemented P23: envelopes, statements and signature checks (SIG-01,
// #2764).
//
// # Testing
//
//   - attest_test.go: TestUnitEnvelopeVerifies (the DSSE test vector and
//     each key type and curve), TestUnitEnvelopeTampered,
//     TestUnitEnvelopeBase64, TestUnitAttestRefusals,
//     TestUnitEnvelopeAlgorithms and TestUnitStatementParses.
//   - fuzz_test.go: FuzzParseEnvelope and FuzzParseStatement.
package attest
