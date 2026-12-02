// Package signing signs release bundle manifests with detached OpenPGP
// signatures, verifies them against the trusted keys, and manages the bundle
// signing keys.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
//   - A bundle version and its frozen artifacts (core/model), which
//     Canonical turns into the manifest's bytes.
//   - Bundle signing keys through access/api.BundleSigningKeys, the private
//     half and stored passphrase unsealed by the access module (decisions
//     0017 and 0044), and a request's X-GPG-PASSPHRASE.
//   - A Verifier, which access/api.TrustedKeys satisfies, for Check.
//   - Key uploads in the wrapped or the flat form (Upload), and a
//     Propagator: EdgePropagator over federation/api.DistributionPeers and
//     federation/api.TrustedKeyPush, which the module binds (KEY-04).
//
// # Outputs
//
//   - Canonical and Digest: the manifest's canonical bytes (sorted keys,
//     artifacts by target path, properties by key, values sorted, compact
//     UTF-8) and their lower-case hex SHA-256, X-Checksum-Sha256's value.
//     The byte form is artifactweave's own [I].
//   - Sign: a detached, armoured OpenPGP signature over SHA-256; a
//     non-empty X-GPG-PASSPHRASE wins over the stored passphrase, and one
//     that does not unlock the key is kernel.ErrInvalid.
//   - SignJWS: the bundle's compact JWS over JWSClaims, RS256 for an RSA
//     key and EdDSA for an Ed25519 key, kid the alias [I].
//   - Check: verification through a Verifier; every refusal is
//     kernel.ErrInvalid.
//   - Keys: upload (both forms, the first key or set_as_default the
//     default, the propagation report), the default, read, list, rename,
//     delete, and Sign by alias or with the default key. Report and the
//     Status constants are the propagation report.
//   - Keys.Propagate and EdgePropagator: the public halves of one key
//     (alias) or every key (all wins) go to every edge in one push each,
//     at most eight at once; the report has one detail per edge and key,
//     SUCCESS, PARTIAL_SUCCESS or FAILURE overall (FAILURE with no edge),
//     NO_GPG_KEY_TO_PROPAGATE when no key matched, and a message naming
//     each failed edge's site and reason class (unreachable, refused,
//     conflict). With fail_on_propagation_failure an upload whose
//     propagation is not SUCCESS removes the key and answers 400 with the
//     report's message.
//
// # Invariants
//
//   - No error carries key material, a passphrase or a signature: refusal
//     texts are fixed, and the access module's are its reasons alone.
//   - Keys returns access's BundleSigningKey values, which never serialise
//     the private half or the passphrase; answers are built from the alias,
//     public half and flags.
//   - Propagation reads only the alias and public half of a key into
//     federation/api.PublicKey, which has no other field, and holds no
//     store transaction across a push (baseline rule 11). A push's cause
//     reaches the log; the report says its class.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 351.
//   - Plan:
//     docs/implementation/plan.md#p15-release-bundles-v1-and-distribution.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md,
//     "Signing" and "Signing keys".
//   - Research 17: docs/research/17-undocumented-shapes.md, section 5.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// P15: signing, verification and the key service (KEY-03), and edge
// propagation (KEY-04). The sign operation with the stored manifest (RB-05)
// is implemented by a later P15 ticket.
//
// # Testing
//
//   - TestUnitCanonicalManifest: the golden bytes, the same for any input
//     order, and the digest.
//   - TestUnitSignAndCheck, TestUnitSignPassphrase: sign and verify against
//     access's trusted keys; altered bytes, another key, no key; the
//     passphrase choice and that no error carries a secret.
//   - TestUnitSignJWS, TestUnitJWSKeyEd25519V6: header, claims and
//     verification with the public half for RSA and both Ed25519 encodings.
//   - TestUnitUploadNormalise, TestUnitKeysUpload,
//     TestUnitKeysUploadPropagator, TestUnitKeysRenameDeleteSign: the two
//     forms, defaults, refusals, the report with no edge and with a
//     propagator, rename, delete and signing by alias.
//   - TestUnitEdgePropagatorStatus, TestUnitEdgePropagatorNothingToSend,
//     TestUnitKeysPropagate: status aggregation, reason classes in the
//     message, the alias and all selection, no key, no edge, faults, and
//     that only public halves are pushed.
package signing
