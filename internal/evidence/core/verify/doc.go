// Package verify decides, once and at upload, whether an evidence
// document's signature is one the administrator trusts.
//
// # Role
//
// evidence module, core layer. It turns a parsed document and the
// administrator's trust into the Verdict stored with the record; nothing
// else computes one.
//
// # Inputs
//
// A DSSE envelope or a Sigstore bundle from core/attest, the time of the
// decision, and what the administrator trusts: Keys, the access module's
// trusted keys found by alias; the trust roots of
// evidence.trusted_root_file; and the signer rules of
// evidence.trusted_signers, as SignerRule.
//
// # Outputs
//
// Judge, whose Envelope gives the verdict of a DSSE envelope and whose
// Bundle that of a Sigstore bundle. Signers, the signer rules ready to
// apply, which NewSigners checks: app's configuration refuses a start with
// the same check.
//
// # Invariants
//
//   - A verdict never refuses an upload: a signature that does not verify
//     is recorded with its reason (P23 rulings 59 and 61). Only a failure
//     to read the trusted keys is an error.
//   - There are two ways to a verified verdict and no third (P23 ruling
//     59): a signature that verifies against the trusted key its keyid
//     names, which records that key's fingerprint, and a certificate-signed
//     bundle that the trust roots verify and a signer rule matches, which
//     records the rule's name.
//   - When no signature of an envelope verifies, the verdict keeps the
//     reason and keyid of the signature that came furthest,
//     signature_mismatch before unsupported_key before unknown_key before
//     no_key_id, and of the first in the document among equals.
//   - A keyid is an alias, compared with case. The keyid of an RSA-PSS
//     signature, "<alias>;PS256", names the key under <alias> when no key
//     has the whole text as its alias.
//   - KeyAlias is what the document says, matched or not. It is never
//     evidence of trust: KeyFingerprint is.
//   - A bundle signed with a key is judged as an envelope whose signature
//     names the bundle's hint [I]. The trust roots play no part.
//   - A bundle with a certificate is unchecked with no_trust_root when no
//     trust root file is configured; invalid with signature_mismatch when
//     the certificate's key did not sign the envelope; invalid with
//     certificate_untrusted when no root vouches for the certificate, its
//     log entry or its signing time; and valid otherwise, with
//     signer_not_trusted unless a rule matches.
//   - The certificate's issuer and subject and the digest of the root that
//     verified it are recorded exactly when the certificate was verified.
//     An unverified certificate proves nothing about its signer.
//   - A rule's issuer is compared exactly. Its subject is compared exactly,
//     or by an RE2 expression anchored here to match the whole subject:
//     left unanchored it would accept the trusted subject as the query of a
//     URL at another host. The first matching rule in the list is the one
//     recorded.
//   - The time of the decision is recorded and plays no part in a check: a
//     certificate is judged at its proven signing time.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Keys and algorithms",
//     "Sigstore bundles" and "Artifactweave choices".
//   - Deviation DV-225: docs/implementation/deviations.md, "Security".
//   - https://github.com/weaveplatform/artifactweave/issues/2767
//   - https://github.com/weaveplatform/artifactweave/issues/2768
//
// # Status
//
// P23 EVD-01 (#2767): DSSE envelopes against trusted keys. P23 SIG-04
// (#2768): Sigstore bundles against trust roots and signer rules, and
// key-signed bundles against trusted keys.
//
// # Testing
//
//   - verify_test.go: TestUnitJudgeEnvelope, each reason, the order among
//     failing signatures, a verifying signature in any position and the
//     RSA-PSS keyid; TestUnitJudgeKeysFailure.
//   - bundle_test.go: TestUnitJudgeBundle, each row of the bundle verdict;
//     TestUnitJudgeKeySignedBundle; TestUnitSignerRules, the matching and
//     every refused rule.
package verify
