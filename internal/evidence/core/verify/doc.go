// Package verify decides, once and at upload, whether an evidence
// document's signature is one the administrator trusts.
//
// # Role
//
// evidence module, core layer. It turns a parsed document and the trusted
// keys into the Verdict stored with the record; nothing else computes one.
//
// # Inputs
//
// A DSSE envelope from core/attest, the time of the decision, and Keys,
// the access module's trusted keys found by alias.
//
// # Outputs
//
// Judge, whose Envelope gives the verdict of a DSSE envelope, and
// Unchecked, the verdict of a Sigstore bundle until SIG-04 (#2768) judges
// its certificate and signer.
//
// # Invariants
//
//   - A verdict never refuses an upload: a signature that does not verify
//     is recorded with its reason (P23 rulings 59 and 61). Only a failure
//     to read the trusted keys is an error.
//   - One signature that verifies against the trusted key its keyid names
//     is enough. The verdict then carries that key's fingerprint.
//   - When none verifies, the verdict keeps the reason and keyid of the
//     signature that came furthest, signature_mismatch before
//     unsupported_key before unknown_key before no_key_id, and of the first
//     in the document among equals.
//   - A keyid is an alias, compared with case. The keyid of an RSA-PSS
//     signature, "<alias>;PS256", names the key under <alias> when no key
//     has the whole text as its alias.
//   - KeyAlias is what the document says, matched or not. It is never
//     evidence of trust: KeyFingerprint is.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Keys and algorithms" and
//     "Artifactweave choices".
//   - https://github.com/weaveplatform/artifactweave/issues/2767
//
// # Status
//
// P23 EVD-01 (#2767): DSSE envelopes against trusted keys; bundles stored
// unchecked.
//
// # Testing
//
// verify_test.go: TestUnitJudgeEnvelope, each reason, the order among
// failing signatures, a verifying signature in any position and the
// RSA-PSS keyid; TestUnitJudgeKeysFailure; TestUnitUnchecked.
package verify
