// Package trusted keeps the public keys this instance trusts for verifying
// release bundle signatures (/artifactory/api/security/keys/trusted): it
// validates and parses an uploaded key, derives the fields the API reports,
// assigns its kid, and verifies a detached OpenPGP signature against every
// trusted key.
//
// # Role
//
// access module, core layer: the trusted key service. The trusted key
// handlers in access/adapters/http build a Service over the configured key
// store and call it; the module root binds the same Service as
// access/api.TrustedKeys, through which other modules add, list, remove and
// verify against trusted keys, so no other module parses keys. The package
// imports the standard library, the kernel, platform/keymaterial, go-crypto's
// openpgp and the module's core/model and core/port.
//
// # Inputs
//
//   - New: a port.KeyStore, which holds the trusted_keys table.
//   - An alias and the public key text, exactly as received: an armoured
//     OpenPGP public key, or an RSA public key in PEM, the two forms the
//     Terraform provider's validator admits (signingKeyMustBeGPGOrRSA).
//   - For Verify, a message and a detached, armoured OpenPGP signature.
//
// # Outputs
//
//   - model.TrustedKey rows in the key store, the key text byte-identical to
//     what was sent, because the provider writes the 201 body's key into its
//     state and a rewritten key would make the apply inconsistent.
//   - Derived fields: the fingerprint (the OpenPGP primary key's fingerprint
//     in lower-case hex, or for an RSA key the SHA-256 of its DER
//     SubjectPublicKeyInfo [I]), issued_by (the primary identity as
//     "Name <email>", empty for RSA), issued_on (the primary key's creation
//     time) and valid_until (its expiry, zero when it never expires).
//   - A kid of 16 random bytes in lower-case hex, stable for the key's life
//     [I]: JFrog documents only that it is opaque.
//   - AddBundleKey and RenameBundleKey (bundle_keys.go): a release bundle
//     signing key in port.BundleKeyStore (decision 0023), its alias
//     required, its public half one OpenPGP key and its private half, when
//     given, matching it; the fingerprint derived, and the first key made
//     the default in the same transaction. Their refusals are
//     kernel.ErrInvalid with a reason, not this package's Invalid.
//   - Errors: one wrapping kernel.ErrInvalid whose text is safe to answer
//     with (it never echoes key or signature material), kernel.ErrConflict
//     for a taken alias, and the store's kernel.ErrNotFound for an unknown
//     kid.
//
// # Invariants
//
//   - Only public material is accepted: every key is checked by
//     keymaterial.CheckPublic before it is parsed, so a private key or armour
//     with trailing private packets is refused, as is armour holding more
//     than one key, which would trust keys the caller never named.
//   - An RSA key is stored for parity but never verifies a bundle [I]:
//     bundle signatures are OpenPGP.
//   - Ensure is idempotent on (alias, fingerprint): repeating the same key
//     under the same alias stores one row and reports it unchanged.
//   - Ensure writes through port.KeyStore.EnsureTrustedKey, which never
//     fails on a taken alias, rather than catching a create's conflict: a
//     unique violation aborts a caller's PostgreSQL transaction, such as
//     KEY-04's edge receive, which ensures every pushed key in one (#2130).
//
// # References
//
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md,
//     "Trusted keys".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md (logic in
//     core, the contract in access/api).
//   - terraform-provider-artifactory 12.11.14,
//     resource_artifactory_distribution_public_key.go (the 201 body it reads
//     into state) and security.go (stripTabs and signingKeyMustBeGPGOrRSA).
//   - https://github.com/weaveplatform/artifactweave/issues/2080
//
// # Status
//
// Added in P15 by KEY-01 (#2080). KEY-04 (#2096) writes propagated keys
// through Ensure and DIST-03 (#2095) verifies received manifests through
// Verify. The admission and renaming of a release bundle signing key
// (bundle_keys.go) moved here from the module root (DRIFT-03f).
//
// # Testing
//
//   - TestUnitParse, TestUnitParseCertificate, TestUnitInvalid: derived
//     fields of an OpenPGP key with and without expiry and of an RSA key;
//     refusal of private, truncated, multi-key, certificate and empty input
//     without echoing it.
//   - TestUnitServiceAdd, TestUnitServiceEnsure, TestUnitServiceEnsureRace,
//     TestUnitServiceEnsureStoreFailure, TestUnitServiceDelete: storage,
//     conflicts, idempotence, an alias's key removed between the store's
//     insert and its read, and store and randomness failures over the
//     in-memory store. access/adapters/sql's
//     TestAccTrustedKeyEnsureRaceInsideTransaction races two Ensures inside
//     transactions on SQLite and PostgreSQL.
//   - TestUnitServiceVerify, TestUnitServiceVerifyReasons: good, altered,
//     untrusted, expired-key, expired-signature, revoked and no-key cases.
//   - bundle_keys_test.go: TestUnitAddBundleKey (the default, the stored
//     key, a taken alias), TestUnitAddBundleKeyRefuses (key material that
//     does not check, refused without quoting it),
//     TestUnitAddBundleKeyRollsBack and TestUnitRenameBundleKey.
package trusted
