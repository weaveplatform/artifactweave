# 0017: Sealed columns and master key

Status: Accepted (2026-12-10)

Implementation status (2026-12-10): **implemented in P2 (Done 2026-10-13) and P8 (Done 2026-10-21)** ([Build status](../../implementation/plan.md#build-status)). The keyring and rotation cover sealed columns and encrypted Terraform backend state. The same sealing boundary covers [bundle signing keys](../../implementation/plan.md#p15-qualification-record) and [worker secrets](../../implementation/p17-qualification.md). P23 owns additional signing and key controls, P36 owns key-aware migration and recovery, and P38 owns external master-key sources and key integrations.

Checked against: Artifactory 7.161.32

## Context

The configuration holds secrets: remote repository passwords, sensitive custom HTTP
header values, proxy passwords, LDAP
manager passwords, mail server credentials, webhook secrets, key pair private keys and
passphrases, OIDC secrets and the token signing key. Since the enterprise products came
into scope it also holds the instance's peer private key
([0021](0021-peer-trust-and-sync-protocol.md)), the OpenPGP signing keys and passphrases
for release bundles ([0023](0023-release-bundles-and-distribution.md)), and worker secrets
([0026](0026-workers-runtime.md)). Artifactory returns masked or
encrypted values on read, and the Terraform providers compare what they read. The default
store is a SQLite file on disk. hostweave's decision 0014 defined a keyring with purpose
and row additional authenticated data.

## Decision

`internal/platform/crypt` ports hostweave's keyring: a master key from the application
configuration (file or environment variable), AES-GCM sealing with
a purpose string and the row identity as additional authenticated data, and key versions
so `artifactweave keys rotate` re-wraps every sealed column. Every secret listed above is
a sealed column when a keyring is configured. Explicitly unencrypted stores retain
plaintext secret columns until a keyring is configured and `keys rotate` runs.

External master-key sources, KMS and Vault integration belong to P38 and are not accepted
configuration today. The implemented keyring and rotation also cover encrypted Terraform
backend state blobs ([0041](0041-terraform-backend.md)); each future feature must use that
sealing boundary when it adds secrets. P23 owns signing/key controls, P36 owns key-aware
migration and recovery, and P38 owns operational key and certificate integrations, as
assigned in the [capability roadmap](../../implementation/capability-roadmap.md).

On read, each endpoint applies the masking rule the research records for it: repository
configuration returns the password field masked. Artifactory XML returns encrypted
password tokens; CFG-01 deliberately omits credentials instead of inventing portable
vendor ciphertext. The pinned proxy and mail provider readers retain the configured
Terraform password without reading it back (research 06), and so does
`artifactory_ldap_setting_v2` for the LDAP manager password, which no LDAP read or export
returns (research 05, "LDAP connections"). Sensitive repository headers
retain their identity and sensitivity with no value. Webhook secrets are redacted, key pair reads omit the
private key, the peer private key and the bundle signing keys are never returned by any
endpoint, and worker secrets are listed by name only. Pairing tokens are not stored: only
the hash of an unused token's nonce is kept until it is redeemed or expires.

NTLMv2 proxy authentication (#1835) consumes the same sealed proxy password and
HMAC source revision. It stores no additional password/hash/session columns and
retains no authentication packet in evidence. Domain/workstation or password changes
replace authenticated idle connections; active retrieval publication retains the
existing source-revision fence. SQLite and PostgreSQL tests verify sealed storage,
rotation, denial with stale credentials and a newly configured proxy identity.
Single-replication push (#1848) reads the same sealed password into its keyed transport
revision, together with the domain and workstation, and adds no stored material.

## Sensitive repository header checkpoint (#652)

[Sensitive header storage](../../implementation/repository-header-sealing.md) now keeps
values outside repository JSON, sealed against the repository/header identity. The artifacts
SQL baseline defines the secret table. Startup backfill converts unmarked documents atomically
per repository, and get/list joins reconstruct one consistent configuration snapshot. Rename/reorder,
masked update, removal, key rotation and source revision behavior are covered on both
SQL stores. The upgrade cleans live documents; it does not erase historical database
pages, WAL or backups. This checkpoint does not change the decision status.

## Rationale

A single-binary registry will often run with SQLite on a disk that is backed up and
copied; secrets in plaintext there are a release blocker. Reusing the hostweave design
keeps one audited implementation across the platform.

**Alternatives considered:**
- *Relying on disk encryption*: does not survive backups, exports or copies.
- *Environment-variable references only*: fine for GitOps input, but the API accepts
  literal secrets too.

## Constraints

- Losing the master key makes every sealed value unreadable; the operator guide covers
  key backup.
- Rotation keeps the previous key until every row is re-wrapped.

## Verification

- `TestUnitSealOpenRoundTrip` covers seal and unseal round trips. `TestUnitOpenRejects`
  and `TestUnitPurposeAndRowCannotBeShifted` cover wrong-key and tampered-AAD failures.
- `TestAccRotateKeys` and the SQLite and PostgreSQL `TestAccKeyRotation` tests cover
  rotation over populated stores. `TestAccSealedColumnsComplete` checks the sealed-column
  inventory.
- Masking tests per endpoint against the research table include `TestAccGetRepository`,
  `TestAccProxyPasswordDescriptorSQL`, `TestAccMailConfigurationSealedSQLAndCoherentReplacement`,
  `TestAccLDAPSettingsProviderShape`, `TestAccLDAPDescriptorSharesAccessConnections`,
  `TestUnitWebhookHandlerReadBytesNeverContainSecretValues`, `TestAccKeypairReadByNonAdmin`
  and `TestUnitBundleSigningRoundTrip`. `workers.feature` checks that worker secret listings
  retain names and omit values.

## References

- [06-system-configuration-and-descriptor](../06-system-configuration-and-descriptor.md)
- `weaveplatform/hostweave@main`, `docs/research/decisions/0014-secrets-provider-and-keyring.md`
