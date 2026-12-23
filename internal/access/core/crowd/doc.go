// Package crowd holds the access module's Atlassian Crowd settings and its
// Crowd login: the singleton configuration that the Access Crowd API
// (/access/api/v1/crowd) and the descriptor's security.crowdSettings section
// share, its validation, its sealed application password and its revision;
// the federated provider over them; and the password check the
// authenticator asks after LDAP.
//
// # Role
//
// access module, core layer. The access HTTP adapter serves
// /access/api/v1/crowd through Service, and the module root binds
// access/api's CrowdSettings, which the configuration descriptor applies
// through, over the same Service, so both surfaces write one document of
// kind configdoc.ConfigCrowd. The composition root registers Source with
// the federated registry, gives Logins to the authenticator as
// authn.ExternalPasswords, and builds the Server it asks from
// access/adapters/crowd. The package imports the standard library, the
// kernel, access/api, access/core/authn, access/core/federated,
// access/core/model and the platform's configdoc, settings and tx, and never
// an adapter (decision 0044, dependency rules).
//
// # Inputs
//
//   - Service: the configuration document port, and optionally the clock and
//     the source of random revisions.
//   - accessapi.CrowdChange: the fields a write sets. Put replaces the
//     settings from Defaults; Plan and Apply change the stored settings
//     field by field, as the descriptor does.
//   - Service.Settings, the internal password switch: a write with
//     enable_integration on turns it off while it was never written.
//   - Service.Tx and Guard: Snapshot's own guarded transaction, for the
//     logins that read it outside any.
//   - Logins: a user name and password from the authenticator, the Server
//     (the Crowd REST client) and ID-02's federated.Logins.
//
// # Outputs
//
//   - accessapi.CrowdConfig, never the application password.
//   - Snapshot: the settings with the password and the revision, for the
//     Crowd login that follows.
//   - *accessapi.CrowdInvalid for a refused value, matching kernel.ErrInvalid.
//   - Provider and Source: the Crowd provider (crowd:default) for the
//     federated registry, with the crowd realm, Crowd's auto_user_creation
//     and allow_user_to_access_profile, groups always synced and
//     override_all_groups_upon_login as the one replace control.
//   - Logins.Login: an authn.ExternalLogin for an accepted password, built
//     by federated.Logins.Login; authn.ErrNoDirectory while Crowd is
//     disabled; kernel.ErrBadCredentials for Crowd's refusal; a
//     *ServerError when Crowd cannot answer. An accepted password is
//     remembered under the accepting revision for
//     session_validation_interval minutes, or DefaultLoginTTL at 0.
//   - ErrRefused and *ServerError, the Server port's answers.
//
// # References
//
//   - Research 05, "Crowd settings":
//     docs/research/05-platform-identity-and-security-apis.md.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Research 05, "Crowd login", and research 44:
//     docs/research/44-external-identity-sessions-mfa.md.
//   - Decision 0017:
//     docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// Implemented P21: the settings are managed and stored (CRWD-01, #2626);
// Crowd password login, the federated provider and the internal password
// default (CRWD-02, #2634).
//
// # Testing
//
//   - crowd_test.go: the settings (TestUnitCrowdSettings*).
//   - Logins and Provider are tested in access/adapters/crowd's
//     login_test.go, against the Crowd model (accesstest.StartCrowd) through
//     that package's client, since a core never imports its own adapters:
//     TestUnitCrowdLoginRevisionRace and the other TestUnitCrowdLogin tests.
//   - The login end to end, on SQLite and PostgreSQL, is
//     test/server/access's crowd_login_test.go, and the cookie sign-in its
//     crowd_sso_test.go.
package crowd
