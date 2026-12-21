// Package saml holds the access module's SAML identity-provider settings:
// the named settings that the Access SAML API and the descriptor's
// security.samlSettings block share, the instance-wide SAML switch, their
// validation, and the revisioned snapshot that SAML sign-in will read.
//
// Stored; sign-in arrives with SAML-02. Nothing in this package, or outside
// it, reads a setting's enable_integration or the general enable switch, and
// nothing signs anyone in or writes the internal password switch.
//
// # Role
//
// access module, core layer. The access HTTP adapter serves
// /access/api/v1/saml through Service, and the module root binds access/api's
// SAMLSettings, which the configuration descriptor applies through, over the
// same Service, so both surfaces store one document per setting. The package
// imports the standard library, the kernel, access/api, platform/configdoc and
// platform/tx. The protocol adapter of SAML-02 is access/adapters/saml, which
// a core package never imports (decision 0044, dependency rules).
//
// # Inputs
//
//   - Service: the configuration document port, a lookup of LDAP group
//     setting names, and for Snapshot the transaction runner and the
//     administration guard; optionally the clock and the source of random
//     revisions.
//   - accessapi.SAMLChange: the fields a request or descriptor entry sets.
//     Create and Replace take Defaults and the stored setting respectively
//     (the Access POST and PUT); Plan and Apply start from the stored
//     setting, field by field, or from Defaults for a new one (the
//     descriptor).
//
// # Outputs
//
//   - accessapi.SAMLSetting: a setting's effective fields. The certificate
//     is the identity provider's public certificate, returned verbatim.
//   - accessapi.SAMLGeneral: the instance switch; enabled until written.
//   - accessapi.SAMLResult: each descriptor change's outcome.
//   - Snapshot and Source: every setting with its revision, the general
//     switch, and a revision for the set.
//   - Refusals as *accessapi.SAMLInvalid (matching kernel.ErrInvalid),
//     ErrExists (also kernel.ErrInvalid) and ErrNotFound; store failures
//     wrapped, and kernel.ErrStore for a corrupt document.
//
// # Invariants
//
//   - No secret is stored: the certificate is public. SAML-02 adds the
//     service-provider private key to the general document as a sealed secret.
//   - Every write of a setting draws a new random revision, so a client keyed
//     by revision never reuses a setting after an update, or a delete and
//     create of the same name. Applying the same descriptor again writes
//     nothing and keeps the revision.
//   - Settings stay inert: the service never writes the internal password
//     switch, which JFrog disables by default when SSO is enabled. SAML-02
//     owns that default together with the sign-in it replaces the passwords
//     with.
//   - Every method but Snapshot joins the transaction of its context; its
//     callers hold the administration guard across their authority check and
//     the write. Snapshot opens its own guarded transaction.
//   - Validation is complete before anything is stored, so a refused
//     setting, or a descriptor with one, writes nothing.
//
// # References
//
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "SAML settings".
//   - Research 06: docs/research/06-system-configuration-and-descriptor.md,
//     the security section.
//   - Decision 0019: docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2624
//
// # Status
//
// Implemented P21: SAML settings, the general switch, validation and the
// revisioned Source (SAML-01, #2624); stored, sign-in arrives with SAML-02
// (#2632).
//
// # Testing
//
// saml_test.go runs on the platform's in-memory configuration store:
// TestUnitSAMLDefaults, TestUnitSAMLValidate (one bad value per rule, and
// the accepted certificate forms), TestUnitSAMLLifecycle, TestUnitSAMLGeneral,
// TestUnitSAMLPlanAndApply, TestUnitSAMLSnapshot and
// TestUnitSAMLCorruptDocuments. The HTTP and descriptor surfaces are proved
// in test/server/access and internal/configuration/core/descriptor.
package saml
