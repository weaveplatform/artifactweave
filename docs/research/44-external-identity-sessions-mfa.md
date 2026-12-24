# 44: External identities, browser SSO sessions and MFA (P21)

Audit date: **2026-12-21**. Local baseline: **7553c19a3a0e47b31d6f9a03e2e97a6babcce790**
(the backlog was drafted at 1cde6a8e; nothing under `docs/research` or `internal/access`
changed between the two). Checked against: the Artifactory **7.161.26** open source
archive and the JFrog documentation pages listed in [Sources](#sources), as served on the
audit date.

This is contract research. It changes no code, configuration or API answer. Every fact
carries one of these labels:

- **Captured**: a request and response recorded from a running Artifactory.
- **Vendor**: JFrog documentation, a JFrog KB article, release notes or an identified Jira.
- **Client**: pinned client source.
- **Source**: the Artifactory 7.161.26 open source, cited by class and method or constant.
- **Choice**: an artifactweave decision, written **[I]** in prose: 7.x does not settle it.

Settled questions are numbered XR-01 to XR-24 and collected in the
[decision register](#decision-register). P21's implementing tickets build on them:
[ID-02](https://github.com/weaveplatform/artifactweave/issues/2629) (publication and
linking), [ID-03](https://github.com/weaveplatform/artifactweave/issues/2630) (browser SSO
sessions and approval through an identity provider),
[ID-04](https://github.com/weaveplatform/artifactweave/issues/2631) (MFA), and the
sign-in tickets [SAML-02](https://github.com/weaveplatform/artifactweave/issues/2632),
[OAUTH-02](https://github.com/weaveplatform/artifactweave/issues/2633),
[CRWD-02](https://github.com/weaveplatform/artifactweave/issues/2634) and
[HSSO-02](https://github.com/weaveplatform/artifactweave/issues/2635), with the settings
tickets [SAML-01](https://github.com/weaveplatform/artifactweave/issues/2624),
[OAUTH-01](https://github.com/weaveplatform/artifactweave/issues/2625),
[CRWD-01](https://github.com/weaveplatform/artifactweave/issues/2626) and
[HSSO-01](https://github.com/weaveplatform/artifactweave/issues/2627). Owner decisions
cited as "decision N" are those of the P21 baseline,
[#2616](https://github.com/weaveplatform/artifactweave/issues/2616) (2026-12-21).
Decisions 18 to 21 were given on 2026-12-21 in answer to this page's review questions
([#2623](https://github.com/weaveplatform/artifactweave/issues/2623)): 18 (the MFA reset is
the REST route only, superseding decision 14), 19 (sign-in assertions only add groups
unless 7.x has an explicit replace control; other removal is SCIM's, superseding the
replace reading of decision 12), 20 (no linking to a stored administrator of any other
realm) and 21 (MFA covers internal, LDAP and Crowd password sign-ins). Decisions 22 and 23
were given on 2026-12-22 in review of ID-03
([#2648](https://github.com/weaveplatform/artifactweave/pull/2648)): 22 (the flow binding
is a Lax `aw_sso_state` cookie checked on the completion page, not a SameSite=None cookie
checked at the callback; XR-14) and 23 (an approval already approved before a provider
change fails at redemption, with no eager drop; XR-13).

## Scope and starting point

[ADR 0019](decisions/0019-human-authentication-tiers.md) gives local password approval
(#262) a complete contract in its section "Native approval contract (#262)": an approval
lives two minutes and an authorization code one minute; the `aw_native_session` cookie is
HttpOnly, SameSite=Strict, scoped to `/ui/native-login` and lives five minutes
([`login/http.go`](../../internal/access/adapters/http/login/http.go), `setCookie`); a
restart cancels every approval; no transaction spans password authentication. For
external realms the ADR says only "External realms remain separate P21 work", and its last
constraint asks P21 to define trusted proxy headers, redirect validation, session expiry
and MFA before any provider claims compatibility. Its other constraints keep a local
administrator fallback (an administrator access token, or the internal password switch
written on), record the CFG-04 default (the first enabled LDAP connection writes "Disable
Internal Password Login" on) and forbid a metadata transaction across directory I/O.

The code at the baseline agrees:

- [`model/principal.go`](../../internal/access/core/model/principal.go) has the realms
  `internal` and `ldap` only, and `MFAStatus` with `NONE`, `ENABLED` and `DISABLED`. Its
  comment ("artifactweave has no MFA of its own, so it reports what an identity provider
  recorded or NONE") is a local reading, not a 7.x fact.
- [`identity.go`](../../internal/access/core/identity/identity.go) `PutUser` and
  `newUser` both write `MFA = model.MFANone`, so no API write records MFA.
- [`module.go`](../../internal/access/module.go) `New`, the `Eligible` closure (wired
  there; its rule is `BrowserEligible` in
  [`core/session/policy.go`](../../internal/access/core/session/policy.go)), refuses
  native approval to a user with `DisableUIAccess`, with `MFA == MFAEnabled`, or with a
  realm other than empty or `internal`, which also refuses LDAP users.
  [`session/service.go`](../../internal/access/core/session/service.go) `check` also
  requires a password principal of identity `kernel.IdentityStored`.
- [`authn/authenticator.go`](../../internal/access/core/authn/authenticator.go) `Basic`
  has no MFA check.
- [`authn/policy.go`](../../internal/access/core/authn/policy.go)
  `forceInternalPasswords` counts LDAP connections only, "until P21 brings SAML, OAuth,
  Crowd and HTTP SSO".
- [`federated/doc.go`](../../internal/access/core/federated/doc.go) is a placeholder whose
  planned files are `linking.go`, `mapping.go`, `mfa.go` and `recovery.go`.

[Research 05](05-platform-identity-and-security-apis.md) holds the identity facts this page
builds on: the legacy user's `realm` and `mfaStatus` ("Legacy JSON shapes"); group names
kept in their case and matched exactly ("Groups v2"); transient users that exist only for
a session ("Access tokens v1"); LDAP's realm `ldap`, `allow_user_to_access_profile` as
`profile_updatable` and its failure rules ("LDAP login", "LDAP groups"); the internal
password switch and `forceEnableBasicAuthIfNeeded` ("Internal password login"); and
"internal users, not when MFA is enabled" for HTTP Basic ("Authentication accepted on every
endpoint", item 1). [Research 15](15-data-model.md) and
[research 06](06-system-configuration-and-descriptor.md) give the provider field names
used below. Until this page the repository had no MFA research.

The [infraweave reference](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/docs/research/decisions/0006-authentication-and-tokens.md)
frames the security questions. It is a design reference, not a wire contract: its routes
and shapes do not apply to a 7.x mirror.

## Sources

JFrog documentation, each page opened on 2026-12-21:

- [SAML SSO](https://docs.jfrog.com/administration/docs/saml-sso): fields, ACS URL, SP
  entity ID, group association, email attribute, logout.
- [OAuth SSO](https://docs.jfrog.com/administration/docs/oauth-sso): provider types,
  Auto Create System Users, Binding Existing User Accounts, callback URLs, the Cloud-only
  automatic pairing by email.
- [Atlassian Crowd and JIRA Integration](https://docs.jfrog.com/administration/docs/atlassian-crowd-and-jira-integration):
  auto creation, temporary users, Crowd groups.
- [HTTP SSO](https://docs.jfrog.com/administration/docs/http-sso): Remote User Request
  Variable, temporary users, Auto Associate LDAP Groups.
- [Logging in using Multi-factor Authentication (MFA)](https://docs.jfrog.com/administration/docs/logging-in-using-multi-factor-authentication-mfa):
  enrolment at first login, Google Authenticator, QR code.
- [Security Configuration](https://docs.jfrog.com/administration/docs/security-configuration):
  "Disable Basic Authentication Method", "Multi-factor Authentication" (enable, the realms
  it covers, Reset Enrollment), user lock and login suspension.
- [Access Tokens](https://docs.jfrog.com/administration/docs/access-tokens): transient
  users and auto-join groups; SAML groups saved in the platform from 7.117.1.
- [JFrog Authentication and Token Management Overview](https://docs.jfrog.com/administration/docs/jfrog-authentication-and-token-management-overview):
  SAML flow, logout, transient users.
- [Configure Synchronization in Access Federation](https://docs.jfrog.com/administration/docs/configure-synchronization-in-access-federation):
  users of external providers federate, their configurations do not.
- [Supported Access Configurations](https://docs.jfrog.com/installation/docs/supported-access-configurations):
  `security.multi-factor-authentication.authenticators` and `application-name`,
  `security.authentication.basic-authentication-enforce-mfa`, `security.saml.request.cache`,
  `security.saml.persist-user-groups`, `token.allow-basic-auth`.
- KB [ARTIFACTORY: Enabling MFA using Access Yaml Configuration](https://jfrog.com/help/r/artifactory-enabling-mfa-using-access-yaml-configuration):
  `authenticators: ["google"]`.
- KB [ARTIFACTORY: How to reset MFA for a single user](https://jfrog.com/help/r/artifactory-how-to-reset-mfa-for-a-single-user):
  `DELETE /access/api/v1/auth/mfa/{username}/status` with an administrator's token.

Already cited by research 05 and read again for this page: the 7.104.0 and 7.104.5 release
note sentences quoted there ("Enabling single sign-on authentication now disables internal
password authentication by default").

Artifactory 7.161.26 open source
([archive](https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz)):

- Realm constants: `org.artifactory.addon.sso.saml.SamlSsoAddon.REALM` (`saml`),
  `org.artifactory.addon.oauth.OAuthSsoAddon.REALM` and
  `org.artifactory.addon.oauth.OAuthHandler.REALM` (`oauth`),
  `org.artifactory.addon.sso.crowd.CrowdAddon.REALM` (`crowd`),
  `org.artifactory.addon.sso.HttpSsoAddon.REALM` (`http-sso`),
  `org.artifactory.addon.sso.MtlsAddon.REALM` (`mtls`),
  `org.artifactory.api.security.ldap.LdapService.REALM` (`ldap`) and
  `org.artifactory.sapi.security.SecurityConstants.DEFAULT_REALM` (`internal`).
- `org.artifactory.util.SecurityUtils.forceEnableBasicAuthIfNeeded` and
  `isAnyExternalAuthEnabled`; `org.artifactory.descriptor.security.SecurityDescriptor.isAnyExternalAuthEnabled`;
  `org.artifactory.security.access.AccessServiceImpl.isAnyExternalAuthEnabled`, which asks
  the closed Access client's `isAnyExternalProviderEnabled`.
- `org.artifactory.security.SecurityServiceImpl.isProfileUpdatable`,
  `canUpdateWithSaml`, `canUpdateWithOAuth`, `canUpdateWithSso`, `canUpdateWithCrowd`.
- `org.artifactory.security.UserMFAStatus` (`NONE`, `ENROLL`, `VERIFY`);
  `org.artifactory.security.UserConfigurationImpl.mfaStatus`;
  `org.artifactory.security.access.util.AccessAuthProviderUtils` (the Access user's MFA
  status read with `UserMFAStatus.valueOf`);
  `org.artifactory.security.SecurityServiceImpl.assertValidAuthInCaseMfaEnabled`,
  `assertUserAllowedToLoginWithMfaEnabled`, `isMfaEnabled`, `isMfaVerified`,
  `assertUserAllowedChangePassword`;
  `org.artifactory.common.ConstantValues.loginMfaCheckEnabled`
  (`artifactory.login.mfa.check.enabled`, default true) and `isMfaChangePasswordEnabled`.
- `org.artifactory.ui.rest.resource.admin.security.saml.SamlLoginLogoutResource`:
  `SAML_LOGIN_ENDPOINT` and `loginResponse`, which answers 307 to
  `/ui/api/v1/auth/saml/loginResponse`.

The archive holds no Access server code: the SAML, OAuth, Crowd, HTTP SSO and MFA
behaviour behind these calls is closed, which is why most rows below rest on the pages.

Design reference (infraweave at `294748e8`, read for framing only): decision 0006
[§ Human login](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/docs/research/decisions/0006-authentication-and-tokens.md#human-login)
and [§ Sessions](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/docs/research/decisions/0006-authentication-and-tokens.md#sessions),
[`core/session/browser.go`](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/internal/access/internal/core/session/browser.go),
[`core/linking`](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/internal/access/internal/core/linking/doc.go)
and [`core/breakglass`](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/internal/access/internal/core/breakglass/doc.go).

Standards: [RFC 6238](https://www.rfc-editor.org/rfc/rfc6238) (TOTP),
[RFC 4226](https://www.rfc-editor.org/rfc/rfc4226) (HOTP) and the
[Google Authenticator Key URI format](https://github.com/google/google-authenticator/wiki/Key-Uri-Format),
which says Google Authenticator ignores `algorithm` and `period`, and its Android version
`digits`.

## External realms and users

**Realms (XR-01).** **Source:** the 7.161.26 add-on interfaces name one realm per
provider: `saml`, `oauth`, `crowd` and `http-sso`, beside `ldap`, `internal` and `mtls`.
OAuth has one realm, `oauth`, for every `providerType` (GitHub, OpenID, Google and Cloud
Foundry): both `OAuthSsoAddon.REALM` and `OAuthHandler.REALM` are `oauth`, and
`SecurityServiceImpl.canUpdateWithOAuth` tests that single value. The Access server stores
the realm (the Artifactory side reads it with `GroupMapper.fromAccessRealm`, which returns
the closed `Realm.getName()`), so whether the legacy `GET /api/security/users/{name}`
shows exactly these strings needs a capture ([open facts](#open-facts-versus-decisions)).
artifactweave adds the constants `saml`, `oauth`, `crowd` and `http-sso` beside
`RealmInternal` and `RealmLDAP`, and a user created by a provider carries its realm.

**Auto-creation (XR-02).** **Vendor:** each provider has an auto-creation switch. SAML's
`auto_user_creation` ("Auto Create Artifactory Users ... If enabled, new users will persist
in the database"); OAuth's "Auto Create System Users", `persistUsers` in the descriptor
([research 06](06-system-configuration-and-descriptor.md)); Crowd's `auto_user_creation`;
HTTP SSO's `auto_create_user`, which the descriptor writes `noAutoUserCreation`, with the
opposite polarity. The SAML, Crowd and HTTP SSO pages say the same of the switch off: "for
every request from an SSO user, the user is temporarily associated with default groups (if
such groups are defined) and the permissions for these groups apply". The OAuth page says
it indirectly: a user must be auto-created "so that OAuth users are also saved in the
database" before an API key can be used. A created user joins the auto-join groups, as
every new user does. A user who is not created is transient, as for LDAP: it is
`kernel.IdentityTransient`, nothing is stored, and it acts in the auto-join groups only.
**[I]** A transient user receives no provider groups: a group association needs a stored
user to hold it (XR-06).

**Usernames (XR-03).** **Vendor:** the SAML response "contains the authenticated user's
username" and JFrog's IdP guides send it as the NameID ("Name ID Format: Unspecified";
"Application username"). The `name_id_attribute` field appears in the SAML JSON sample
without a description, so what it names is open. GitHub's user comes from its API URL
(`https://api.github.com/user`); HTTP SSO reads "the name of the HTTP request variable to
use for extracting the user identity. Default is: REMOTE_USER"; Crowd authenticates the
Crowd user name. JFrog documents no claim for the OpenID, Google or Cloud Foundry types.
artifactweave's choices **[I]**:

- Every username is folded with `model.FoldUsername`, as local usernames are, because
  Access lowercases usernames (research 05, "Groups v2").
- SAML takes the NameID, or the attribute that `name_id_attribute` names when it is set.
  A NameID of format `urn:oasis:names:tc:SAML:2.0:nameid-format:transient` changes at
  every sign-in, so it is never a username: a response that carries one and no
  `name_id_attribute` value is refused.
- GitHub takes `login` from `/user`. OpenID takes `preferred_username`; Google, which sends
  no such claim, takes `email` only while `email_verified` is true; Cloud Foundry UAA takes
  `user_name`. A response without its claim is refused. OAUTH-02 confirms the Google and
  UAA claims against their providers.
- An email claim counts only when `email_verified` is true, and it never names or links a
  user (XR-04).
- A username alone is not stable for a person: an IdP may let a person rename themselves.
  The first sign-in that creates or links a user therefore records the provider's stable
  subject beside it: the SAML persistent NameID or mapped attribute, the OIDC `iss` and
  `sub` (for Entra ID its `oid`, since its `sub` differs per application), GitHub's numeric
  user id. A later sign-in through the same provider whose subject differs for that
  username is refused, so a renamed account cannot take over another person's user. Crowd
  and HTTP SSO have no subject beyond the name.

**Email and profile (XR-05).** **Vendor:** SAML sets the email from `email_attribute` "If
Auto Create Artifactory Users is enabled or an internal user exists", that is at each
sign-in, for a created user and for an internal user it signs in. **Source:**
`SecurityServiceImpl.isProfileUpdatable` grants the profile to a user whose stored
`updatableProfile` is set, or whose realm's provider has `allow_user_to_access_profile` on
now (`canUpdateWithSaml`, `canUpdateWithOAuth`, `canUpdateWithSso`, `canUpdateWithCrowd`).
artifactweave's choices **[I]**: SAML refreshes the email at every sign-in as documented;
OAuth (from the verified `email` claim, or GitHub's `/user` `email` when not null) and Crowd
(the Crowd user's email) refresh only users of their own realm, as LDAP does; HTTP SSO
supplies no email. A created user stores `allow_user_to_access_profile` as
`profile_updatable`, as LDAP does, and reads answer `profileUpdatable` true while either
the stored flag or the provider's current setting is on, as the source computes it.

**Unusable accounts (XR-07).** A provider's answer never revives an account: a user
`disabled`, `locked` or `invited` in the store is refused after the provider answers, with
nothing published **[I]**: lock and invitation are account states that 7.x applies to the
account, not to one credential. A user deleted between the provider's answer and the
guarded transaction is not re-created by that sign-in: the transaction compares what it
finds with what was read before the provider was asked, publishes nothing and the browser
starts again **[I]**. `disable_ui_access` ("can't access the UI", research 05) refuses
every browser sign-in, SSO included, while HTTP SSO and Crowd requests to the API go on as
for any user **[I]**.

## Account linking and name conflicts

**Linking (XR-04).** **Vendor:** a SAML sign-in for a stored name signs in that user: the
email paragraph above applies "If ... an internal user exists". The OAuth page asks an
internal user to bind their account on the profile page before using a provider ("Binding
Existing User Accounts"), and documents automatic pairing by email address only "for JFrog
Cloud", from 7.80.0. artifactweave has no profile page before P39 and mirrors the
self-hosted product, so **[I]**:

- Linking is by folded username only, for every provider. Nothing is linked or matched by
  email: a provider may let anyone claim an address, as the infraweave reference's
  [`core/linking`](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/internal/access/internal/core/linking/doc.go)
  records. Cloud's email pairing is not mirrored.
- A sign-in for a stored non-administrator of another realm signs in that user and leaves
  its realm unchanged, as the LDAP precedent does: `refreshDirectoryUser` in
  [`authn/directory.go`](../../internal/access/core/authn/directory.go) ("An internal user
  who logs in through the directory keeps the email set here") keeps the user internal.
- A sign-in for the name of a stored administrator, whether `admin` or through an
  admin-privileged group, of any realm other than the provider's own is refused
  (decisions 11 and 20), so no IdP can take over a local administrator. Decision 11 named
  internal administrators; decision 20 extends the refusal to every other realm, LDAP
  included.
  Such a person signs in under another name, or an administrator makes the account the
  provider's (P22's ownership rules).
- OAuth's documented binding step is not offered; an OAuth sign-in links as SAML's does.
  Whether 7.x signs an unbound internal user in by name is a capture (open facts).

## Group mapping

**Sources of group names (XR-06).** **Vendor:**

- SAML: with `sync_groups` ("Auto Associate Groups") the user is associated with the
  groups in `group_attribute` "in addition to the groups the user is already associated
  with". "This setting doesn't create new groups: the groups must already exist", and "the
  system will search for a case-sensitive match to an existing group". "From Artifactory
  version 7.116.0, SAML group association is persistent ... Only new group additions are
  synced ...; any SAML groups that were removed in the external provider won't be synced
  automatically"; before 7.116.0 it was "only valid for the current login session in the
  browser". Access's `security.saml.persist-user-groups` defaults to true, and the Access
  Tokens page says SAML groups are saved in the platform from 7.117.1.
- Crowd: imported groups become "a new external Crowd group", and "Users association to
  these groups is external and controlled strictly by Crowd". `override_all_groups_upon_login`
  is a field of the Crowd setting (research 15) that the page does not describe.
- HTTP SSO: `sync_ldap_groups` associates "the user with groups returned in the LDAP login
  response"; "the user's association with the returned groups is persistent if Auto Create
  system user is selected".
- OAuth: no group field exists in the descriptor's `oauthSettings` or on the page.

artifactweave's choices:

- Names match existing groups exactly and case-sensitively (research 05); an unknown name
  is ignored and no group is created.
- Memberships are persisted on the stored user (decision 12), because a P4 token minted
  from a session resolves groups when it is used, and would lose session-only memberships.
- By default a sign-in only adds (decision 19): the groups it asserts join the user's
  memberships, and a group the IdP stops sending stays, as 7.x documents for SAML from
  7.116.0. This holds for SAML and for every provider without a 7.x replace control. The
  only replacements are the ones 7.x itself has: Crowd's `override_all_groups_upon_login`
  and HTTP SSO's LDAP group lookup, below. Every other removal of memberships, with
  authoritative reconciliation and deprovisioning, is SCIM provisioning's job in [P22](../implementation/plan.md#p22-scim-and-identity-lifecycle)
  (research 05,
  [SCIM rows](05-platform-identity-and-security-apis.md#roles-environments-oidc-scim-external-auth-config)),
  so none of this is a deviation.
- Auto-join groups are given at creation, as for every new user, and are never removed or
  re-added by a sign-in. A transient user has auto-join groups only (XR-02).
- OAuth maps no groups: no 7.x field names a claim, and none is invented.
- Crowd sign-ins add like SAML's while `override_all_groups_upon_login` is off. With it
  on, a sign-in replaces the user's Crowd-asserted memberships with the set Crowd now
  returns, mirroring the 7.x control **[I]** (the page does not describe the field; a
  capture confirms what it replaces).
- HTTP SSO's `sync_ldap_groups` reads the user's groups through the LDAP group settings
  and mirrors LDAP-03's rule: the lookup's answer becomes the user's `ldap`-realm
  memberships, while memberships in other realms stay. It stores them only for a created
  user.
- SAML's `ldap_group_settings` takes effect in 7.x only under Access's
  `security.saml.synchronize-ldap-groups`, default false, which artifactweave has no key
  for: SAML-01 stores the field and SAML-02 documents it as having no effect.

## Internal passwords, recovery and identity-provider failure

**Counting providers (XR-08).** **Vendor:** each provider's page says "Enabling <SAML,
OAuth, Crowd, HTTP SSO, LDAP> disables internal password authentication by default", and
the 7.104.5 release notes say "Enabling single sign-on authentication now disables
internal password authentication by default". **Source:** `forceEnableBasicAuthIfNeeded`
writes the switch back on when `SecurityUtils.isAnyExternalAuthEnabled` is false; that
asks `SecurityDescriptor.isAnyExternalAuthEnabled` (central OAuth only) and the closed
Access `isAnyExternalProviderEnabled`. artifactweave's choice **[I]**: SAML (a setting
with `enable_integration` on, while the general SAML switch is on), OAuth (`enableIntegration`
with at least one enabled provider), Crowd and HTTP SSO count, like LDAP, both for the
CFG-04 default (the first enabled provider writes the switch off while it was never
written) and for writing it back on when none is enabled. A provider counts only once its
sign-in ticket has landed: until then its setting is inert (shared rule 6) and must never
turn internal passwords off with nothing to sign anyone in.

**Recovery (XR-09).** ADR 0019's rule holds for SSO: the fallback is an administrator
access token, which the switch never affects, or the switch written on through
`PUT /access/api/v1/config/security/authentication/basic_authentication_enabled`, which no
provider write overwrites. While the switch is on, the approval page keeps its internal
password form beside the providers, and the internal password is checked without asking
any provider, so a local administrator signs in while every IdP is down. **Vendor:** JFrog
warns that disabling basic authentication without an external administrator leaves the
system "without administrators", and that an administrator who loses MFA is recovered by
bootstrapping an administrator. The infraweave reference keeps an operator-held
break-glass password
([`core/breakglass`](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/internal/access/internal/core/breakglass/doc.go));
artifactweave needs nothing beyond the token and the switch **[I]**: the bootstrap
administrator token already is that credential.

**Failure (XR-10).** artifactweave's choices **[I]**, following the LDAP rule (research
05, "LDAP login"):

- An unreachable IdP (OAuth token or user endpoint, Crowd), a response that fails
  verification (bad or missing signature, SHA-1, wrong issuer or audience, replayed
  assertion, an encrypted assertion inside an unsigned response, which **Vendor** 7.x
  answers 401), a time outside the 60-second skew (ruling R8), and a provider disabled,
  changed or deleted while its flow was pending, each end the flow with nothing published.
- None of these counts toward the lock policy or the login suspension: no password was
  wrong, and an outage must lock nobody out. A Crowd password Crowd refuses counts as a
  wrong password, as an LDAP refusal does.
- The browser sees one HTML page, status 401, "Sign-in through <provider> failed", with a
  link to start again and no detail of the cause; the cause goes to the log without any
  assertion, code or token. The provider is asked outside any metadata transaction, and
  one guarded transaction then rechecks the provider's revision and the user (shared
  rule 6, ADR 0019).

## Browser SSO sessions and logout

**Session (XR-11).** **Vendor:** 7.x documents no browser session lifetime for SSO.
`frontend.session.timeMinutes: '30'` in the system YAML governs the frontend's token
refresh (as the [#262 audit](native-browser-login-contract-audit.md#jfrog-evidence-and-its-boundary)
found), not a session; Crowd's "Session Validation Interval" is how long a Crowd token is
trusted before Crowd is asked again. artifactweave's choices **[I]**:

- A sign-in through SAML or OAuth creates an SSO session that lasts 30 minutes idle and
  8 hours at most, set by the new keys `native_login.session_idle` (default `30m`) and
  `native_login.session_lifetime` (default `8h`), beside `native_login.enabled` and
  `native_login.origin`. SSO sign-in exists only while `native_login.enabled` is on with
  its origin (decision 16).
- The cookie `aw_sso_session` holds 32 random bytes; the server keeps only their SHA-256,
  as the infraweave reference's [`browser.go`](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/internal/access/internal/core/session/browser.go)
  does. It is HttpOnly, SameSite=Strict, `Path=/ui/native-login`, Secure on HTTPS, with
  `Max-Age` equal to the absolute lifetime. It takes no `__Host-` prefix, which would
  demand `Path=/`; path scoping keeps it off every other route.
- Sessions live in the process, like #262's approvals (ruling R2): a restart ends them all,
  and stored P4 tokens survive. Shared HA sessions are P35.
- Each approval keeps the #262 lifetimes (two minutes pending, one minute for its code)
  and its own `aw_native_session`; the SSO session only replaces the password step.

**Logout (XR-12).** Signing out ends the SSO session and cancels the approvals bound to it
that are still pending. It revokes no token already issued, as #262 decided: a token is an
ordinary P4 token, revoked through the token API or npm logout. An approval another client
already holds as approved, waiting for that client to redeem it, stays redeemable
**[I]**: the person consented to it, and the consent is not undone by leaving the page.
Then:

- SAML: **Vendor** "Configure the SAML Logout URL to log out users from both your SAML
  provider and the JFrog Platform", and "Signed Logout is currently not supported". Sign-out
  redirects to `logout_url` when it is set. SAML Single Logout messages are not processed
  **[I]**: no LogoutRequest is sent or accepted.
- OIDC: sign-out redirects to the provider's `end_session_endpoint`, when its discovery
  document has one, with `id_token_hint` and `post_logout_redirect_uri` set to the origin's
  `/ui/native-login` **[I]**. Back-channel logout tokens are accepted, checked by go-oidc's
  `VerifyLogout`, each `jti` once, and end that provider's sessions for the token's `sid`,
  or its `sub` when it names no `sid` **[I]**, as in the infraweave reference.
  Front-channel logout is refused, because it relies on third-party cookies.
- GitHub, Google and Cloud Foundry types and Crowd: the local session ends and nothing is
  sent.

**Provider changes (XR-13).** The LDAP rule is "a connection's change ends its logins,
tokens and downloads at once" (ADR 0019, Constraints). For SSO **[I]**: a change, disable
or delete of a provider's settings ends every SSO session it created and signs out every
pending approval those sessions hold, at the next use of either, since the authority they
rest on changed (unlike logout, which the person chose). An approval already approved is
not dropped eagerly (owner decision 23): it stays until redemption, which rechecks the
user against the provider's current settings revision (ID-02's proof), fails, and issues
nothing, so no credential results either way. Tokens already issued survive: they belong
to stored users and are rechecked at each use against the user, not the provider. A
transient user holds no token (XR-16).

## Redirects, CSRF and the trusted origin

**Origin, state and binding (XR-14).** artifactweave's choices **[I]** for SAML-02,
OAUTH-02 and ID-03:

- Every redirect and callback URL is built from `native_login.origin`, never from `Host`,
  forwarded headers or the base-URL override, as #262 rules. A return target is a path on
  that origin, never another host; any other target is refused.
- Starting a sign-in is a POST from the approval page with its CSRF value. It stores a
  single-use flow record (provider, the approval it resumes, the SHA-256 of a 32-byte
  browser secret, the SHA-256 of the `state` handle) that expires after 300 seconds, the
  lifetime of Access's `security.saml.request.cache` (**Vendor**), and sets the browser
  secret in `aw_sso_state` (HttpOnly, SameSite=Lax, `Path=/ui/`, `Max-Age=300`, Secure on
  HTTPS). Provider adapters key the SAML request ID, OIDC nonce and PKCE verifier by the
  state's digest.
- OAuth `state` and SAML RelayState carry only the flow handle. The callback accepts the
  answer only when the handle's record exists, is unexpired and unconsumed, and (SAML)
  `InResponseTo` equals its request ID and the issuer is the provider's, or (OIDC) the
  nonce matches. The record is consumed before the provider's answer is verified, so a
  replay fails. The callback reads no cookie: it publishes the identity and answers 303 to
  `/ui/native-login/sso/complete` with a single-use, one-minute completion handle.
- The browser binding is checked on that completion page (owner decision 22): it consumes
  the completion only when the request's `aw_sso_state` hashes to the flow record's
  secret. The completion is a top-level GET, so a Lax cookie rides on it even after a
  cross-site return, including the SAML HTTP-POST binding's cross-site POST to the
  callback, which carries no Lax cookie and needs none. No SameSite=None cookie exists.
  This is safe against login CSRF and session swapping: an attacker who completes a
  sign-in and feeds the callback or completion URL to a victim's browser has published
  only the attacker's own identity, and the victim's browser holds no matching
  `aw_sso_state`, so the completion is refused and no session or consent results; a
  victim's own flow cannot be finished in another browser for the same reason.
- An unsolicited, IdP-initiated SAML response is refused with `303` to the SP-initiated
  sign-in, as ruling R8 and the infraweave reference rule. **Vendor:** JFrog documents
  only SP-initiated sign-in ("The Platform generates a SAML authentication request"), so
  no 7.x flow is lost. The `auto_redirect` setting has no effect on the approval page,
  which always shows its choices. Owner decision 31 later gave it one: with a single
  provider offered, a SAML setting's `auto_redirect` sends the page straight to its IdP
  (research 05, "SAML sign-in").
- The completion page renders consent itself and sets the Strict `aw_sso_session` there;
  the consent form's POST is same-site, so it carries the cookie. No refresh page is
  needed.
- The approval page's `Content-Security-Policy` `form-action` widens from `'self'` to
  `'self'` plus each enabled provider's declared origins (SAML `login_url`, OAuth Auth
  URL), since browsers apply `form-action` to the redirect that follows the sign-in POST.
  Everything else of #262's headers stays.

**Service-provider endpoints (XR-15).** **Vendor:**

- SAML ACS: `<base>/ui/api/v1/auth/saml/loginResponse/<setting_name>`; the 6.x form
  `<base>/artifactory/webapp/saml/loginResponse` is legacy. **Source:**
  `SamlLoginLogoutResource.loginResponse` answers a POST to
  `/artifactory/ui/saml/loginResponse` with 307 to `/ui/api/v1/auth/saml/loginResponse`.
- SP entity ID: the Custom Base URL, "separate from the Identity Provider Entity ID
  (Issuer)". JFrog documents SP metadata to upload but no metadata URL.
- OAuth redirect: `<base>/artifactory/api/oauth2/loginResponse` for GitHub, and for Google
  on Cloud; the page's self-hosted Google example, `/artifactory/api/auth/oauth2/loginResponse`,
  is the only one with `auth/`, which reads as a typing slip.

artifactweave serves the SAML ACS and the OAuth redirect at these paths on
`native_login.origin`, so an IdP configured for Artifactory keeps working when the origin
is the URL it was configured with **[I]**. One OAuth redirect serves every provider type,
Google included; the flow record names the provider and its type, and the `auth/` path is
not served ([#2671](https://github.com/weaveplatform/artifactweave/issues/2671)). The SP entity ID is `native_login.origin`; the
metadata is served at `/ui/api/v1/auth/saml/metadata/<setting_name>` **[I]**, a path JFrog
does not document. The 307 from the legacy ACS is kept; the 6.x path is not served.

## Native approval through an external identity

**Eligibility (XR-16).** Decision 4 puts SAML and OAuth sign-in on the approval page.
artifactweave's choices **[I]**, replacing today's `Eligible` closure and
`session.Service.check`, which require a password principal:

- May approve: internal users; LDAP and Crowd users through the page's password form (the
  form already runs `Basic`'s policy, directories included); users signed in through a
  SAML or OAuth SSO session. All must be stored (`kernel.IdentityStored`).
- A transient external user is refused with the page message "Your account is not stored
  in artifactweave, so it cannot approve a client sign-in; ask an administrator to create
  it" (decision 13). No token is minted for an identity nobody can revoke by name.
- HTTP SSO is not offered: it authenticates single requests at a trusted proxy and has no
  session to approve from, and decision 4 names SAML and OAuth only.
- `disable_ui_access` is still refused (XR-07), and identity and repository access are
  rechecked under the guard before consent and minting, as #262 does.

## Multi-factor authentication

**Statuses (XR-17).** **Vendor:** the published security API documents `mfaStatus` as
`NONE`, `ENABLED`, `DISABLED` (research 05). **Source:** 7.161.26's
`UserMFAStatus` is `NONE`, `ENROLL`, `VERIFY`, the legacy `UserConfigurationImpl.mfaStatus`
has that type, and `AccessAuthProviderUtils` reads the Access user's status with
`UserMFAStatus.valueOf`, so Access stores the same three names. The source decides the
wire, so artifactweave answers `NONE`, `ENROLL` and `VERIFY`, pending a capture:

- `NONE`: no MFA applies to the user.
- `ENROLL`: MFA applies and the user has no confirmed authenticator; the next browser
  sign-in enrols ("Once enabled, users logging in must enroll", **Vendor**).
- `VERIFY`: enrolled; every password sign-in asks for a code (`isMfaVerified` tests it).

Transitions **[I]** (the Access code that writes them is closed): turning MFA on writes
`ENROLL` for every user it applies to; a confirmed enrolment writes `VERIFY`; an
administrator's reset writes `ENROLL` and deletes the secret; turning MFA off writes `NONE`
and deletes every secret. `SecurityServiceImpl.isMfaEnabled` treats every status but `NONE`
as enabled. Today's spec enum and `model.MFAStatus` constants follow the documented names;
ID-04 changes them, tracked by
[#2638](https://github.com/weaveplatform/artifactweave/issues/2638).

**Enablement (XR-18).** **Vendor:** the UI switch is "Enable Google Authenticator"
(Administration > User Management > Settings > Multi-factor Authentication); its Access
YAML key is `security.multi-factor-authentication.authenticators`, "feature is disabled if
unset", turned on with `["google"]`, beside `application-name` (default "JFrog Platform"),
"app name to display in Authenticator App". No REST surface is documented. Enrolment is
required at the next sign-in. The note on the security page sets the scope: "Multi-factor
authentication applies to all users who sign in to the JFrog Platform with a username and
password, including internal, LDAP, and Crowd users. It does not apply to users who sign in
through SSO (SAML, OAuth, or HTTP SSO)." ID-04 adds an artifactweave configuration key that
mirrors `authenticators`, named in ID-04 with its own rationale; no vendor name is invented
here. ID-04 named it `mfa.enabled` (a boolean, off by default): artifactweave has one
authenticator, so a list would carry no choice. Owner decision 35 (2026-12-22) keeps that
name.

**Enrolment (XR-19).** **Vendor:** the user scans a QR code with Google Authenticator and
completes enrolment with a code. JFrog documents no algorithm, digits, period or recovery
codes. artifactweave's choices **[I]**:

- TOTP per RFC 6238 over HMAC-SHA1, 6 digits, 30-second period, a 20-byte random secret
  (RFC 4226's recommended 160 bits): the defaults of the Key URI format, and the only
  values Google Authenticator, the one authenticator 7.x supports, reads, since it ignores
  the parameters.
- Enrolment returns the Key URI
  `otpauth://totp/<issuer>:<username>?secret=<base32>&issuer=<issuer>&algorithm=SHA1&digits=6&period=30`
  and the base32 secret as text, with no QR image (decision 8). The issuer is
  `artifactweave` (the vendor default "JFrog Platform" would name another product); the
  label is the folded username.
- The secret is shown once, on the enrolment page, sealed with `internal/platform/crypt`
  at rest, never returned again and never logged. The status becomes `VERIFY` only when a
  valid code confirms it; an unconfirmed secret expires with its page.
- No recovery codes: 7.x documents none, and an administrator's reset is the recovery.
- A `disable_ui_access` user cannot enrol, since enrolment is a browser sign-in; such a
  user stays `ENROLL` and works with tokens.

**Challenge (XR-20).** **[I]** A code is accepted for the current 30-second step or one
step either side (RFC 6238 § 5.2 allows one step of network delay). The last accepted step
is stored with the secret and a code for that step or an earlier one is refused, so a code
is used once. A wrong code counts toward the lock policy and the login suspension, like a
wrong password: six digits are guessable without that limit.

**Admin reset (XR-21).** **Vendor:** "select the specific user and in the Edit screen,
select Reset MFA Enrollment", and the KB gives the REST call
`DELETE /access/api/v1/auth/mfa/{username}/status` with an administrator's token. Decision
14 chose an admin-only form on `/ui/mfa` *if* 7.x had no REST surface; since it has one,
decision 18 supersedes it: artifactweave serves that route, administrators only, and
builds no `/ui/mfa` admin form. The
reset writes `ENROLL` and deletes the secret. An administrator who is not enrolled may
reset another user's MFA **[I]**: requiring their own enrolment would block recovery when
the only administrator has none. Its success status and body need a capture. Owner
decision 34 (2026-12-22) keeps 204 with no body until then: it is **unconfirmed against
7.161.26**, and a capture that shows another status replaces it.

**What MFA blocks (XR-22).** **Vendor:** research 05 item 1 lists Basic with a password
for "internal users, not when MFA is enabled"; Access's
`security.authentication.basic-authentication-enforce-mfa`, default false, "blocks all
internal password based authentication if multi-factor authentication is enabled"; and
`token.allow-basic-auth`, default false, refuses Basic on the create-token API.
**Source:** `assertUserAllowedToLoginWithMfaEnabled` refuses a non-UI password login for
every status but `NONE`, and `assertValidAuthInCaseMfaEnabled` refuses a `VERIFY` user's
non-token request, both with 403 "When multi-factor authentication is enabled only bearer
token is accepted"; access tokens pass both. artifactweave's choices **[I]**:

- For a user whose status is `ENROLL` or `VERIFY`, a verified password never
  authenticates an API request: Basic with an internal, LDAP or Crowd password, the
  encrypted password, and token creation authenticated by password all answer 403 with
  that message, as if the enforce flag were on (decision 21 sets the scope). A wrong password still answers 401 as
  today, so the refusal discloses MFA only to someone who holds the password.
- Access tokens (Bearer, Basic `user:<token>`, `X-JFrog-Art-Api` with a reference token)
  are unaffected; artifactweave has no API keys (DV-003).
- The 403 does not count toward the lock policy: the password was right.

**MFA, approval and external realms (XR-23).** IdP-side MFA passes through the IdP and
artifactweave adds no second factor to a SAML, OAuth or HTTP SSO sign-in (decision 2,
matching the vendor note above). On the approval page the password form asks a `VERIFY`
user for a code after the password, and sends an `ENROLL` user to enrol first **[I]**,
for internal, LDAP and Crowd users alike, as the vendor scope says (decision 21). This replaces
`Eligible`'s refusal of `MFAEnabled`; the code counts as XR-20 says.

**Federation (XR-24).** **Vendor:** Access Federation federates the users of external
providers, not their configurations. Today
[`identitysync/payload.go`](../../internal/access/core/identitysync/payload.go) `userFrom`
copies `MFA` from the sending peer. **[I]** Enrolment is instance-local (decision 15): a
receiving instance keeps its own status and secret for each user, a user it creates starts
at its own `NONE` or `ENROLL`, and the secret never leaves the instance that holds it.

## Decision register

| ID | Question | Answer | Class | Source | Consumer |
|---|---|---|---|---|---|
| XR-01 | Realm 7.x records for users created by SAML, OAuth, Crowd and HTTP SSO | `saml`, `oauth` (one realm for every providerType), `crowd`, `http-sso`; artifactweave adds the four constants and a created user carries its provider's realm | Source | org.artifactory.addon.sso.saml.SamlSsoAddon.REALM, org.artifactory.addon.oauth.OAuthSsoAddon.REALM, org.artifactory.addon.sso.crowd.CrowdAddon.REALM, org.artifactory.addon.sso.HttpSsoAddon.REALM | ID-02, SAML-02, OAUTH-02, CRWD-02, HSSO-02 |
| XR-02 | Auto-creation versus transient users, and a transient user's groups | SAML `auto_user_creation`, OAuth `persistUsers`, Crowd `auto_user_creation`, HTTP SSO `auto_create_user` (descriptor `noAutoUserCreation`, reversed); off means a transient user, nothing stored, acting in auto-join groups only and given no provider groups | Vendor | https://docs.jfrog.com/administration/docs/saml-sso, https://docs.jfrog.com/administration/docs/atlassian-crowd-and-jira-integration, https://docs.jfrog.com/administration/docs/http-sso, https://docs.jfrog.com/administration/docs/oauth-sso | ID-02 |
| XR-03 | Where each provider takes the username, folding, stability and verified email | Folded with FoldUsername; SAML NameID or `name_id_attribute`, transient NameID refused; GitHub `login`; OpenID `preferred_username`; Google verified `email`; UAA `user_name`; Crowd user name; HTTP SSO the `remote_user_request_variable` value; the provider's stable subject is recorded at first sign-in and a differing subject refused; email counts only when `email_verified` | Choice | [I] JFrog documents the NameID, GitHub `/user` and REMOTE_USER only; the rest stops renames and transient identifiers from taking over a user | ID-02, SAML-02, OAUTH-02, CRWD-02, HSSO-02 |
| XR-04 | Account linking, email matching, realm on linking, and internal administrators | Link by folded username only, never by email; realm unchanged; a stored administrator (direct or by group) of any other realm, LDAP included, is refused; OAuth's profile-page binding is not offered (decisions 11 and 20, 2026-12-21) | Choice | Decisions 11 and 20 (#2616, #2623, 2026-12-21); SAML signs in an existing internal user per https://docs.jfrog.com/administration/docs/saml-sso; LDAP precedent refreshDirectoryUser | ID-02 |
| XR-05 | Email source and refresh, and `allow_user_to_access_profile` | SAML `email_attribute` at every sign-in (created and internal users); OAuth verified email and Crowd email refresh own-realm users only; HTTP SSO none; stored as `profile_updatable`, and the profile is granted while the stored flag or the provider's current setting is on | Source | org.artifactory.security.SecurityServiceImpl.isProfileUpdatable; https://docs.jfrog.com/administration/docs/saml-sso | ID-02 |
| XR-06 | Group sources, matching, unknown groups, persistence, additions and auto-join | Exact case-sensitive match to existing groups, unknown ignored; persisted; by default a sign-in only adds and a group the IdP stops sending stays, as 7.x does for SAML; replacement only where 7.x has a control, Crowd `override_all_groups_upon_login` (replaces the Crowd-asserted set) and HTTP SSO `sync_ldap_groups` (LDAP-03 rule); [every other removal is SCIM's](45-scim-provisioning.md#decision-register) (SR-15), owned by P22; auto-join at creation only; OAuth maps none; SAML `ldap_group_settings` inert (decisions 12 and 19, 2026-12-21) | Choice | Decisions 12 and 19 (#2616, #2623, 2026-12-21); additions-only persistence from 7.116.0 per https://docs.jfrog.com/administration/docs/saml-sso; P22 in docs/implementation/plan.md | ID-02, ID-03, SAML-02, OAUTH-02, CRWD-02, HSSO-02 |
| XR-07 | Disabled, locked, invited or deleted users, and `disable_ui_access` | Refused after the provider answers, nothing published; a user deleted mid-flow is not re-created; `disable_ui_access` refuses every browser sign-in, SSO included | Choice | [I] account states apply to the account; re-creating a just-deleted user would undo an administrator | ID-02, ID-03 |
| XR-08 | Which providers count for the internal password default and for force-back-on | SAML, OAuth, Crowd and HTTP SSO count with LDAP, for both, once their sign-in ticket has landed; an inert setting never counts | Vendor | https://docs.jfrog.com/administration/docs/security-configuration and each provider page (Enabling X disables internal password authentication by default); counting for force-back-on is [I] as org.artifactory.util.SecurityUtils.isAnyExternalAuthEnabled defers to closed Access | ID-02, SAML-01, OAUTH-01, CRWD-01, HSSO-01 |
| XR-09 | Local-admin recovery when every IdP is down | Administrator access token, or the switch written on; the approval page's password form stays while the switch is on and asks no provider; nothing beyond those, the bootstrap administrator token is the break-glass credential | Choice | [I] ADR 0019 Constraints; https://docs.jfrog.com/administration/docs/security-configuration warns of lockout | ID-02, ID-03 |
| XR-10 | Identity-provider failure | Unreachable IdP, invalid or unsigned response, skew beyond 60 s, provider changed mid-flow: nothing published, no lock or suspension count, one 401 HTML page with no detail; a Crowd password refusal counts as a wrong password | Choice | [I] LDAP rule in research 05; ruling R8 skew | ID-02, ID-03, SAML-02, OAUTH-02, CRWD-02, HSSO-02 |
| XR-11 | Browser SSO session lifetime, cookie and restart | 30 min idle and 8 h absolute, keys `native_login.session_idle` and `native_login.session_lifetime`; cookie `aw_sso_session`, 32-byte secret stored as SHA-256, HttpOnly, SameSite=Strict, Path=/ui/native-login, Secure on HTTPS, no __Host- prefix; restart ends sessions (R2); exists only while native_login is enabled (decision 16, 2026-12-21) | Choice | [I] 7.x documents none; frontend.session.timeMinutes is token refresh; decision 16 (#2616, 2026-12-21) | ID-03 |
| XR-12 | Logout, issued tokens and provider logout | Ends the session and cancels its pending approvals; an approval already approved stays redeemable; issued tokens not revoked; SAML redirects to `logout_url`, no SLO messages; OIDC redirects to `end_session_endpoint` and accepts back-channel logout (VerifyLogout, each jti once); front-channel refused | Choice | [I] #262 kept; signed logout unsupported per https://docs.jfrog.com/administration/docs/saml-sso | ID-03, SAML-02, OAUTH-02 |
| XR-13 | Effect of a provider change, disable or delete | Ends that provider's SSO sessions and signs out their pending approvals at next use; an already-approved approval is not dropped but fails at redemption on the revision recheck (owner decision 23); issued tokens survive and are rechecked against the user at use | Choice | [I] compared with the LDAP rule in ADR 0019 | ID-02, ID-03 |
| XR-14 | Redirect, CSRF, flow binding and IdP-initiated SAML | URLs only from `native_login.origin`, return targets are paths on it; a CSRF-checked POST stores a single-use 300 s flow record bound to the SHA-256 of `aw_sso_state` (SameSite=Lax); state and RelayState carry only its handle; InResponseTo, issuer and nonce checked; IdP-initiated answers 303 to SP-initiated sign-in; the callback reads no cookie and answers 303 to a completion page that requires the matching `aw_sso_state` and renders consent (owner decision 22); form-action widens to provider origins | Choice | [I] ruling R8; 300 s from security.saml.request.cache per https://docs.jfrog.com/installation/docs/supported-access-configurations | ID-03, SAML-02, OAUTH-02 |
| XR-15 | Service-provider endpoints for configuring an IdP | SAML ACS `/ui/api/v1/auth/saml/loginResponse/<setting_name>` (legacy `/artifactory/ui/saml/loginResponse` answers 307 to it); SP entity ID the base URL, served as `native_login.origin`; OAuth redirect `/artifactory/api/oauth2/loginResponse` for every type; metadata at an artifactweave path | Vendor | https://docs.jfrog.com/administration/docs/saml-sso, https://docs.jfrog.com/administration/docs/oauth-sso, org.artifactory.ui.rest.resource.admin.security.saml.SamlLoginLogoutResource.loginResponse | ID-03, SAML-02, OAUTH-02 |
| XR-16 | Which realms may approve npm and Terraform logins | Stored internal, LDAP and Crowd users through the password form, and stored users with a SAML or OAuth SSO session; transient users refused with a page message; HTTP SSO not offered (decision 13, 2026-12-21) | Choice | Decision 13 and decision 4 (#2616, 2026-12-21) | ID-03, ID-04 |
| XR-17 | `mfaStatus` values and transitions | `NONE`, `ENROLL`, `VERIFY` as the source has them, not the documented `NONE, ENABLED, DISABLED`; on writes ENROLL, confirmed enrolment VERIFY, reset ENROLL, off NONE | Source | org.artifactory.security.UserMFAStatus, org.artifactory.security.SecurityServiceImpl.isMfaEnabled | ID-04 |
| XR-18 | Global MFA enablement setting and surface | UI Enable Google Authenticator; Access YAML `security.multi-factor-authentication.authenticators` (`["google"]`), with `application-name`; no REST surface; enrolment required at next sign-in; applies to internal, LDAP and Crowd password users, not SSO | Vendor | https://docs.jfrog.com/administration/docs/security-configuration, https://docs.jfrog.com/installation/docs/supported-access-configurations | ID-04 |
| XR-19 | TOTP parameters, Key URI, showing and confirming the secret, recovery codes | SHA1, 6 digits, 30 s, 20-byte secret; `otpauth://totp/<issuer>:<username>?secret=...&issuer=artifactweave&algorithm=SHA1&digits=6&period=30`, no QR (decision 8); shown once, sealed, VERIFY only after a valid code; no recovery codes; a disable_ui_access user cannot enrol | Choice | [I] Google Authenticator parameters; decision 8 (#2616) | ID-04 |
| XR-20 | Time-step window, replay and lock counting | One step either side; last accepted step stored and that step or earlier refused; wrong codes count toward lock and suspension | Choice | [I] RFC 6238 section 5.2 | ID-04 |
| XR-21 | Admin reset surface, authorisation and effect | `DELETE /access/api/v1/auth/mfa/{username}/status`, administrators only, writes ENROLL and deletes the secret; an unenrolled administrator may reset another user; no `/ui/mfa` admin form (decision 18, superseding decision 14, 2026-12-21) | Vendor | https://jfrog.com/help/r/artifactory-how-to-reset-mfa-for-a-single-user, https://docs.jfrog.com/administration/docs/security-configuration | ID-04 |
| XR-22 | Credentials MFA blocks, tokens, refusal | For ENROLL or VERIFY: Basic with an internal, LDAP or Crowd password, the encrypted password and password-authenticated token creation answer 403 When multi-factor authentication is enabled only bearer token is accepted, after the password verifies; access tokens unaffected; no lock count | Source | org.artifactory.security.SecurityServiceImpl.assertUserAllowedToLoginWithMfaEnabled; basic-authentication-enforce-mfa per https://docs.jfrog.com/installation/docs/supported-access-configurations | ID-04 |
| XR-23 | MFA with native approval and external realms | No second factor for SAML, OAuth or HTTP SSO (IdP's MFA); the password form asks a VERIFY user for a code and sends an ENROLL user to enrol, for internal, LDAP and Crowd users; replaces the refusal of MFAEnabled (decisions 2 and 21, 2026-12-21) | Choice | Decisions 2 and 21 (#2616, #2623, 2026-12-21); SSO exclusion per https://docs.jfrog.com/administration/docs/security-configuration | ID-03, ID-04 |
| XR-24 | MFA under identity federation | Instance-local: the receiving instance keeps its own status and secret, a created user starts at its own status, the secret never replicates (decision 15, 2026-12-21) | Choice | Decision 15 (#2616, 2026-12-21); today internal/access/core/identitysync/payload.go userFrom copies MFA | ID-04 |

## Acceptance matrix for the implementing tickets

These are cases each ticket must prove, not runs this page performed.

| Ticket | Negative and boundary cases |
|---|---|
| ID-02 | Each provider creates its realm (XR-01); auto-creation off leaves nothing stored and auto-join groups only (XR-02); a SAML transient NameID, a missing claim, an unverified Google email and a changed subject for a known username are refused (XR-03); a matching email never links, a stored internal or LDAP administrator's name is refused, a non-administrator's name links with its realm unchanged (XR-04); email refresh by realm and profile from the current setting (XR-05); unknown groups ignored, case differences not matched, a sent group added, a group the IdP stopped sending kept (XR-06); disabled, locked, invited and mid-flow-deleted users publish nothing (XR-07); an inert provider setting never writes the switch off, the last provider disabled writes it on (XR-08); the admin token and the switch recover with every IdP down (XR-09); IdP failures count toward no lock (XR-10); a provider change ends its sessions (XR-13). |
| ID-03 | Session idle and absolute expiry at the boundary, restart ends sessions, cookie attributes and path (XR-11); logout cancels pending approvals, leaves an approved one redeemable and revokes no token (XR-12); a provider change signs out pending approvals and an approved one fails at redemption (XR-13); a forged, replayed, expired or other-browser flow record, wrong RelayState or state, other-host return target and an IdP-initiated response (303) are refused, and Host or forwarded headers never change a URL (XR-14); SSO sign-in absent while native_login is off (XR-11); a transient user sees the refusal message, a disable_ui_access user is refused, LDAP and Crowd users approve through the form (XR-16). |
| ID-04 | Status transitions on, enrol, reset and off (XR-17); enrolment required at next sign-in, SSO users never challenged (XR-18, XR-23); Key URI exact, secret never returned twice or logged, unconfirmed secret not VERIFY, disable_ui_access cannot enrol (XR-19); codes one step either side accepted and two refused, a reused step refused, wrong codes lock (XR-20); reset by a non-administrator refused, by an unenrolled administrator accepted (XR-21); Basic, encrypted password and password token creation answer 403 for ENROLL and VERIFY users, wrong password 401, tokens unaffected (XR-22); the approval form asks for a code (XR-23); a federated peer's status and secret never overwrite the receiver's (XR-24). |
| SAML-02 | ACS at the documented path and the 307 from the legacy one (XR-15); InResponseTo and issuer mismatches, replayed assertion, SHA-1, skew beyond 60 s refused (XR-10, XR-14); NameID rules (XR-03); groups exact and added only (XR-06); logout redirect to `logout_url` with no SLO message processed (XR-12). |
| OAUTH-02 | One redirect path for every type (XR-15); state, nonce and PKCE bound to the flow record (XR-14); claims per type and verified email (XR-03); no groups mapped (XR-06); end-session redirect, back-channel logout with a reused jti refused, front-channel absent (XR-12). |
| CRWD-02 | Realm `crowd`, transient users with auto-creation off (XR-01, XR-02); a Crowd outage counts toward no lock and a Crowd refusal does (XR-10); groups added only with `override_all_groups_upon_login` off and the Crowd-asserted set replaced with it on (XR-06); MFA applies to Crowd passwords (XR-22, XR-23). |
| HSSO-02 | Realm `http-sso` and the `remote_user_request_variable` value folded (XR-01, XR-03); `sync_ldap_groups` following LDAP-03's rule and stored only for created users (XR-06); not offered for approval (XR-16); trusted-peer rules are HSSO-02's own. |

## Open facts versus decisions

**Vendor facts that need a live capture before P21 claims parity** (each also in
[research 12](12-open-questions.md#captures-still-needed-against-a-live-artifactory)):

- The `realm` the legacy user read shows for SAML, OAuth, Crowd and HTTP SSO users (XR-01).
- Whether an OAuth sign-in signs in an unbound internal user of the same name (XR-04).
- What `override_all_groups_upon_login` replaces, and what `name_id_attribute` names
  (XR-06, XR-03).
- Which providers Access's `isAnyExternalProviderEnabled` counts (XR-08).
- The `mfaStatus` values the legacy user read shows for an unenrolled and an enrolled user,
  against the documented `NONE, ENABLED, DISABLED` (XR-17).
- The status and body of `DELETE /access/api/v1/auth/mfa/{username}/status` (XR-21).
- What Basic with an MFA user's password answers with `basic-authentication-enforce-mfa`
  at its default, false (XR-22).

**Decisions made here** are every `Choice` row; the owner decisions they follow are
dated in the register. No row is left to the maintainer.

**Contradiction with implemented behaviour:** the security spec's `mfaStatus` enum and
`model.MFAStatus` name `ENABLED` and `DISABLED`, which 7.161.26 never writes (XR-17). The
wire is unaffected today, since artifactweave always answers `NONE`;
[#2638](https://github.com/weaveplatform/artifactweave/issues/2638) tracks the change for
ID-04, which made it: the spec and `model.MFAStatus` now name `NONE`, `ENROLL` and
`VERIFY`. Until a capture records it, the reset answers 204 with no body, as the other
admin actions on a user (`POST /access/api/v2/users/{username}/unlock`) do (decision 34;
unconfirmed against 7.161.26).
