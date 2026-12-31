// Package bundlev2 builds and signs the statement of a release bundle v2
// version, and verifies a signed one.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
//   - NewStatement takes a version (core/model.Version), its files in
//     subject order, its sources and its filters. ParseStatement takes the
//     payload of an envelope.
//   - Signer reads key pairs through access/api.Keys and creates the
//     default pair, default-lifecycle-key, through access/api.KeypairEnsurer.
//     Its InTx is the store's own probe for a transaction, which the ports
//     cannot give.
//   - Verify takes the bytes of an envelope and access/api.TrustedKeys.
//
// # Outputs
//
//   - Statement: the in-toto Statement v1 with the release bundle
//     predicate, as research 47 captured it. Encode writes it compactly with
//     its members in the captured order, so two instances write equal bytes
//     for equal input; ParseStatement reads it back field for field.
//     Documents lists the build-info documents its BUILDS sources name, at
//     builds/<build repository>/<name>/<number>-<started millis>.json: the
//     statement is the only durable list of them.
//   - Signer.Resolve: the name of the pair that would sign, after checking
//     that it can; it creates nothing. Signer.Prepare: the same, creating
//     the default pair (RSA 2048) on first use; it refuses a context that
//     carries a transaction. Signer.Seal: the DSSE envelope stored as
//     release-bundle.json.evd, one signature over the pre-authentication
//     encoding of the statement, RSASSA-PKCS1-v1_5 with SHA-256 for an RSA
//     pair and an ASCII-armoured detached OpenPGP signature for a GPG one;
//     keyid is the pair's name. It reads the pair and creates none.
//   - Refusals, as httpkit/apierror errors: 404 "Key-pair <name> not found";
//     400 for a pair that is neither RSA nor GPG, for an expired GPG key and
//     for a pair whose stored key does not sign. Each names the pair alone.
//   - Verify: the key name and the statement of an envelope whose one
//     signature the trusted key stored under its keyid made; anything else
//     matches kernel.ErrInvalid.
//
// # Invariants
//
//   - No private key, passphrase or error text of a signing library leaves
//     Signer, in a value, an error or a log line.
//   - Verify lets the trusted key decide the algorithm; keyid only finds
//     the key. A trusted key of no known type verifies nothing.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan: docs/implementation/plan.md#p24-lifecycle-and-release-bundles-v2.
//   - Research 47: docs/research/47-release-lifecycle.md, "What a version
//     is" and "Signing"; its "Artifactweave choices" hold what was not
//     captured.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//   - Decision 0046: docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//
// # Status
//
// P24 RB-01 (#2839): the statement, Signer and Verify. No operation creates
// a version yet: RB-02 (#2840) is the first caller of Prepare and Seal, and
// DST-02a (#2850) of Verify.
//
// # Testing
//
// statement_test.go: TestUnitBundleV2StatementMatchesCapture holds the
// encoded bytes to testdata/statement-artifacts.json, which is the example
// of research 47 with three substitutions, and to
// testdata/statement-builds.json; TestUnitBundleV2StatementRoundTrip and
// TestUnitBundleV2StatementDocuments. signer_test.go, over the access
// module's own key pairs in memory: TestUnitBundleV2SealRSAVerifies,
// TestUnitBundleV2SealGPGVerifies, TestUnitBundleV2SealWithDefaultPair and
// TestUnitBundleV2SealRefusals, which scans every refusal and the log for
// key material. verify_test.go: TestUnitBundleV2VerifyEnvelope.
// internal/app's TestAccDefaultLifecycleKeyCreatedOnce runs two concurrent
// first uses on SQLite and PostgreSQL.
package bundlev2
