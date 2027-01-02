# 0019: Human authentication tiers

Status: Accepted (2026-12-10)

Implementation status (2026-12-27): **implemented in P4 (Done 2026-10-14), P12 (Done 2026-11-23), P21 (qualified on merged main; [qualification record](../../implementation/p21-qualification.md)) and P22 (implemented; no separate qualification)** ([Build status](../../implementation/plan.md#build-status)). Local identity, workload OIDC exchange, LDAP, SAML, human OIDC/OAuth, Crowd, HTTP SSO, browser approval through them, MFA and SCIM provisioning with its lifecycle effects are delivered. Local npm and Terraform approval also shipped with its [security review](https://github.com/weaveplatform/artifactweave/issues/262#issuecomment-7211767957). P21 delivered approval with external identity providers and enterprise session policy, and P22 delivered SCIM and its lifecycle effects. The Okta and Microsoft Entra ID evidence for SCIM is scripted: replays of each provider's documented requests, not runs against either hosted service. P21's contracts are settled in [research 44](../44-external-identity-sessions-mfa.md) (2026-12-21), and its tickets have merged.

Checked against: Artifactory 7.161.26

## Context

Artifactory authenticates people through LDAP, SAML, Crowd, HTTP SSO and OIDC, provisions
them through SCIM, and the Terraform providers manage all of those settings
(`artifactory_ldap_setting_v2`, `platform_saml_settings`, `platform_scim_*`,
`platform_crowd_settings`, `platform_http_sso_settings`, `platform_oidc_configuration`).
The current implementation serves developers using package clients and administrators
using the CLI and Terraform. Browser login and provisioning also serve those users;
neither requires the full administrative web console planned for P39.

## Decision

Implementation sequence, governed by the
[capability roadmap](../../implementation/capability-roadmap.md):

- **Implemented through P8:** local users and groups, access tokens, OIDC token exchange for
  CI workload identity (`/access/api/v1/oidc` configurations, identity mappings and the
  token exchange endpoint), because CI pipelines use it to obtain tokens without stored
  secrets.
- **P12:** LDAP bind and group synchronisation through the Access LDAP endpoints.
- **P21:** browser and native-client approval flows, SAML, human OIDC/OAuth, Crowd,
  HTTP-SSO, MFA and session policy. Workload OIDC exchange does not implement human login.
- **P22:** SCIM discovery, user/group provisioning, updates and deprovisioning, including
  permission and token consequences. SCIM is an identity lifecycle API, independent of
  the full web console.

**Delivered (owner: P21).** SAML, human OIDC/OAuth, Crowd, HTTP SSO, browser approval through them and MFA. OAuth sign-in ([OAUTH-01](https://github.com/weaveplatform/artifactweave/issues/2625) settings, [OAUTH-02](https://github.com/weaveplatform/artifactweave/issues/2633) sign-in) goes through native-login approval only, in `access/adapters/oidcidp` over coreos/go-oidc and x/oauth2, with no google or go-github client library, and includes OIDC end-session redirect and back-channel logout. MFA ([ID-04](https://github.com/weaveplatform/artifactweave/issues/2631)) covers internal, LDAP and Crowd password sign-ins.
**Delivered (owner: P22).** SCIM discovery, user and group provisioning, updates and deprovisioning with their permission and token consequences ([SCIM-01](https://github.com/weaveplatform/artifactweave/issues/2684), [SCIM-02](https://github.com/weaveplatform/artifactweave/issues/2685), [SCIM-03](https://github.com/weaveplatform/artifactweave/issues/2686), [SCIM-04](https://github.com/weaveplatform/artifactweave/issues/2687), [SCIM-05](https://github.com/weaveplatform/artifactweave/issues/2688), [LIFE-01a](https://github.com/weaveplatform/artifactweave/issues/2689), [LIFE-01b](https://github.com/weaveplatform/artifactweave/issues/2690), [LIFE-02](https://github.com/weaveplatform/artifactweave/issues/2691), [LIFE-03a](https://github.com/weaveplatform/artifactweave/issues/2692), [LIFE-03b](https://github.com/weaveplatform/artifactweave/issues/2693) and [LIFE-04](https://github.com/weaveplatform/artifactweave/issues/2694)). The filter and PATCH-path grammar is parsed by `github.com/scim2/filter-parser/v2`, with resources, evaluation, PATCH and discovery in `access/core/scim` over the generated server and no SCIM framework; deactivation and deletion delete tokens in the write's transaction and end sessions and approvals when it commits. The Okta and Entra sequences are scripted and the Terraform provider runs for real ([QUA-01](https://github.com/weaveplatform/artifactweave/issues/2695), [QUA-02](https://github.com/weaveplatform/artifactweave/issues/2696)). See the [plan](../../implementation/plan.md#p22-scim-and-identity-lifecycle) and the [operator guide](../../operations/scim.md).
The Crowd settings are managed since CRWD-01
([#2626](https://github.com/weaveplatform/artifactweave/issues/2626)) at
`/access/api/v1/crowd` and `security.crowdSettings`, administrators only, the application
password sealed and never returned. Since CRWD-02
([#2634](https://github.com/weaveplatform/artifactweave/issues/2634)) enabling them signs
Crowd users in with their Crowd password and, unless `direct_authentication` is on, through
the Crowd SSO cookie on the approval page, and the first enabling write turns the
never-written internal password switch off; the administrator's token keeps working while
Crowd is down ([research 05](../05-platform-identity-and-security-apis.md#crowd-login)). The SAML settings are managed since SAML-01
([#2624](https://github.com/weaveplatform/artifactweave/issues/2624)), administrators only,
and sign in through native login's approval page since SAML-02
([#2632](https://github.com/weaveplatform/artifactweave/issues/2632)); see Implementation
status. OAuth sign-in is served since OAUTH-02 ([#2633](https://github.com/weaveplatform/artifactweave/issues/2633)). SCIM is served: discovery since SCIM-02 ([#2685](https://github.com/weaveplatform/artifactweave/issues/2685)), users since SCIM-04 ([#2687](https://github.com/weaveplatform/artifactweave/issues/2687)) and groups since SCIM-05 ([#2688](https://github.com/weaveplatform/artifactweave/issues/2688)). HTTP SSO signs in the user a trusted
reverse proxy names since HSSO-02
([#2635](https://github.com/weaveplatform/artifactweave/issues/2635),
[research 05](../05-platform-identity-and-security-apis.md#http-sso-login)). LDAP
connections are managed since LDAP-01
([#1832](https://github.com/weaveplatform/artifactweave/issues/1832)), administrators only,
their manager passwords sealed and never returned, LDAP-02
([#1833](https://github.com/weaveplatform/artifactweave/issues/1833)) authenticates Basic
logins and tests connections against the directory
([research 05](../05-platform-identity-and-security-apis.md#ldap-login)), and LDAP-03
([#1834](https://github.com/weaveplatform/artifactweave/issues/1834)) synchronises LDAP
groups and makes them each fresh login's memberships
([research 05](../05-platform-identity-and-security-apis.md#ldap-groups)). That response describes
unfinished work, not an exclusion; their Terraform resource names remain inventoried in
[10-scope-and-tiers](../10-scope-and-tiers.md).

### Native approval contract (#262)

Local password approval is a small server-rendered HTML surface shared by npm web
login and Terraform `login.v1`; it requires no JavaScript or general console.
`native_login.enabled` defaults to false. Enabling it requires the explicit
`native_login.origin`: a browser-canonical HTTPS origin: lower-case ASCII DNS/punycode or canonical IP,
with no userinfo, path, query, fragment, default port or zero-padded port.
This matches [RFC6454 origin serialization](https://www.rfc-editor.org/rfc/rfc6454.html#section-6.2); ambiguous numeric IPv4 forms, expanded IPv6 and zone identifiers are refused.
HTTP is allowed only on loopback for local development. Request Host, forwarded
headers and the Artifactory base-URL override never choose approval or token URLs.
The configured origin must be the origin the browser actually uses, including its
external port. The forms require that exact Origin and a session-bound CSRF value.

The process owns at most 1,024 outstanding approvals. Pending requests expire after
two minutes; authenticated consent starts a separate one-minute token-delivery or
authorization-code lifetime. Browser cookies are HttpOnly, SameSite=Strict, scoped
to the approval path and Secure on HTTPS, with a five-minute maximum age; server
state expires sooner with its approval. Password authentication rotates both the
session and CSRF capabilities. Browser, polling and code capabilities are distinct.
No password or issued access token is retained in approval state. Restart cancels
all approvals and browser sessions; normal stored P4 access tokens survive it.
This is a single-process contract, with no claim of shared HA sessions.

Only internal accounts eligible for interactive access may use this flow.
`disable_ui_access` is enforced independently of ordinary API access. With
`mfa.enabled` on, a password sign-in on the approval page is followed by a TOTP code
step (XR-23, P21 ID-04, below).
LDAP, Crowd, SAML and OAuth users reach approval through the realms XR-16 admits (ID-03). Existing password policy, lock,
suspension and API restrictions still apply. A browser password login uses the
existing UI context under REQUIRED password encryption; ordinary Basic requests
retain their existing refusal. Identity and current repository access are checked
again under the shared administration guard before consent and token issuance.
An npm approval also binds repository incarnation, class and project ownership,
so recreation or transfer cannot adopt an earlier approval. No transaction spans
password authentication that might perform directory I/O.

An approval or code has one redemption winner, including concurrent requests.
The service consumes the capability before its guarded token transaction; an
issuance failure or lost success response requires a new login and cannot mint a
second token. Tokens use the current user's ordinary P4 scope, are revocable,
have `npm.login_token_expiry` as their finite lifetime (also for the shared
Terraform flow), and include no refresh token. Browser sign-out cancels its
pending approval; revoking an already issued client token uses the existing token
API or npm logout.

Enabled npm start returns absolute `loginUrl` and `doneUrl`; pending polling
returns JSON 202 with `Retry-After: 5`, then JSON 200 with `token` on redemption.
Unknown, expired, denied and consumed capabilities receive the same 400 response;
capacity refusal is 429. HEAD does not redeem a token. Disabled npm behavior
remains the existing unauthenticated 401 / authenticated 405; explicit legacy
login remains available. Enabled Terraform discovery adds an object `login.v1`
beside all existing registry/backend entries. Its public client is
`terraform-cli`, with `grant_types: [authz_code]`, S256 PKCE and callback ports
10000–10010. Only exact `http://localhost:<port>/login` callbacks are accepted;
the redirect carries a one-use code and the original state, never an access
token. The form token exchange binds that same client, callback and verifier.
Invalid exchange answers OAuth `invalid_grant`, with no refresh grant. Denial
redirects `access_denied`; Terraform 1.17.1 keeps waiting without a code, so its
operator must cancel the command. Disabled discovery omits `login.v1`, retaining
the pasted-token fallback.

The TTLs, setting, routes, failure statuses, bounded storage and response-loss
semantics above are artifactweave choices, not captured 7.x facts. The pinned
client contracts and vendor evidence are separated in the
[native browser login contract audit](../native-browser-login-contract-audit.md).
Security review covers the browser/session boundary, exact origin and redirect
binding, replay/concurrency, expiry, current authority, HTML escaping and secret
handling. It is required acceptance evidence for #262.

### External identities and browser SSO (P21)

[Research 44](../44-external-identity-sessions-mfa.md) settles these as decisions; each links its register row. ID-02
publishes external identities; ID-03 (#2630) implements the browser sign-in, the SSO
session and the provider port described under "Implemented by ID-03" below; the provider
sign-in tickets (SAML-02, OAUTH-02, CRWD-02) add the protocols.

- **Realms** ([XR-01](../44-external-identity-sessions-mfa.md#external-realms-and-users)): a created user carries `saml`,
  `oauth` (every provider type), `crowd` or `http-sso`, the 7.161.26 add-ons' values.
- **Auto-creation** (XR-02): each provider's switch off means a transient user, nothing
  stored, acting in the auto-join groups only.
- **Usernames** (XR-03): folded like local names; SAML NameID (never a transient one) or
  `name_id_attribute`, GitHub `login`, OIDC `preferred_username`, Google's verified
  `email`, UAA `user_name`, the Crowd name, the HTTP SSO variable. The provider's stable
  subject is recorded at first sign-in, and a later sign-in with another subject for that
  name is refused.
- **Linking** ([XR-04](../44-external-identity-sessions-mfa.md#account-linking-and-name-conflicts)): by folded username only,
  never by email; the realm is unchanged; a stored administrator of another realm is
  refused (owner decisions 11 and 20), LDAP-realm administrators included.
- **Email and profile** (XR-05): SAML's `email_attribute` at every sign-in; other providers
  refresh their own realm's users; the profile is open while the stored flag or the
  provider's current setting is on.
- **Groups** ([XR-06](../44-external-identity-sessions-mfa.md#group-mapping)): exact matches
  to existing groups, persisted (owner decision 12). By default a sign-in only adds and a
  group the IdP stops sending stays, as 7.x does (owner decision 19); only 7.x's own
  controls replace, Crowd's `override_all_groups_upon_login` and HTTP SSO's LDAP group
  lookup. Every other removal belongs to SCIM in P22. OAuth maps none.
- **Unusable accounts** (XR-07): disabled, locked, invited and mid-flow-deleted users
  publish nothing; `disable_ui_access` refuses every browser sign-in.
- **Internal passwords** ([XR-08](../44-external-identity-sessions-mfa.md#internal-passwords-recovery-and-identity-provider-failure)),
  **recovery** (XR-09) and **failure** (XR-10): see Constraints. An IdP failure publishes
  nothing, counts toward no lock, and shows one 401 page.
- **SSO session** ([XR-11](../44-external-identity-sessions-mfa.md#browser-sso-sessions-and-logout)): `aw_sso_session`, a
  32-byte secret stored as its SHA-256, HttpOnly, SameSite=Strict,
  `Path=/ui/native-login`, Secure on HTTPS; 30 minutes idle and 8 hours absolute through
  `native_login.session_idle` and `native_login.session_lifetime`; in-process, ended by
  restart; only while `native_login.enabled` is on with its origin (owner decision 16).
- **Logout** (XR-12): ends the session, cancels its pending approvals, leaves an approval
  already approved redeemable and revokes no issued token. SAML redirects to `logout_url`
  without Single Logout messages; OIDC redirects to `end_session_endpoint` and accepts
  back-channel logout; front-channel logout is refused.
- **Provider changes** (XR-13): end that provider's sessions and sign out their pending
  approvals; an approval already approved is not dropped but fails at redemption, whose
  recheck sees the changed settings revision, so nothing is issued (owner decision 23);
  issued tokens survive.
- **Redirects and CSRF** ([XR-14](../44-external-identity-sessions-mfa.md#redirects-csrf-and-the-trusted-origin)): every URL
  from `native_login.origin`; a single-use, 300-second flow record bound to the
  `aw_sso_state` cookie (SameSite=Lax); `state` and RelayState carry only its handle;
  IdP-initiated SAML answers 303 to the SP-initiated flow. The binding is checked on the
  completion page, not at the callback (owner decision 22): a forged or fed callback
  publishes only the attacker's own identity, and the victim's browser, holding no
  matching `aw_sso_state`, has its completion refused.
- **Endpoints** (XR-15): the SAML ACS at `/ui/api/v1/auth/saml/loginResponse/<setting_name>`
  and the OAuth redirect at `/artifactory/api/oauth2/loginResponse`, as 7.x documents them.
- **Approval eligibility** ([XR-16](../44-external-identity-sessions-mfa.md#native-approval-through-an-external-identity)):
  stored internal, LDAP and Crowd users through the password form, and stored users with
  a SAML or OAuth session; transient users are refused with a page message (owner
  decision 13); HTTP SSO is not offered.

Implemented by ID-03 (#2630):

- **Routes.** `POST /ui/native-login` gains `action=sso` with a `provider` value
  (`kind:name`), which answers 303 to the provider's `Redirect` URL only when its origin is
  one the provider declares. `GET /ui/native-login/sso/complete?c=…` finishes a sign-in and
  renders consent directly. Each adapter's callbacks are public only at the patterns it
  declares; `CheckAdapters` refuses any outside `/ui/` except the 7.x OAuth redirect, which every
  provider type shares, and the legacy SAML ACS.
- **Cookies.** `aw_sso_state` (HttpOnly, SameSite=Lax, `Path=/ui/`, `Max-Age=300`, Secure on
  HTTPS) binds a sign-in to its browser; `aw_sso_session` (HttpOnly, SameSite=Strict,
  `Path=/ui/native-login`, `Max-Age` the absolute lifetime, Secure on HTTPS) is the session.
  `aw_native_session` is unchanged.
- **Flow binding.** The IdP callback carries no cookie: it consumes the single-use state
  (five minutes), publishes the assertion and answers 303 to the completion page with a
  single-use, one-minute completion handle. That page consumes the handle only with the
  matching `aw_sso_state`, which a Lax cookie still rides on after a cross-site return, so
  a completion fed to another browser (login CSRF) is refused. No SameSite=None cookie
  is used (owner decision 22).
- **Bounds.** Approvals, pending sign-ins and completions share 1,024 entries; sessions have
  their own 1,024; one session signs in at most 64 approvals at a time.
- **Rechecks.** Every `Open` and `Consent` of an SSO-signed approval asks the provider's
  optional `Revalidator`, outside any transaction, then runs the guarded check. A refusal,
  including a provider settings change (XR-13), ends the session and signs its unapproved
  approvals out; a store or guard failure ends nothing.
- **Keys.** `native_login.session_idle` (30m) and `native_login.session_lifetime` (8h).

Deliberate changes to the #262 contract above:

- XR-11 adds the SSO session beside each approval's `aw_native_session`; the approval's
  two-minute and one-minute lifetimes are unchanged.
- XR-12 keeps "Browser sign-out cancels its pending approval" and states that an approval
  already approved stays redeemable after sign-out.
- XR-14 widens the approval page's `form-action` to each enabled provider's declared
  origins.
- XR-16 replaces "Only internal accounts": LDAP, Crowd and SSO-session users may approve.
- XR-23 replaces the refusal of an account recorded as MFA=ENABLED with a code challenge.

### Multi-factor authentication (P21)

From [research 44](../44-external-identity-sessions-mfa.md#multi-factor-authentication); ID-04 implements it.

- **Statuses** (XR-17): `NONE`, `ENROLL`, `VERIFY`, as 7.161.26's `UserMFAStatus` has
  them, not the documented `ENABLED` and `DISABLED`
  ([#2638](https://github.com/weaveplatform/artifactweave/issues/2638)).
- **Enablement** (XR-18): the vendor setting is Access's
  `security.multi-factor-authentication.authenticators`; it covers internal, LDAP and Crowd
  password sign-ins, not SSO; enrolment is required at the next sign-in.
- **Enrolment** (XR-19): TOTP, SHA1, 6 digits, 30 seconds; an `otpauth://` URI and no QR
  image (owner decision 8); the secret shown once and sealed; no recovery codes; a
  `disable_ui_access` user cannot enrol.
- **Challenge** (XR-20): one step either side, each step once, wrong codes count toward
  the lock policy.
- **Reset** (XR-21): `DELETE /access/api/v1/auth/mfa/{username}/status`, administrators
  only, as JFrog's KB documents, and no `/ui/mfa` admin form (owner decision 18,
  superseding decision 14); an administrator who is not enrolled may reset another user.
- **Blocked credentials** (XR-22): for `ENROLL` and `VERIFY` users a verified password
  never authenticates an API request (403 "When multi-factor authentication is enabled
  only bearer token is accepted"); access tokens are unaffected.
- **Approval and external realms** (XR-23): IdP-side MFA passes through the IdP (owner
  decision 2); MFA covers internal, LDAP and Crowd password sign-ins (owner decision 21),
  and the approval page's password form asks for a code.
- **Federation** (XR-24): enrolment is instance-local and the secret never replicates
  (owner decision 15).
- **As implemented** ([ID-04](https://github.com/weaveplatform/artifactweave/issues/2631)):
  the switch is the config key `mfa.enabled`, off by default, since artifactweave has no
  Access configuration document for the vendor setting. The status is derived, never
  stored: `NONE` with the switch off or for a SAML, OAuth or HTTP SSO user, `ENROLL` with
  no confirmed enrolment, `VERIFY` with one; an enrolment is a sealed `user_mfa` row
  (seal purpose `user_mfa.secret`), and every one is deleted at a start with the switch
  off. Enrolment is `/ui/mfa`: password sign-in, the secret and key URI shown once, a
  confirming code; its cookie `aw_mfa_session` is Strict, scoped to the page and lasts
  five minutes. The approval page's password form signs nobody in until the code of the
  user who signed in verifies (`mfaUser`); a later sign-in clears the pass. The policy
  fails closed: an unreadable enrolment or a policy error refuses the sign-in. Only the
  two pages' own password checks carry the approval marker, so no API request can, and
  the `Request-Agent: artifactoryUI` header lifts nothing.

### SCIM provisioning (P22)

[Research 45](../45-scim-provisioning.md) holds the contract; each decision below names
its row of the [decision register](../45-scim-provisioning.md#decision-register). The
operations answer 501 until their tickets land.

- **Surface and access (SR-01 to SR-03):** sixteen operations under
  `/access/api/v1/scim/v2`, as 7.x documents them from 7.17.0 (discovery from 7.127.0)
  for Okta and Entra. There is no enable switch: an administrator, or a token scoped
  `system:identities:r` for a read (discovery included), `:w` for POST, PUT and PATCH and
  `:d` for DELETE. Requests are `application/scim+json` or `application/json`; answers are
  `application/scim+json`, except the two Schemas reads.
- **Errors (SR-04):** every status under the SCIM prefix carries the RFC 7644 error body,
  with a `scimType` where the RFC defines one.
- **Identity (SR-05):** a resource's `id` is its name, the folded user name or the exact
  group name. Neither can be renamed: a PUT or PATCH naming another answers 400
  `mutability`. The `externalId` of a user and of a group is stored, returned and
  filtered (a user's as captured on JFrog 7.184.0), and identifies nobody here.
- **Users (SR-06 to SR-11):** SCIM stores the user name, one email, the `externalId` and
  `active`, and ignores every other attribute; a password is never stored. A create without an email
  stores a user who has none, as captured on JFrog 7.184.0; only SCIM may create one. `active` is false only for a
  disabled user, and setting it true never unlocks a locked one. A created user is
  `internal`, has no password and `internal_password_disabled` on, and joins the auto-join
  groups; an existing name in any letter case answers 409. A PUT changes the email, the
  `externalId` and the status only and never creates. A PATCH takes the forms Okta and Entra send. A DELETE
  does what `identity.Service.DeleteUser` does.
- **Protected principals (SR-12):** SCIM reads every user and writes no administrator,
  direct or through a group, nor the built-in `admin` and `anonymous`; it refuses every
  write to a group with administrator privileges and cannot set that privilege. It may
  add or remove an administrator as a member of an ordinary group.
- **Lists and limits (SR-13, SR-20):** the RFC 7644 filter grammar over the stored
  attributes, with the `userName eq` and `displayName eq` lookups served by one read; a
  default page of 100 and a maximum of 1000; bounded filter length and nesting, operations
  per PATCH and members per request.
- **Groups (SR-14, SR-15):** members are user names. SCIM is authoritative for a group it
  writes: a PUT or a PATCH `replace` sets the member list exactly. A group PATCH answers
  204. A membership change deletes no token. A DELETE drops the group's grants with it.
- **Discovery (SR-16):** PATCH and filter supported; bulk, sort, ETag and password change
  not; one OAuth bearer token scheme; the User and Group resource types and schemas.
- **Clients (SR-17, SR-18, SR-21 to SR-25):** the request forms and sequences of Okta and
  Entra and the calls of the Terraform provider's two SCIM resources, from their
  published documentation and source.
- **Repeats (SR-19):** a repeated create answers 409 and a repeated delete 404; a removal
  of a member who is not in the group is not an error; no `ETag` is honoured.

### Libraries (owner decisions, 2026-12-21)

- **SAML:** `github.com/crewjam/saml` `x/samlsp`, with `github.com/russellhaering/goxmldsig`
  at v1.6.1 or later, for its maintained SP flow and signature verification. The latest
  tag, v0.6.3, has no `x/` tree, so ruling R7 pins the commit infraweave uses,
  `v0.6.4-0.20261113124236-7dcc89e61df7`, until a tag contains `x/`. SAML-02
  ([#2632](https://github.com/weaveplatform/artifactweave/issues/2632)) confirms that pin
  with goxmldsig v1.6.1, beevik/etree v1.8.1, `code.dny.dev/ssrf` v0.3.0 and clockwork
  v0.5.0. The 83 commits from v0.6.3 to it (to 2026-11-13) add `x/samlsp` and
  `x/samlidp`, protocol-only SP and IdP APIs, and harden what SAML-02 relies on: per-provider
  clock skew, a replay record that shares the Config's clock, SHA-1 refused in signatures
  and signed metadata, AES-CBC and SHA-1 key transport refused by default, CBC padding
  checked in constant time, the Response issuer required when signed or encrypted, the
  Destination checked against the ACS host, a refusal of a Response from an IdP other than
  the one asked (`WithExpectedIssuer`), `Assertion.SubjectKey`, AuthnRequests signed
  whenever the metadata says so, internal errors logged instead of sent to the client, and
  default HTTP clients that reach only public addresses. `x/samlsp`'s API may still change;
  the exact pin is what makes depending on it acceptable.
- **Human OIDC and OAuth:** `github.com/coreos/go-oidc/v3` v3.22.0 with
  `golang.org/x/oauth2`, for ID-token verification and back-channel logout; GitHub through
  x/oauth2's `endpoints.GitHub` plus its `/user` API.
- **TOTP:** own RFC 6238/4226 code on `crypto/hmac` and `crypto/subtle`: a few lines with
  constant-time comparison, and no QR library is needed.
- **Crowd:** an own `net/http` client; no maintained Go client exists.
- **HTTP SSO:** no library; trust comes from the TCP peer address against configured
  CIDRs, never `chi/middleware.RealIP`, which would believe a forwarded header.
- **SCIM filters and PATCH paths:** `github.com/scim2/filter-parser/v2` v2.3.1, parser only (owner decision 36); its requirement `github.com/q-uint/parser` v0.3.1 is indirect (P22 ruling R28).

Each implementing ticket adds its module and confirms the version here.

## Rationale

Local identities and workload exchange establish the token and permission model first.
Federated human login then gives developers authenticated browser approval and token
issuance, while SCIM keeps accounts and group membership aligned with an external
directory. These capabilities have consumers without a full product UI; the earlier
UI-based exclusion is replaced by [decision 0042](0042-capability-scope-and-supersession.md).

**Alternatives considered:**
- *Implementing every provider in the initial identity phase*: increases the first
  phase's delivery scope; the remaining providers have explicit phase owners instead.

## Constraints

- LDAP and federated login must keep a local administrator fallback. With internal password
  login enabled, LDAP-02 checks the internal password before any directory, so the local
  administrator can log in while every directory is unreachable. The same holds for
  SSO: the approval page keeps its internal password form while the switch is on, and an
  administrator access token or the switch written on recovers with every identity
  provider down; no further break-glass credential is added
  ([XR-09](../44-external-identity-sessions-mfa.md#internal-passwords-recovery-and-identity-provider-failure)).
- **Conflict with 7.x's internal password default (CFG-04,
  [#1828](https://github.com/weaveplatform/artifactweave/issues/1828)).** From 7.104,
  enabling LDAP turns "Disable Internal Password Login" on by default, and 7.x exempts no
  one but the UI-only list of "Internal users allowed to use basic authentication".
  artifactweave follows 7.x: the first enabled connection turns internal password login
  off while the switch was never written, and the local administrator's password stops
  working with everyone else's. The fallback this constraint asks for is therefore not
  the internal password by default but either of: an administrator access token, which
  the switch never affects; or the switch written on
  (`PUT /access/api/v1/config/security/authentication/basic_authentication_enabled`),
  before the connection is enabled or afterwards with a token, which no connection write
  overwrites. With the switch on, the ordering above still holds. Once no connection is
  enabled the switch goes back on, as 7.161.26's
  `SecurityUtils.forceEnableBasicAuthIfNeeded` writes it, so internal passwords cannot be
  locked out with no provider to replace them (#2495). An installation without LDAP sees
  no change
  ([research 05](../05-platform-identity-and-security-apis.md#internal-password-login)).
  SAML, OAuth, Crowd and HTTP SSO count like LDAP, for the default and for writing the
  switch back on, once each provider's sign-in ticket has landed (HTTP SSO's has, HSSO-02:
  enabling it writes a never-written switch off); an inert setting never
  counts ([XR-08](../44-external-identity-sessions-mfa.md#internal-passwords-recovery-and-identity-provider-failure)).
  Registered external providers (`access/core/federated`, ID-02) are counted at both
  force-on sites: at login (the authenticator's `forceInternalPasswords`, its switch-off
  branch and the recheck) and at LDAP writes (`ldap.Service.ExternalEnabled`, through the
  Access LDAP API and the descriptor), so disabling the last LDAP connection keeps the
  switch off while an external provider is enabled. Until a sign-in ticket registers its
  kind's source, none is registered and nothing changes.
- SAML sign-in (SAML-02, [#2632](https://github.com/weaveplatform/artifactweave/issues/2632))
  is implemented: the ACS and SP metadata routes exist only while native login is enabled,
  no metadata transaction is open while a Response is verified or while ID-03's completion
  runs, the replay record and the sign-in records are process-local (P35 shares them across
  nodes), and an enabled setting counts toward the internal password default only while it
  can sign users in ([research 05](../05-platform-identity-and-security-apis.md#saml-sign-in)).
- Administrators set LDAP precedence with `POST /access/api/v1/ldap/settings/reorder`.
  The complete list of connection keys commits as one preference. Login and group
  synchronization try enabled directories in that order. Recent password logins
  recheck precedence before using a cached bind or publishing a directory answer.
  Stores without a saved preference use key order. Connections added after a
  reorder follow the saved keys in key order.
- No metadata transaction spans directory I/O: the directory answers first, then one
  guarded transaction rechecks the connection's revision and the user before it publishes
  the login, and a connection's change ends its logins, tokens and downloads at once.
- P21's session expiry, logout, provider changes and redirect validation are settled by
  [XR-11 to XR-14](../44-external-identity-sessions-mfa.md#decision-register), and its MFA behaviour by XR-17 to XR-23;
  trusted proxy headers are below and in
  [HSSO-02](https://github.com/weaveplatform/artifactweave/issues/2635). P22's ownership
  conflicts and deprovisioning effects are settled by SR-08, SR-12 and SR-15 of the
  [SCIM decision register](../45-scim-provisioning.md#decision-register); their linking,
  membership-ownership and revocation consequences are
  [LIFE-01a](https://github.com/weaveplatform/artifactweave/issues/2689)'s,
  [LIFE-01b](https://github.com/weaveplatform/artifactweave/issues/2690)'s and
  [LIFE-02](https://github.com/weaveplatform/artifactweave/issues/2691)'s, which P22 delivered.
  - Trusted proxy headers (HSSO-01, [#2627](https://github.com/weaveplatform/artifactweave/issues/2627)):
    the proxies trusted to assert the HTTP SSO user are the application setting
    `http_sso.trusted_proxies`, CIDR prefixes in the strict YAML configuration with flag,
    environment and file precedence. It is set where the listener is set and never through
    the Access API or the descriptor, which a stolen administrator token could widen. Trust is
    decided from the raw TCP peer, and an empty list trusts no peer. 7.x has no such setting,
    only the advice to bind Artifactory to a co-located proxy, which a process that listens on
    a network port cannot enforce **[I]**. The request-time rules are HSSO-02's
    ([research 05](../05-platform-identity-and-security-apis.md#http-sso-login)): enabling
    answers 400 while the list is empty; the header, in every spelling, is removed from every
    request; it is read only from a trusted peer with no credential presented; and it never
    signs in the internal administrator.

## Verification


- OIDC exchange acceptance with a fake issuer (`TestAccOIDCExchange`).
- `TestAccUnimplementedOperationsAnswer501` records the unimplemented endpoints as stubs.
- `TestAccNativeLoginSQL` and `TestAccNativeLoginTerraformSQL` cover local approval.
- P12: LDAP acceptance against a test directory container: an OpenLDAP container pinned
  by digest, over LDAP and LDAPS, on SQLite and PostgreSQL (LDAP-02), including internal
  and directory passwords with internal password login on and off and LDAP enabled and
  disabled, and the default the first connection writes (CFG-04).
- P21: real identity-provider login and native-client approval, including denial, replay,
  expired sessions and untrusted proxy headers. Planned, not yet passed, against the
  [research 44 acceptance matrix](../44-external-identity-sessions-mfa.md#acceptance-matrix-for-the-implementing-tickets):
  - [ID-02](https://github.com/weaveplatform/artifactweave/issues/2629): each provider's
    realm, transient users, username and subject rules, refusal of an administrator's
    name, email never linking, additions-only groups and the internal password counting.
  - [ID-03](https://github.com/weaveplatform/artifactweave/issues/2630): SSO session
    expiry and restart, logout, provider changes, flow-record binding and replay, origin-only
    URLs, IdP-initiated refusal and approval eligibility.
  - [ID-04](https://github.com/weaveplatform/artifactweave/issues/2631): MFA statuses,
    enrolment, the time-step window and replay, lock counting, administrator reset and the
    refusal of password credentials.
  - [SAML-02](https://github.com/weaveplatform/artifactweave/issues/2632): the ACS paths,
    request ID and issuer binding, replayed and SHA-1 assertions, skew, groups and logout.
  - [OAUTH-02](https://github.com/weaveplatform/artifactweave/issues/2633): one redirect
    for every type, state, nonce and PKCE binding, claims per type, end-session and
    back-channel logout.
  - [CRWD-02](https://github.com/weaveplatform/artifactweave/issues/2634), passed against
    the Crowd model: `TestAccCrowdLogin`, `TestAccCrowdLoginAutoCreateAndTransient`,
    `TestAccCrowdLoginAdminNameRefused`, `TestAccCrowdLoginGroupsPublished`,
    `TestAccCrowdLoginSettingsChangeEndsRemembered`, `TestAccCrowdLoginUnavailable`,
    `TestAccCrowdLoginAfterLDAPRefusal`, `TestAccCrowdLoginInternalPasswordDefault`,
    `TestAccCrowdLoginTLS` and `TestAccCrowdSSONativeSignIn` (Crowd realm, transient users,
    outage versus refusal counting, group additions and the override, the internal password
    default, cookie sign-in, revalidation and sign-out), with the client's faults, proxy,
    policy and revocation in the `TestUnitCrowdClient*` tests.
  - [HSSO-02](https://github.com/weaveplatform/artifactweave/issues/2635): the
    `http-sso` realm, the user variable, LDAP group association and untrusted peers.
  - The identity providers they run against are protocol models in
    `internal/access/accesstest`, not vendor products (revised ruling R1, owner decision
    3, [QUA-01](https://github.com/weaveplatform/artifactweave/issues/2628)): a SAML IdP
    pair with nine faults covering ruling R8, an OIDC issuer pair with ten, GitHub, Google
    and UAA OAuth models, a Crowd model and a trusted proxy, plus navikt's
    mock-oauth2-server in a container as an independent OpenID Provider. A vendor IdP
    container was rejected as heavy and needing its login form scraped
    ([infraweave research 36 § 4.1](https://github.com/weaveplatform/infraweave/blob/294748e808148690af4cd7d2be3db68a32c07b1f/docs/research/reference/36-identity-provider-integration.md)).
- P21 settings lifecycle, proven with the real Terraform CLI and the pinned providers
  ([QUA-02](https://github.com/weaveplatform/artifactweave/issues/2636)): the
  `enterprise-authentication` scenario applies `platform_saml_settings`,
  `artifactory_oauth_settings`, `platform_crowd_settings` and `platform_http_sso_settings`,
  all disabled, updates one field of each, plans empty, imports each by its documented ID
  and destroys them, in the Terraform provider conformance job. The import's plan may
  differ only in the Crowd password and the OAuth client secret, which the server never
  returns and the providers keep from state. After the destroy SAML answers 404, OAuth
  reads disabled with no provider, and Crowd and HTTP SSO keep their values, as their
  providers send nothing on delete; no response, log or data file holds either secret.
  This proves the settings, not sign-in, which the tickets above prove.
- P22 SCIM resource lifecycle, proven with the real Terraform CLI and the pinned provider
  ([QUA-02](https://github.com/weaveplatform/artifactweave/issues/2696)): the `scim`
  scenario applies two `platform_scim_user` resources and one `platform_scim_group`,
  changes them in a second apply (the first user's e-mail address, the second user
  deactivated, the group reduced to one member), plans empty, imports each by its
  documented ID (a user by `username`, the group by `id`) into a separate state whose
  plan is empty, and destroys them, in the Terraform provider conformance job. Each phase
  reads every resource through the SCIM API and the Access API, and both users have no
  internal password (owner decision 40). After the destroy every read answers 404 and the
  state is empty. This proves the stored identities, not sign-in or revocation.
- SCIM-02: `TestAccSCIMDiscovery` (the four discovery documents against their golden
  copies, on SQLite and PostgreSQL), `TestAccSCIMDiscoveryRefusals` and
  `TestUnitSCIMAuthority` (the `system:identities` check for each of read, write and
  delete, with its in-transaction recheck), `TestAccSCIMScopeTokenMinting` (only an
  administrator gives the scope) and `TestAccSCIMErrorBody` with `TestUnitSCIMProfile`
  (the SCIM error body on every status under the SCIM prefix)
  ([SCIM-02](https://github.com/weaveplatform/artifactweave/issues/2685)).
- SCIM-03: `TestUnitSCIMFilterMatch`, `TestUnitSCIMFilterEquality` and
  `TestUnitSCIMFilterRefusals` (the filter grammar over typed definitions, and its
  bounds), `TestUnitSCIMPatchApply`, `TestUnitSCIMPatchRefusals` and
  `TestUnitSCIMPatchLeavesInputUntouched` (every Okta and Entra PATCH form, accepted or
  refused, applied whole or not at all), and the fuzz targets `FuzzSCIMFilter` and
  `FuzzSCIMPatch` ([SCIM-03](https://github.com/weaveplatform/artifactweave/issues/2686)).
- SCIM-04: the six user operations on SQLite and PostgreSQL. `TestAccSCIMUsersCreate`
  and `TestAccSCIMUsersCreateConflict` (a created user has no password, and the one the
  body carried is stored and logged nowhere; a taken name in any case or realm answers
  409), `TestAccSCIMUsersReadAndList` and `TestAccSCIMUsersFilterRefused` (lookup, the
  window and `totalResults`), `TestAccSCIMUsersReplace` and `TestAccSCIMUsersPatch`
  (only the email and `active` change), `TestAccSCIMUsersActiveReads`,
  `TestAccSCIMUsersDeactivate` and `TestUnitSetUserActive` (`active` for each status;
  it never unlocks), `TestAccSCIMUsersDelete`, `TestAccSCIMUsersProtected` (every write
  to a protected principal is refused inside the write's transaction),
  `TestAccSCIMUsersAuthorization` (each action's scope alone admits, and a token deleted
  during the request writes nothing), `TestAccSCIMUsersBodyTooLarge` and
  `TestUnitSCIMUsersWritesAreAtomic` ([SCIM-04](https://github.com/weaveplatform/artifactweave/issues/2687)).
- SCIM-05: the six group operations on SQLite and PostgreSQL. `TestAccSCIMGroupsCreate`
  and `TestAccSCIMGroupsReadAndList` (a created group is internal and without
  privileges; lookup, the window and `totalResults`),
  `TestAccSCIMGroupsReplaceIsAuthoritative` and `TestAccSCIMGroupsReplaceKeepsOtherFields`
  (a replace sets the members exactly, whoever added them, and changes nothing else),
  `TestAccSCIMGroupsPatchMembers` (each member PATCH form of Okta and Entra),
  `TestAccSCIMGroupsRefusals` (an unknown member, an invalid path, a malformed filter
  and the member bound change nothing), `TestAccSCIMGroupsNeverGrantAdministrator` and
  `TestUnitSCIMGroupsNeverGrantAdministrator` (every write to a group with administrator
  privileges is refused, inside the write's transaction),
  `TestAccSCIMGroupsAdministratorMember`, `TestAccSCIMGroupsDelete`,
  `TestAccSCIMGroupsAuthorization` and `TestUnitSCIMGroupsWritesAreAtomic`; and
  `TestAccSCIMProvisioningEndToEnd`, one token across discovery, users and groups
  ([SCIM-05](https://github.com/weaveplatform/artifactweave/issues/2688)).
- P22: the scripted Okta and Microsoft Entra ID provisioning sequences, replays of the
  requests each provider documents and not evidence from either service (owner decision
  38), and the access and token revocation that follow them:
  `TestUnitSCIMStepsCiteTheirSource`, `TestUnitSCIMClientSendsTheSteps` and
  `TestUnitSCIMClientFailsOnMisuse` (the sequences and the scripted clients),
  `TestAccSCIMClientUserLifecycle`, `TestAccSCIMClientActiveMapping`,
  `TestAccSCIMClientGroupPush`, `TestAccSCIMClientGroupIsAuthoritative`,
  `TestAccSCIMClientRetries`, `TestAccSCIMClientPartialFailure`,
  `TestAccSCIMClientAdministratorRecovery`, `TestAccSCIMClientAdministratorGroups` and
  `TestAccSCIMClientScopes` (each scripted client against the server on both stores),
  and `TestAccSCIMExitProvisionToDeactivate` (exit criterion 1: a scripted client
  provisions a user and a group, the user signs in through the designated provider and
  uses a token, a removal from the group ends the group's access on the next request and
  deletes no token, and a deactivation or deletion refuses the token, the session, the
  pending approval and a new sign-in on the next request), with `scim.feature`'s scripted
  scenarios against the running binary
  ([QUA-01](https://github.com/weaveplatform/artifactweave/issues/2695)).

## References

- [05-platform-identity-and-security-apis](../05-platform-identity-and-security-apis.md)
- [44-external-identity-sessions-mfa](../44-external-identity-sessions-mfa.md)
- [10-scope-and-tiers](../10-scope-and-tiers.md)
- <https://docs.jfrog.com/administration/reference/jfrog-platform-rest-apis/llms.txt>
