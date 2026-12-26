// Package federated holds the rules every external identity provider's
// sign-in shares: which providers exist now, how an asserted identity
// becomes a local user (realm, auto-creation, linking, refusals), which
// groups it adds, and what counts toward the internal password switch and
// local-admin recovery (docs/research/44-external-identity-sessions-mfa.md,
// XR-01 to XR-10 and XR-13).
//
// # Role
//
// access module, core layer. The identity-provider protocols are the SAML,
// OAuth, Crowd and HTTP SSO adapters of the P21 sign-in tickets; this
// package holds the rules they share, and core/authn publishes the result
// in its guarded transaction. It imports core/authn, core/model, core/port,
// the access api and the kernel, never an adapter. internal/app wires it
// as core/ldap is wired: Logins is authn.Options.External, and Publisher,
// built after the authenticator, is accessapi.API.External.
//
// # Inputs
//
//   - Provider and Source (provider.go): each sign-in ticket's port over
//     its settings, registered per kind with Registry.AddSource.
//   - accessapi.ExternalAssertion: the identity an adapter verified, which
//     Publisher.Publish and Logins.Login take.
//   - port.Store: users, groups, and the external membership and subject
//     records (port.ExternalMembershipStore, port.ExternalSubjectStore).
//
// # Outputs
//
//   - provider.go: Settings, Provider, Source, Registry with NewRegistry,
//     AddSource, Providers and Provider, and the sentinels ErrUnknownKind,
//     ErrKindTaken and ErrDuplicateProvider.
//   - linking.go: Logins (authn.External) with Login, Current and
//     BindSubject, and Proof. Logins.Designated is the one provider that
//     may first sign a provisioned user in; Current reports it as
//     authn.ExternalLogin.Designated.
//   - mapping.go: Logins.PublishGroups, the group mapping.
//   - recovery.go: Logins.Enabled, which both internal password force-on
//     sites count.
//   - publisher.go: Publisher, accessapi.ExternalIdentities.
//   - mfa.go: MFA, the policy and the TOTP enrolments; StatusOf is an
//     administrator's read of a named user's status, in its own transaction
//     and without the guard.
//
// # Invariants
//
//   - Providers are resolved through Registry on every call; nothing keeps
//     a list taken earlier (ruling R17). Two providers sharing a Ref
//     publish nothing, and Enabled reports a failed read.
//   - Login reads local state only and runs outside any transaction; the
//     adapter has finished its I/O, and the authenticator's one guarded
//     transaction rechecks the provider's revision before publishing. No
//     transaction spans provider I/O.
//   - A changed, disabled or deleted provider ends its principals: Current
//     recomputes Proof from the settings now (XR-13).
//   - Usernames fold; group names do not. Nothing is linked or matched by
//     email (XR-04).
//   - A provider's first sign-in that stores or links a user records the
//     provider's stable subject, and a later one with another subject, or
//     none, is refused (XR-03).
//   - Whether a provider is the designated one is answered by Current,
//     inside the publishing transaction, from the Ref alone: the gate
//     itself is authn's (research 45, "First sign-in of a provisioned
//     user"), so no provider adapter and no step outside the transaction
//     decides it.
//   - Groups are only added by default; with ReplaceGroups only memberships
//     the provider added, or with GroupRealm that realm's, are left
//     (XR-06, decision 19). No group is created.
//
// # References
//
//   - Research 44: docs/research/44-external-identity-sessions-mfa.md
//     (decision register XR-01 to XR-13).
//   - Research 05: docs/research/05-platform-identity-and-security-apis.md,
//     "External sign-in publication".
//   - Research 45: docs/research/45-scim-provisioning.md, "First sign-in of
//     a provisioned user".
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Access and identity".
//   - Plan:
//     docs/implementation/plan.md#p21-browser-and-enterprise-authentication.
//   - Context map: the access row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Implemented in P21 (ID-02,
// https://github.com/weaveplatform/artifactweave/issues/2629): the
// registry, linking, group mapping, recovery counting and the publisher.
// No provider kind has a source until its sign-in ticket registers one
// (SAML-02, OAUTH-02, CRWD-02, HSSO-02). The MFA policy is ID-04's
// (https://github.com/weaveplatform/artifactweave/issues/2631): mfa.go's MFA
// derives the status (XR-17), and begins, confirms, verifies and resets TOTP
// enrolments over port.MFAStore in guarded transactions, failing closed;
// totp.go is RFC 6238/4226 on crypto/hmac with a constant-time window check
// (XR-19, XR-20). MFA.StatusOf moved here from the module root (DRIFT-03f).
// P22 LIFE-01a (#2689) adds Logins.Designated.
//
// # Testing
//
// The tests run Logins and Publisher over the application's in-memory
// store and a real authn.Authenticator (fixtures_test.go): registry_test.go
// (TestUnitRegistryRunTimeProviders, TestUnitRegistryOrderAndRealms),
// linking_test.go (TestUnitLoginsRevisionChange, TestUnitLoginsRefusals,
// TestUnitLoginsSubjects, TestUnitLoginsDesignated,
// TestUnitPublishNoTransactionAroundProvider),
// mapping_test.go (TestUnitMappingOwnedMemberships,
// TestUnitMappingRevisionAndRealm) and faults_test.go
// (TestUnitMappingStoreFailures). The publication half is authn's
// external_test.go, and the stores' records are the access store
// contract's ExternalMemberships and ExternalSubjects cases.
// mfa_status_of_test.go (TestUnitMFAStatusOf) holds the status read to
// answering for a disabled user and an SSO user, behind a refusing guard.
package federated
