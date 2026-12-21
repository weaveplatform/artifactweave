// Package crowd holds the access module's Atlassian Crowd settings: the
// singleton configuration that the Access Crowd API
// (/access/api/v1/crowd) and the descriptor's security.crowdSettings section
// share, its validation, its sealed application password and its revision.
//
// # Role
//
// access module, core layer. The access HTTP adapter serves
// /access/api/v1/crowd through Service, and the module root binds
// access/api's CrowdSettings, which the configuration descriptor applies
// through, over the same Service, so both surfaces write one document of
// kind configdoc.ConfigCrowd. The settings are stored and inert: nothing
// reads enable_integration until Crowd login lands, so no login path asks
// Crowd and the internal password switch is never written here. The package
// imports the standard library, the kernel, access/api and platform/configdoc,
// and never an adapter (decision 0044, dependency rules).
//
// # Inputs
//
//   - Service: the configuration document port, and optionally the clock and
//     the source of random revisions.
//   - accessapi.CrowdChange: the fields a write sets. Put replaces the
//     settings from Defaults; Plan and Apply change the stored settings
//     field by field, as the descriptor does.
//
// # Outputs
//
//   - accessapi.CrowdConfig, never the application password.
//   - Snapshot: the settings with the password and the revision, for the
//     Crowd login that follows.
//   - *accessapi.CrowdInvalid for a refused value, matching kernel.ErrInvalid.
//
// # References
//
//   - Research 05, "Crowd settings":
//     docs/research/05-platform-identity-and-security-apis.md.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0017:
//     docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// Implemented: the settings are managed and stored (P21, CRWD-01); Crowd
// login is pending (CRWD-02).
package crowd
