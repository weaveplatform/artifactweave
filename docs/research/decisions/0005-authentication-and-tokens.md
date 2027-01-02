# 0005: Authentication, tokens and compatibility version strings

Status: Accepted (2026-12-10)

Implementation status (2026-12-10): **implemented in P4 (Done 2026-10-14) and P6 (Done 2026-10-16)** ([Build status](../../implementation/plan.md#build-status)). P4 delivered Access authentication, tokens and workload OIDC exchange. P6 delivered the Docker registry token flow. The inferred Artifactory responses remain on [#216](https://github.com/weaveplatform/artifactweave/issues/216) for P19.

Checked against: Artifactory 7.161.32 (self-managed; SaaS 7.174.0); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)); [the 7.x check](#artifactory-7x-check) records it.

## Context

Every Artifactory client authenticates one of several ways: HTTP Basic with a password,
an API key, an access token or a reference token as the password; a `Bearer` header with
a JWT or a reference token; the `X-JFrog-Art-Api` header; or anonymously where the
instance allows it. Docker clients use the registry token flow. The JFrog CLI stores and
inspects access tokens, and the Terraform providers create scoped tokens.

Clients also read the server's version. The Terraform providers call
`GET /artifactory/api/system/version` at configure time and parse `version` (the platform
provider also reads `GET /access/api/v1/system/version` and parses `name`); per-resource
gates go up to Artifactory 7.146 and Access 7.155. The JFrog CLI gates multipart upload on
7.82.2. None of the providers checks the licence endpoint. Every `jf` command posts usage
telemetry and, on recent versions, a jfconnect metrics log.

## Decision

**Mechanisms accepted on every endpoint:** Basic (password, access token or reference
token as the password; the username must match the token subject), `Bearer` (JWT or
reference token), an API key header (reference tokens only), and anonymous when
`anonAccessEnabled` is on and the anonymous principal has permission. The API key header is
`X-JFrog-Art-Api`, or its older name `X-Api-Key` when `X-JFrog-Art-Api` is blank, and it is
read first and alone: a request that sends one is authenticated by the key whatever its
`Authorization` header says, so a Basic password beside a key is never checked nor counted
as a failed login, as 7.x's props filter, which comes before the Basic filter and accepts
every request that sends a key, reads it. A key that does not verify answers 403 "Bad
Credentials" with the Basic challenge while either header is not blank, as 7.x's entry point
answers it so that a client stops asking for credentials; an `X-Api-Key` sent empty is read
as a key and refused 401 **[I]**
([#1464](https://github.com/weaveplatform/artifactweave/issues/1464)). A NuGet client, a
`User-Agent` naming NuGet in any case, whose password does not verify gets 403 too (decision
[0038](0038-nuget.md), [#1465](https://github.com/weaveplatform/artifactweave/issues/1465)).
On the NuGet routes
alone, `X-NuGet-ApiKey: <user>:<password or token>` is read as Basic credentials when the
request has no `Authorization` header (decision [0038](0038-nuget.md),
[#532](https://github.com/weaveplatform/artifactweave/issues/532)). Basic is the scheme spelled
exactly `Basic `, and Bearer is `bearer ` in any case followed by a token, or `Bearer ` exactly
in a value of nine characters or more: `Basic Og==`, a blank `Basic`, the Basic scheme in
another case, `Bearer` without a token, any other scheme and a blank `X-JFrog-Art-Api` beside no `X-Api-Key` carry
no credential, as in 7.x, and neither do Basic credentials naming `anonymous`, whatever the
password. They count as no `Authorization` header and no failed login, so the request is served
as anonymous, with the rights of anonymous alone, only while anonymous access is on
([research 05](../05-platform-identity-and-security-apis.md#authentication-accepted-on-every-endpoint),
item 8; [#1451](https://github.com/weaveplatform/artifactweave/issues/1451),
[#2880](https://github.com/weaveplatform/artifactweave/issues/2880)). Basic auth can be
disabled platform-wide through the Access configuration endpoint.

**The Access API takes no Basic credentials**, on any route under `/access/`, its public ping
and SCIM included, as captured on JFrog 7.184.0. Bearer tokens, and a reference token in an API
key header, stay good there.

- A right password answers 401 with the code `UNAUTHORIZED`, the message `Unsupported
  authentication method Basic` and no challenge.
- A token sent as the Basic password answers 401 with the message `HTTP 401 Unauthorized`, the
  detail `Request has failed. Due to incorrect username/password or locked user.` and a Basic
  challenge. JFrog's challenge names the realm `JFrog`; ours keeps `Artifactory Realm`.
- The password is verified first. So a wrong one counts as a failed login, and it, a locked
  account, an expired password and a suspended login answer as they do on every other route
  **[I]**.
- The name `anonymous` answers 401 there while anonymous access is on, as captured on JFrog
  7.184.0. Its password is not verified and counts nothing. While anonymous access is off it is no
  credential, as on every other route.
- `token.allow_basic_auth` opens `POST /access/api/v1/tokens` alone (**Token API** below).
- A fresh installation's first token comes from the legacy `POST /api/security/token`, which is
  Artifactory's own route and takes a password.

**Access tokens** are JWTs signed with a per-instance RS256 key. Subject
`jfac@<service-id>/users/<name>`, the scope string as issued, `token_id` persisted for
listing and revocation, optional refresh token, optional reference token. Scope strings
follow the grammar in [05-platform-identity-and-security-apis](../05-platform-identity-and-security-apis.md)
and only narrow the principal's permissions, apart from `applied-permissions/admin`, which
makes an administrator's token whatever its subject
([0006](0006-authorization-native-permission-model.md#artifactory-7x-check)). Defaults:
- `expires_in` is 31536000 seconds, one year, configurable through `default_expiry`. JFrog's
  access-tokens page says 3600 instead; [the 7.x check](#artifactory-7x-check) records the
  conflict, which is on #216.
- The legacy `POST /api/security/token` keeps its own default, one year: 7.161.26's
  `TokenResource.getExpiryDefault` reads `access.token.expiresIn.default` (`ConstantValues`,
  365 days), not `default_expiry`. Its refresh keeps the refreshed token's lifetime.
- `0` from an administrator means never. From anyone else `POST /access/api/v1/tokens` reads it
  as the default lifetime, as if the field was not sent, and the legacy route answers 400.
- Tokens shorter than the 21600 second revocable threshold are non-revocable unless
  `force_revocable` or `refreshable`.

**Reference tokens** are 64 characters matching `cmVmd[A-Za-z0-9]{59}`, stored by hash,
resolvable to their JWT.

**JWT payload encoding quirk.** The JFrog CLI extracts the username by decoding the JWT
payload with Go's `base64.RawStdEncoding` (standard alphabet, no padding) and reading
`sub`. Payloads therefore use an encoding that contains no
`-`, `_` or `=`, and the subject always contains `/users/<name>`.

*As implemented (#74):* rather than padding until the encoding happens to be clean, the
payload escapes `>`, `?`, `~`, DEL and every non-ASCII rune inside JSON strings as `\u`
sequences. In base64 a character is `-` or `_` only when the low six bits of the third
byte of a group are `111110` or `111111`, and among ASCII bytes only those four have such
bits; JSON emits them only inside strings. The encoding is therefore clean by
construction, with no search.

*Keys and lifecycle (#74):*
- **Signing key:** the RS256 key is a sealed `KeyStore` signing key under the `access-token-`
  prefix, created on first start.
- **Rotation:** the replaced keys keep verifying until the latest expiry of the tokens stored
  at rotation, or for ever when one never expires. The retirement record is the
  `token.signing_keys` setting.
- **Issuer and subject:** the issuer is `jfac@<uuid>`, taken from the instance id `jfrt@<uuid>`
  created at first start. `GET /artifactory/api/system/service_id` returns that id to every
  caller, without credentials and with anonymous access off too, as captured on JFrog
  7.184.0 ([#2878](https://github.com/weaveplatform/artifactweave/issues/2878)). It is no
  secret, as every token's issuer carries it, and the route returns nothing else. The legacy scope `jfrt@<id>:admin` that `jf rt atc --grant-admin` builds
  from it is `applied-permissions/admin` (#391), which only an administrator may ask for. As captured on JFrog 7.184.0, another
  instance's id is refused with 400 `invalid_request`, "Admin can create token with admin
  privileges only on this Artifactory instance: <own id> (requested: <id>)", and `jfrt@*:admin`
  with "Unaccepted scope: 'jfrt@*:admin'". On a copy that `artifactweave instance
  clone` prepared (CLONE-01, #2395) the issuer follows the new instance id, and the tokens
  kept from the backup still name the original's issuer in their subjects: listing one's own
  tokens and revoking one without administrator rights accept either issuer. The clone
  rotates its signing key, so its new tokens differ from the original's, and drops the
  token keys and token records imported from peers.
- **Records:** every token's record is stored, as only digests of its secrets. The one
  exception is the encrypted password's reference token, which is kept sealed so it can be
  shown again (#106). Verification needs the record, so revocation is deletion. GC removes
  records `DefaultRefreshGrace` after expiry, the window in which their refresh token still
  works.

**Token API.** `POST /access/api/v1/tokens` and the legacy form `POST /api/security/token`
issue tokens from the same service, under these rules:
- A non-administrator may mint only identity tokens (`applied-permissions/user`) for
  themselves, except for project-role delegation. An administrator may name any user and
  any scope.
  A project administrator may mint a token for themselves with currently delegated project
  roles, subject to [ADR 0006](0006-authorization-native-permission-model.md#implementation-notes-internalaccesscoreauthz-75).
- *Transient users (#406):* an administrator may name a user that is not stored, when the scope
  does not act as the user, and the token is then marked `transient`. Without a scope, or with
  `applied-permissions/user`, the request answers 400 `invalid_request`, "User <name> does not
  exist.", on both routes, as captured on JFrog 7.184.0 for the Access route; the legacy
  route's answer is **[I]**. The token authenticates as the stored user of that name when there is
  one. Otherwise it authenticates as a transient user, held for the request and never saved,
  as JFrog's [access-tokens page](https://docs.jfrog.com/administration/docs/access-tokens)
  describes ("Support Authentication for Non-existing Users", "Transient Users and Auto Join
  Groups"). Its permissions are what the scope gives:
  - `applied-permissions/user`, which an OIDC exchange gives, gives grants to the name and to
    the auto-join groups;
  - a groups scope gives the groups it names alone;
  - `applied-permissions/admin` makes an administrator.

  A transient user has no record, so `GET` and `DELETE /api/security/users/<name>` (and their
  Access v2 forms) answer 404, and deleting the name revokes nothing. Its tokens are listed,
  read and revoked through the token API like any other. Creating a user of that name makes
  the tokens act as that user, and deleting that user then revokes them with the user's own.
  Only an administrator's token is marked: a non-administrator mints for themselves alone.
- *A transient user mints nothing for itself.* The subject of a `transient` token, from an
  administrator or an OIDC exchange, is refused while no user of its name is stored: on the
  Access route with "User <name> does not exist.", and on the legacy route, when it names
  itself, with "The user: 'token:<name>' can only create user token(s) for themselves
  (requested: <name>)", both 400 and captured on JFrog 7.184.0. This replaces #456, which let
  it mint. Once a user of the name is stored, the token acts as that user and mints for it.
  Each new token still carries the caller's `transient` marker and the caller's
  scope, and never gains more than the caller holds:
  - it expires no later than the caller's token, whatever `expires_in` asks;
  - it may be refreshable only when the caller's token is, or the request answers 403 "The
    requested token details are forbidden", since each refresh would extend an identity that
    ends with the caller's token. The 24-hour limit of an OIDC mapping would otherwise mean
    nothing ([DV-093](../../implementation/deviations.md#security)).

  A caller whose scope narrows its identity mints nothing, as the next item says. The
  Distribution token API keeps #456's rule, since no capture covers it.
- A token whose scope is narrower than its user's identity (groups or resources only) may not
  mint tokens at all, so a narrowed token cannot obtain a broader one. For the same reason it
  may not set its user's password (`PUT /access/api/v2/users/{username}/password`), which would
  turn it into a credential with all of the user's rights (#84).
- A refresh token alone refreshes nothing, as captured on JFrog 7.184.0:
  - `POST /access/api/v1/tokens` also asks for a Bearer token: any valid token of the same
    user, or the token being replaced, even when it has expired. Without one it answers 401
    "Authentication required", whatever the body carries.
  - The legacy `POST /api/security/token` takes the refresh token with the `access_token` it
    was issued with and no other credentials. Without either it answers 401 "Authentication
    is required".
  - 7.184.0's legacy route refuses a pair that the Access route issued, with 400 "Invalid
    username". artifactweave refreshes it, since `jf c import` files every refresh token as a
    legacy one ([DV-228](../../implementation/deviations.md)).
  - Distribution's `POST /distribution/api/v1/security/token` takes the refresh token alone
    **[I]**: what JFrog asks for there was not captured.
- *Token creation with a password (#385):* Basic credentials reach `POST /access/api/v1/tokens`
  only while the application setting `token.allow_basic_auth` is on. It is off by default, as
  7.x ships `token.allow-basic-auth`
  ("Enable Token Generation via API";
  [research 05](../05-platform-identity-and-security-apis.md#authentication-accepted-on-every-endpoint),
  item 7). It is configuration only, because 7.x has no REST API for it either.
  - While it is off, the route answers Basic credentials as the rest of the Access API does,
    a token in the password's place and a refresh grant sent beside them included.
  - A Bearer token is not affected.
  - The legacy `POST /api/security/token` takes a password whatever the setting says **[I]**.
    In 7.x it is Artifactory's own route, where `jf c add` with a password swaps it for a token
    and `jf rt atc` creates one, so refusing it would break every such configuration.
- *Refresh statuses (#106):* both create routes answer a refresh grant as follows:
  - **400** for an unknown, expired, revoked or malformed refresh token, the analogue of
    OAuth's `invalid_grant`. The Access route of JFrog 7.184.0 answers an unknown or used one
    404 "Token matching the provided refresh token was not found."
  - **403** when the refresh token belongs to another user than the caller. The documented
    rule is "The authenticated user must match the user of the access token being refreshed
    (identified by the refresh token)", and the operation lists 403 as forbidden
    (`.specoracle/administration-jfrog-platform-rest-apis/createtoken.json`). There is no
    administrator exception.
  - **401** for missing or invalid credentials, including a revoked or forged token presented
    as the token being refreshed.
- *Refresh with an expired token (#106):* the JFrog CLI refreshes with the access token it is
  replacing as its `Authorization: Bearer` credential (jfrog-cli-core
  `utils/config/tokenrefresh.go`; jfrog-client-go `access/services/accesstoken.go`,
  `handleUnauthenticated`). It refreshes because that token is expiring or has already
  expired. The exception applies only to `POST /access/api/v1/tokens`, and only to a Bearer
  JWT whose signature, key, record and subject verify and whose user is enabled, but whose
  `exp` has passed. Such a request reaches the handler with no principal and with the token.
  The handler then accepts only a refresh grant whose refresh token belongs to that token:
  - another user's refresh token answers 403;
  - another token of the same user answers 400, as an unknown one does, so the answer never
    confirms a pairing;
  - any other grant answers 401.

  Revoked tokens, forged tokens, reference tokens, and an expired token on any other route
  still answer 401. The record outlives `exp` by `DefaultRefreshGrace`, which bounds the
  window.
- *Legacy refresh (#106):* the JFrog CLI refreshes a legacy Artifactory refresh token (the one
  `jf c import` stores) through `POST /api/security/token`. It sends no `Authorization` header,
  and the form carries the current, possibly expired, token as `access_token` (jfrog-client-go
  `artifactory/services/security.go`, `RefreshToken` and `buildRefreshTokenUrlValues`;
  jfrog-cli-core `utils/config/tokenrefresh.go`, `refreshArtifactoryExpiredToken` with
  `noCredsDetails`). The handler applies the following rules:
  - `access_token` is required: without it, a caller without credentials gets 401, and one
    with them 400;
  - its signature, key, record, subject and user are verified with expiry ignored (401 if
    any fails);
  - it must pair with `refresh_token` (same token id), or the answer is 400, as for an
    unknown one, whoever's token it is;
  - an authenticated caller must also be its user (403).
- Every token has a record. Non-revocable tokens (shorter than the revocable threshold and
  neither `force_revocable` nor `refreshable`) are left out of the token lists and refuse
  revocation, as in Artifactory: 400 by id, and 404 by value, "Token not found or not
  revocable". They still read back by id: the `artifactory_scoped_token` resource reads its
  token after creating it.
- `GET /api/security/encryptedPassword` answers, in place of an encrypted password, a
  non-expiring, revocable reference token bound to the caller. Only a password login may ask
  for one.
- *The encrypted password follows the password (#106):* as with Artifactory's encrypted
  password, a user has one value at a time.
  - **One per user:** the user holds at most one token of purpose `encrypted_password`
    (enforced by a unique `(subject, purpose)` index).
  - **Same value on repeat:** its reference token is stored sealed (`tokens.secret`, resealed
    with the other sealed columns), so a repeat request answers the same value.
  - **Revocation:** the identity service revokes it whenever the password is set or an
    administrator expires it, for one user or for all at once. Every set goes through its
    `setPassword`, whichever API makes it. Sending back the current password, as Terraform
    does on every update, is no change and keeps the encrypted password. The next request
    then issues a new value.
  - **Refusal at authentication:** the age policy expires a password without any write to
    revoke on. Authentication therefore refuses an encrypted-password token whenever the
    password itself would be refused: expired (`ErrPasswordExpired`), internal password
    disabled, or no password set.

**OIDC token exchange** ([research 21](../21-oidc-token-exchange.md)).
`POST /access/api/v1/oidc/token` needs no credentials: the subject token is the
credential. Providers and identity mappings are configuration documents, admin only,
stored in their wire form so the jfrog/platform provider reads back what it wrote.
- **Verification.** The ID token is verified against the provider's keys, found
  through `<issuer_url>/.well-known/openid-configuration` and its JWKS and cached for
  15 minutes; a key the cache lacks forces one early fetch, at most every 30 seconds.
  Asymmetric algorithms only (RS, PS, ES, EdDSA). `iss` must be `token_issuer` when a
  generic or Azure provider sets it, otherwise `issuer_url`; `aud` must hold the
  provider's audience when it has one; the token must carry `exp`, with a minute of
  leeway on every time. A GitHub provider that is not permissive also requires
  `repository_owner` to equal its organisation. Azure's `azure_app_id` asks the JWKS
  for the application's keys. Keys are fetched directly, or through the environment's
  proxy when `use_default_proxy` is set.
- **Mapping.** A named `identity_mapping_name` is the only candidate. With a
  `project_key`, that project's mappings come first, then global ones, and another
  project's mappings are not tried. Without one, every mapping competes: "When no
  `project_key` is supplied, all identity mappings compete equally based on priority and
  creation time" ("Identity Mappings"). Within each tier lower priorities come first, a
  mapping without one last, then creation order. The token belongs to the project of
  the mapping that matched, if it has one. A claim matches with `*` (not across `/`) and
  `**` wildcards, a list matches when any element does, an object matches its nested
  claims, and a dotted name reaches into nested objects.
- **Combinations** (the page's table under "Identity Mappings"). An admin scope combines
  with nothing. `username_pattern` does not combine with `username`, and `groups_pattern` does
  not combine with a groups scope. `username_pattern` beside an `applied-permissions/user` scope
  is accepted, as captured on JFrog 7.184.0
  ([#2880](https://github.com/weaveplatform/artifactweave/issues/2880)), and gives the token the
  pattern gives alone. Beside project roles, where the pattern alone gives no user scope, the
  three stay refused **[I]**. Every other pair is accepted, so a user or a user pattern may come with a groups
  pattern. `resource_scope_pattern` also refuses artifact entries in the mapping's own scope,
  because a token's artifact entries allow their union and a claim's entry would widen
  them. A mapping without `username` or `username_pattern` needs a groups scope, a project
  roles scope or `groups_pattern`, and its scope may hold nothing but groups and project
  roles (#476).
- **Projects** ("Manage Project-Scoped Identity Mappings"). A mapping belongs to the project
  its scope's project roles name, and `project_key` in the response is derived from the
  scope. A project roles mapping needs no `username`: the jfrog/platform provider's
  documented example `my-github-oidc-project-roles-identity-mapping` sends none, and the
  platform UI asks a project mapping for its roles alone. "The project scope of an identity
  mapping can't be changed after creation", and "Attempting to change the project key
  returns `400 Bad Request`", so an update whose scope implies another project, none for a
  project's mapping, or one for a global mapping answers 400 (#476). "Only one project key is
  allowed per mapping", so a create or update whose scope names project roles in two
  projects answers 400 rather than filing the mapping under one of them (#493). Several roles
  entries in one project are one project key and are accepted.
- **Patterns** ("Dynamic Mapping" and "Advanced Dynamic Mappings"). `username_pattern`,
  `groups_pattern` and `resource_scope_pattern` name one claim as `{{claim}}`, followed by at
  most 15 more parts separated by `|`.
  - The first part is a regular expression, its whitespace dropped, in which `{{claim}}`
    is a capture group, and the claim must match it whole. So `jf{{actor}}jf|$1` turns
    `jfuser-f12jf` into `user-f12`, and a claim that does not match fails the request
    with 400.
  - A later part is an operator, `op:replaceAll("a","b")`, `op:replaceFirst` or
    `op:replaceLast`, which replace literal text; a regular expression the value must
    match; or a replacement. A replacement rebuilds the value from the groups of the
    latest expression, matched again against the current value. It reads `$1_$2` as
    Java does: group 1, `_`, group 2.
  - Of the parts that are not operators, one is an expression when another follows it
    and the one before it is not an expression; the others are replacements.
  - A username pattern must yield one name. A groups or resource pattern applies to
    every element of a list claim.
- **Pattern safety.** Patterns come from administrators, but claims come from external
  tokens.
  - A claim is only ever input. It is never compiled or expanded, so a `$` in it stays
    text.
  - A claim value, and every value a step produces, is at most 1024 bytes. A list claim
    has at most 100 elements and a pattern at most 16 parts. Go's regular expressions
    run in linear time, so these bound the work of one exchange.
  - A user or group name with a control character, or a group name with a quote, fails
    the request. The finished scope must read back as itself, within the 500-character
    scope limit, so no claim can add a scope entry.
- **Resource scope** ("Add a Resource Scope to an Identity Mapping"). Each value of
  `resource_scope_pattern` becomes one artifact entry. A bare repository key is normalised to
  `artifact:<repo>/**:r`, and any other value must be one `artifact:` entry. Its
  repository must be named exactly, without `*` or `?`. A wildcard repository, a second
  entry or another resource type fails the request with 400. The entries only narrow:
  like every artifact entry they intersect the permissions of the token's user and
  groups ([0006](0006-authorization-native-permission-model.md)), so a claim never
  reaches a repository the mapping's user or groups cannot. 7.x grants a resource scope
  without permissions, a deviation that
  [DV-092](../../implementation/deviations.md#security) records with its reason. That is why
  a mapping with `resource_scope_pattern` needs a user, groups or project roles as well.
  The field has the name 7.184.0 reads back. `resource_pattern`, its name here before,
  answers 400, and a stored mapping that holds only that name keeps its limit.
- **The token.** Its lifetime is `token_spec.expires_in`, one hour when unset, at most
  24 hours. More than 86400 seconds is refused with 400 when a mapping is created or updated, as
  captured on JFrog 7.184.0 ([#2880](https://github.com/weaveplatform/artifactweave/issues/2880)).
  A mapping stored with more before keeps giving tokens of 24 hours. Its scope is the mapping's `scope`, then the groups and artifact entries its
  patterns yield, then `applied-permissions/user` whenever the mapping names a user. So a
  token with groups and a user also acts through the auto-join groups ("Transient Users
  in OIDC Token Exchange"). A project roles scope takes no user scope (JA-19609), and an
  admin scope needs none. A named or patterned user may not exist: the token is marked
  `transient`, and authenticates as the stored user of that name when there is one,
  otherwise as a transient user in the auto-join groups. A mapping without a user
  issues for the synthetic subject `oidc-<provider>-<mapping>`, marked `synthetic`,
  which is never a stored user and acts through its scope's groups or project roles alone;
  such a mapping must therefore name nothing else. The page says a blank username gives "a
  synthetic subject instead, preventing Auto Join group expansion", without its form, and
  a project roles mapping without one gets the same. The ID token's `sub` claim is not used
  as the user: it is chosen by the provider, not the administrator, and as a `transient`
  name it would act as any stored user it happened to equal, whose tokens the exchanged
  token could then list and revoke; GitHub's also holds `/`, which no token's user name may.
  A token an administrator mints for a name that
  is no stored user is marked `transient` too (**Token API** above). Every other token
  still needs a stored, enabled user. The description records the provider, the mapping
  and the request's
  CI fields; `audience`, `application_key` and the `gh_*` fields are accepted and
  ignored.
- **Statuses.** 400 for a malformed request, an unknown provider or mapping, no
  matching mapping, or a matching mapping whose patterns refuse the claims; 401 for a
  token that does not verify, including when the provider's keys cannot be fetched,
  which is logged at WARN. Management answers 404 for an unknown provider or mapping,
  400 for an invalid body, a combination the table refuses, a pattern that cannot be
  read, a name in use, or an update that would change the mapping's project.

**Docker token endpoint** (values from [research 17](../17-undocumented-shapes.md),
behaviour from [research 23](../23-docker-oci-registry.md) section 3; routes in
[0003](0003-repository-model.md), registry behaviour in [0031](0031-docker-oci-registry.md)):
- **Challenge.** Every 401 from the registry carries
  `WWW-Authenticate: Bearer realm="<base>/artifactory/api/docker/<repo|null>/v2/token",service="<host[:port]>"`,
  plus `,scope="repository:<name>:<actions>"` on a repository operation. The host is the
  one the client addressed, from the base-URL resolver, with any non-default port. The
  bare `/v2/` probe uses the repository `null`, and under the subdomain option the realm
  names the subdomain's repository.
- **Issuing.** `GET` on the realm (per repository, `null`, or `/v2/token`) with Basic
  credentials (a password, an access token or a reference token) or a Bearer token, or
  anonymously when anonymous access is on. `POST` answers 405. `account`, `client_id` and
  `offline_token` are ignored. The body is
  `{"token","access_token","expires_in","issued_at"}`, with `token` and `access_token`
  equal.
- **The token** is a short-lived access token from the token service: the same RS256 key,
  issuer and subject form as every access token, with the registry grants in its
  `registry` claim, `repository:<name>:<actions>` for each requested scope with only the
  actions the caller's permissions allow (`pull` needs Read, `push` Deploy, `delete`
  Delete, `*` all three). Unlike other tokens it is never stored, as Artifactory stores no
  token below its persistence threshold. Its lifetime is 3600 seconds, or less when the
  credentials that obtained it expire sooner. It is accepted only on the registry's routes
  and answers 401 anywhere else.
- **It stands for the credential that obtained it** (#248). Its `scp` is that credential's
  scope (`applied-permissions/user` for a password), so it never acts more broadly. A
  token from an OIDC exchange passes on its `transient` or `synthetic` marker in the
  `idn` claim, so the registry token resolves to the same user the exchanged token does,
  by the rules under **The token** above: the stored user of that name when there is one,
  otherwise a transient user in the auto-join groups, and a synthetic subject through its
  scope's groups alone. A registry token obtained with a token carries that token's id
  in the `ptk` claim. Nothing stores a registry token, so the parent must still be stored
  on every use, and revoking the parent ends every registry token descended from it; a
  registry token that obtains another passes its own parent on. One obtained with a
  password has no parent.
- **Why it is issued, not refused, for an OIDC-exchanged user** (research 21, section
  3a). JFrog's own tooling uses an exchanged token for the registry: `setup-jfrog-cli`
  with `oidc-provider-name` configures the JFrog CLI with the exchanged token and its
  username and exports both as `oidc-user` and `oidc-token`; its documented examples then
  run `jf docker push`, which logs the Docker client in with that username and the
  exchanged token as the password. Access documents that such a token's user may be
  transient, with its permissions from the groups scope. The exchanged token must
  therefore work for `docker login` and the token flow behind it. The secure form chosen:
  grants are the requested actions intersected with the exchanged token's scope and the
  current permissions, at issue and on every use; the lifetime never outlasts the
  exchanged token; and revoking the exchanged token revokes the registry token.
- **On each registry request** the granted actions for the addressed `<name>` are
  intersected with the caller's current permissions, under the token's scope, so a token
  for one image never authorizes another and a removed permission applies at once. A
  disabled or deleted stored user's token answers 401, as does one whose parent token has
  been revoked.
- **Basic on the registry.** Clients that skip the token flow may send Basic credentials on
  every request; they are checked as on any other route.
- **`auth` endpoints.** `GET /artifactory/api/docker/<repo>/v2/auth` and `.../v1/auth`
  answer the `config.json` entry keyed by the registry's URL,
  `{"<scheme>://<host>": {"auth": base64(<user>:<secret>), "email"}}`, as 7.x does
  ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information#set-your-docker-credentials-manually),
  "Set Your Docker Credentials Manually"). The key is the scheme and host of the base URL
  the request resolved, with no path; a port is kept. As captured on JFrog 7.184.0, a token
  caller gets the token it sent, and a caller that sent its password gets its encrypted
  password, never the password itself; an anonymous request answers 401. A login a directory
  proved has no encrypted password and answers 400 **[I]**, here and on npm's `auth` routes.
  JFrog also answers a transient user's token 400 "You must be authenticated."; artifactweave
  gives the caller its own token back. Which host the entry is keyed by when the base URL and
  the request differ **[I]** is on the live-capture list.
- **Artifactory 7.x.** The audit against KB, Jira and client sources found three
  points, two of them deviations ([research 17](../17-undocumented-shapes.md#docker-token-challenge-and-token-endpoint),
  [research 23 section 12](../23-docker-oci-registry.md#12-artifactory-7x-check)):
  - 7.x differs: on the repository-path method 7.71.5 challenges with
    `realm="<host>/v2/token"` and a scope that names the image without the repository key
    ([RTFACT-30264](https://jfrog.atlassian.net/browse/RTFACT-30264)); a deviation
    registered by [#378](https://github.com/weaveplatform/artifactweave/issues/378).
  - 7.x differs: the token body is `{"token","expires_in"}`, with neither `access_token` nor
    `issued_at` ([RTFACT-25069](https://jfrog.atlassian.net/browse/RTFACT-25069),
    [RTFACT-26227](https://jfrog.atlassian.net/browse/RTFACT-26227),
    [the docker.art.local walk-through](https://jfrog.com/help/r/how-to-troubleshoot-docker-problems/docker-login-docker.art.local));
    a deviation registered by [#378](https://github.com/weaveplatform/artifactweave/issues/378).
  - The `auth` endpoints answer the entry keyed by the registry URL,
    `{"https://<host>": {"auth", "email"}}`
    ([additional-docker-information](https://docs.jfrog.com/artifactory/docs/additional-docker-information#set-your-docker-credentials-manually)),
    as "`auth` endpoints" above describes.

**Passwords** are hashed with Argon2id. Lock policy and expiration policy follow the
legacy security API shapes (real JSON booleans and integers, as the Terraform provider
decodes them; string spellings such as `"true"` and `"60"` are accepted on write).

**Account policies** are enforced by the authenticator:
- **The user lock policy** (`enabled`, `loginAttempts`, default 5) counts consecutive
  wrong passwords only while it is enabled. Each failure is counted and, at the limit,
  the account locked, in one database statement, so concurrent attempts cannot all
  stay below it. A correct password resets the count.
- **A locked account** answers every Basic login 403, "Login has failed. Due to Incorrect
  username/password or locked user.", whatever password it sends (#475). The lock is
  checked first, before the suspension and before the password, so the answer cannot tell a
  right password from a wrong one, and no password is hashed for it. A locked login is not
  counted as a failure, toward the lock or the suspension. 7.x checks it in the same place:
  its debug log shows "Checking if user is not locked" and then "User is locked, denying
  login." with no failed attempt registered (**[J]**
  [RTFACT-29453](https://jfrog.atlassian.net/browse/RTFACT-29453), 7.31.10 to 7.55.6). The
  status and message are 7.161.26's: `AccessFilter` calls `SecurityUtils.ensureLoginAttemptAllowed`
  before any authentication filter, its `ensureUserIsNotLocked` throws
  `UserLockedException.userLocked()` with the message above, and
  `ArtifactoryBasicAuthenticationEntryPoint` answers that `LockedException` 403. The message
  names a wrong password as well "to avoid any clue for the hacker to identify valid user
  accounts" (**[J]** [RTFACT-24156](https://jfrog.atlassian.net/browse/RTFACT-24156), 7.11);
  OSS 6.20's "User is Locked.\nContact System Administrator to Unlock The Account." is gone.
  Unlocking (one, several or all users) and disabling the policy clear locks.
  `secondsToUnlock` (default 1) is stored and returned only: a lock lasts until an
  administrator lifts it.
- **The temporary login suspension** (`internal/access/core/authn/suspension.go`, #408) is the second
  defence, independent of the lock. From the second failed Basic login in a row for a user
  name (`maxLoginDelayIncorrectAttempts`), every Basic login with that name answers `403`
  "This request is blocked due to recurrent login failures, please try again in N seconds"
  for `baseLoginDelayMillis` (1000), the right password included; each later failure
  doubles the delay up to `maxLoginDelayMillis` (60000).
  - The message is the REST body 7.x answers (#493). 7.61.1 answers
    `{"errors":[{"status":403,"message":"This request is blocked due to recurrent login
    failures, please try again in 4 seconds"}]}` (**[J]**
    [RTFACT-29934](https://jfrog.atlassian.net/browse/RTFACT-29934)), and 7.27.6 the same
    with "1 seconds", plural for one second too (**[J]**
    [RTFACT-26575](https://jfrog.atlassian.net/browse/RTFACT-26575)). N is the time left,
    rounded up to whole seconds. The KB's "recurrent request failures, please try again in N
    second(s)" is the log line, not the body. From 7.98 the suspension runs in Access
    ([7.98.7 self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7987-self-managed)),
    and that Access kept the body's wording is **[I]**
    ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).
  - The check runs after the lock and before any password is hashed, and an unknown name is
    suspended alike, so the `403` says nothing about which names exist.
  - Attempts refused while suspended are not counted, toward the suspension or the lock, so
    no stream of requests stretches one suspension past the maximum.
  - A login whose password verifies clears the failures, and they are forgotten a day after
    the last one. Tokens are never suspended.
  - The state is per node and in memory, as JFrog documents it, bounded at 10,000 names.
  - `clientLoginSuspensionEnabled` false, or a zero delay, turns it off.
- **A password expires** when an administrator expires it or
  when the expiration policy is enabled and the password is older than
  `passwordMaxAge` days. Age counts from the recorded change, so passwords set before
  it was recorded never expire on their own. Expiry is reported only after the
  password verifies. The legacy expire and unexpire operations answer 400 "Password
  expiration is not enforced, please enable it first" while the policy is off, as captured on
  JFrog 7.184.0 for one user and **[I]** for several and for all. The Access forms ask no
  policy, as their documentation has it, and a password expired earlier stays expired when
  the policy is turned off. An expired password answers
  403 with "Password has expired" on every route but the legacy password change, where it
  may replace itself. That is the answer of Artifactory's entry point to an expired password,
  the status it gives a locked account too, with another message: 7.161.26's
  `AccessAuthProviderUtils` turns Access's `PASSWORD_EXPIRED` into a
  `CredentialsExpiredException("Password has expired")`, which
  `ArtifactoryBasicAuthenticationEntryPoint` answers 403. On the Access APIs, which Access
  answers itself, the same answer is **[I]**, on
  [#216](https://github.com/weaveplatform/artifactweave/issues/216).
- **The entry point's challenge.** A locked account, an expired password and a suspended login
  answer their 403 with `WWW-Authenticate: Basic realm="Artifactory Realm"` (pub's
  `Bearer realm="pub"` challenge on its paths), as do a refused API key and a NuGet client's
  refused password: 7.161.26's `ArtifactoryBasicAuthenticationEntryPoint.sendErrorResponse`
  adds it to every answer it gives, 401 or 403
  ([#1485](https://github.com/weaveplatform/artifactweave/issues/1485)). The 403 of an
  authenticated user without the right and the API restriction (decision
  [0043](0043-api-reliability.md)) do not come from the entry point and carry none. Nor does
  any refusal of a request that is the UI's, a path under `/artifactory/ui/` or a
  `Request-Agent` of exactly `artifactoryUI` (`UiRequestUtils.isUiRestRequest`). On the Docker
  paths, whose own challenge is a 401's, and on the Access APIs, the challenge is the entry
  point's by inference **[I]**: 7.x's Docker filter and Access are not open source.
- **The policies are cached** for 10 seconds per instance. A change made through an
  instance applies there at once, and elsewhere within the 10 seconds.

*Access v2 and the identity configuration (#81):*
- **One record, two APIs.** `/access/api/v2/users` and `/groups` manage the same records
  as the legacy security API. Creation is create-only: a taken name answers `409`, not a
  replacement. Deleting a built-in user answers `403` in v2, but `400` in the legacy API
  as before, each with the message alone, `the built-in user "admin" cannot be deleted`
  (#1449).
- **The basic authentication switch** refuses a password in `Basic` with `401` when it is
  off. An access or reference token sent as the Basic password still works, as does
  `Bearer`. When the switch cannot be read, the password is checked as usual; the policy
  read then fails the request, so a broken settings store never lets a password in that
  the switch would refuse. The switch is cached with the account policies.
  - While no external login provider is enabled (an LDAP connection, the only one before
    P21), a switch that is off is written back on: by the next internal or encrypted
    password login, its recheck, and any LDAP change that leaves no connection enabled,
    as 7.161.26's `SecurityUtils.forceEnableBasicAuthIfNeeded` does from
    `AccessInternalAuthenticationProvider.authenticate` and `SecurityServiceImpl.reload`
    (#2495). Which providers Access counts is closed **[I]**. A directory list that
    cannot be read writes nothing.
- **An expired password may set its own replacement.** The middleware lets a correct but
  expired password through for one request, the legacy
  `POST /artifactory/api/security/users/authorization/changePassword`. It names its user in the
  body, so its handler holds an expired password to its own name, administrator or not. Without
  it, a user whose password expired could not choose a new one. The Access v2 change
  (`PUT /access/api/v2/users/{username}/password`) takes no password, expired or not.
- **The legacy password change** proves itself with the current password, which must verify
  for every caller, an administrator included; an expired one verifies. A wrong one counts
  against the lock policy as a wrong login does, since the request is already authenticated
  and could otherwise guess without limit. The policy applies to the new password.
- **The password policy** (`uppercase`, `lowercase`, `digit`, `special_char`, `length`,
  `not_match_old`) is enforced by the identity service whenever either API sets a password.
  Passwords already stored are not checked.
  - *Defaults (documented: docs.jfrog.com, supported Access configurations,
    `security.password-policy`).* While no policy is stored, the policy requires no
    character classes, a length of at least 4, and a new password that differs from the old
    one. A password may never match the username, compared without case. The API has no
    field for that last rule, so it always applies.
  - *PUT and PATCH (documented: `createPasswordPolicy`, `updatePasswordPolicy`).* `PUT`
    replaces the policy, and a field it leaves out returns to its default. `PATCH` merges
    into the stored policy.
  - *A resent password is no change (observed: terraform-provider-artifactory).* A user
    record update (legacy `PUT`/`POST`, v2 `PATCH`) that sends the current password back
    leaves it as it is: no policy check, no `not_match_old`, and no reset of the password's
    age or expiry. Only `PUT …/{username}/password` treats the same password as a reuse.
    - *Evidence:* `artifactory_user`'s Update always sends `Password: plan.Password`
      (`pkg/artifactory/resource/user/user.go`, lines 810–820), as PATCH
      `access/api/v2/users/{name}`, or as POST `api/security/users/{name}` on older
      versions (lines 468–486). `TestAccUser_full_groups`
      (`resource_artifactory_user_test.go`, lines 138–209) updates a user with the same
      password against a real Artifactory, where `not-match-old` defaults to true.
    - *Inferred:* no expiry reset, because resetting it would extend the expiry on every
      `terraform apply`.
- **Deleting groups** *(inferred: no JFrog source protects `readers`, and
  `jf rt group-delete` makes no exception).* Any group may be deleted through either API,
  the seeded `readers` included. Its grants are removed from every permission (such as the
  seeded `Anything`) in the same transaction, so a later group of the same name inherits
  nothing. Seeding runs once, so `readers` does not come back.
- **Group create and update** *(documented: `createGroup`, `updateGroup`; observed:
  `platform_group` PATCHes its whole model).*
  - A create naming an unknown member answers `404` "One or more users in members were not
    found".
  - The update request carries neither name, realm, realm attributes nor members, and
    Access does not change a realm. A PATCH may still send `name`, `realm` and
    `realm_attributes` with their stored values, but answers `400` when one differs.
    `members` is ignored, since it has its own endpoint.
- **Readers of users and groups.** Administrators, and tokens whose scope covers
  `system:identities:r`, may list and read users and groups, as the permission evaluator
  decides ([0006](0006-authorization-native-permission-model.md)). A user may also read their own record. All
  writes are admin-only, except a user changing their own password.

**API keys** are shims: creation answers `400` with a message that API keys are retired,
lookup answers `404`, and `X-JFrog-Art-Api` accepts reference tokens.

**Seeded principals.** First start creates `admin` (password from configuration),
`anonymous`, the `readers` group and the `Anything` and `Any Remote` permission targets,
and the `artifactory-build-info` repository. Neither permission grants `anonymous`, as
Artifactory ships them since 7.84.3: `Anything` grants `readers` read on every repository,
and `Any Remote` grants no one
([0006](0006-authorization-native-permission-model.md#seeded-permissions-383)).

**Compatibility version strings.** `/artifactory/api/system/version` returns a
configurable Artifactory-compatible `version`, default 7.155.0 or newer, with the real
artifactweave version in `revision` and an empty `addons` list.
`/access/api/v1/system/version` returns `{"name":"<same>","version":"<same>"}`. The
Artifactory version answers any signed-in caller, and anonymous only while anonymous
access is on, because 7.x refuses it to callers
without credentials ([research 01](../01-jfrog-api-landscape.md#authentication-schemes));
the Access version stays open. `/api/system/license` is honest
(`type: "artifactweave"`); no client gates on it. `POST /api/system/usage` and
`POST /jfconnect/api/v1/backoffice/metrics/log` answer 2xx and discard a body of up to
1 MiB, and 413 to a longer one ([0016](0016-observability-and-health.md#decision)).

## Rationale

The mechanisms are dictated by the clients. A JWT with a JFrog-shaped subject is what
`jf c add` parses and what the providers pass back; a reference token is what the API-key
replacement guidance tells users to use. Retiring API keys matches JFrog's own end of
life and removes a weak credential.

Reporting a recent Artifactory version is necessary: the providers silently disable
newer code paths when the version is older, and the CLI expects the multipart probe to
exist. Reporting the real artifactweave version elsewhere keeps the lie bounded.

A token never outlives the identity it stands for. A transient identity exists only through its
token, so the tokens minted with it end with that token and refresh only if it does
([DV-093](../../implementation/deviations.md#security)); without that bound, one exchanged
OIDC token, limited to 24 hours, would become a credential with no end.

**Alternatives considered:**
- *Opaque tokens only*: simpler, but the CLI and providers read the JWT payload.
- *Symmetric JWT signing*: fine for one process, but RS256 lets a future UI or edge
  verify without the secret.
- *Reporting the true artifactweave version*: breaks every client gate.
- *A separate registry JWT with its own key, or a stored access token for the registry*:
  a second key to rotate, or a stored record for every `docker pull`, which Artifactory
  avoids with its persistence threshold. A scoped, unstored access token reuses the
  signing and verification already in place.

## Artifactory 7.x check

Audited against 7.161.32 (SaaS 7.174.0) on 2026-10-18 with the KB, Jira and client sources
([#378](https://github.com/weaveplatform/artifactweave/issues/378);
[research 05](../05-platform-identity-and-security-apis.md#artifactory-7x-check),
[research 21](../21-oidc-token-exchange.md#6-artifactory-7x-check)). The token routes, fields
and scope grammar, the legacy token shapes, the Access v2 users and groups, the account policy
endpoints and the OIDC configuration and exchange shapes match 7.x. So does who may use the
legacy `GET /api/security/token` and `POST /api/security/token/revoke`: an administrator
alone, "Requires an admin user"
([deprecated JFrog APIs](https://docs.jfrog.com/integrations/docs/deprecated-jfrog-apis),
Get Tokens and Revoke Token). A user is refused even for their own token, which they list and
revoke through `/access/api/v1/tokens` instead
([#382](https://github.com/weaveplatform/artifactweave/issues/382)). The points below record
the rest; those marked "7.x differs" still do.

**The default token lifetime.** JFrog's sources disagree:
- the [access-tokens page](https://docs.jfrog.com/administration/docs/access-tokens)
  (updated 2026-07-06) says "The default expiry is 3600 seconds";
- the Access configuration reference gives `token.default-expiry: 31536000`
  ([supported Access configurations](https://docs.jfrog.com/installation/docs/supported-access-configurations)),
  and the [recommended configurations](https://docs.jfrog.com/administration/reference/recommended-configurations)
  page says "Default value: 1 year";
- the JFrog CLI's `jf atc --expiry` help says the platform default is "1 year by default"
  (jfrog-cli `utils/cliutils/commandsflags.go`, `atcExpiry`).

Maintainer decision (2026-10-18): the default is one year, following the configuration
reference and the CLI. A token created through `POST /access/api/v1/tokens` without
`expires_in` lives one year, and `default_expiry` reads 31536000 until an administrator
changes it
([#406](https://github.com/weaveplatform/artifactweave/issues/406)).
The access-tokens page's 3600 seconds conflicts with this, and the live check on
[#216](https://github.com/weaveplatform/artifactweave/issues/216) settles which one 7.x applies. The
legacy route keeps its own one-year default, and the OIDC exchange and the registry token
their own one-hour defaults.

**Tokens:**
- A non-administrator's `expires_in: 0` on `POST /access/api/v1/tokens` gives a token of the
  default lifetime, 31536000 seconds, as captured on JFrog 7.184.0
  ([#2880](https://github.com/weaveplatform/artifactweave/issues/2880)). It was refused with 403
  before ([#406](https://github.com/weaveplatform/artifactweave/issues/406)), from the field note
  "0 for non-expirable (admin only)"
  ([createtoken](https://docs.jfrog.com/administration/reference/createtoken)). Terraform's
  `artifactory_scoped_token` always sends the field, and 0 when it is not set.
  - It follows a changed `default_expiry` **[I]**. While an administrator has set that to 0, a
    non-administrator is answered 403, "The requested token details are forbidden", with the
    field or without it, and gets no token that never expires **[I]**.
  - A project administrator who asks for project roles, and a caller known only from a token, get
    the default too, and the token they present still caps it **[I]**.
- On the legacy `POST /api/security/token` a non-administrator's `expires_in` must be more
  than 0 and at most 31536000 seconds. Anything else answers 400 with an OAuth error body,
  `{"error":"invalid_request","error_description":"The user: '<name>' can only create user
  token with expires in larger than 0 and smaller than 31536000 seconds (requested: <n>)"}`
  (#2495). 7.161.26 decides that route itself: `AccessServiceImpl.assertValidExpiresInForNonAdmin`
  refuses against `access.token.non.admin.max.expires.in`, 365 days by default, and
  `TokenResource.createOrRefreshToken` turns the refusal into `invalid_request`, 400; the same
  text is in [J] [RTFACT-22853](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-22853)
  (7.6.0). artifactweave fixes the limit at 365 days, with no setting. A transient user's
  tokens keep their own ceiling
  ([DV-093](../../implementation/deviations.md#security)).
- The legacy route's other refusals of a non-administrator are 7.161.26's too, in its order
  (`AccessServiceImpl.assertNonAdminUserCanCreateToken` and the checks it calls), each 400
  `invalid_request` with 7.x's text, where the Access route answers 403:
  - another user's name: "The user: '<caller>' can only create user token(s) for themselves
    (requested: <name>)";
  - `jfrt@<service id>:admin`: "Logged in user cannot request token with scope: <entry>"
    (`assertValidScopeForNonAdmin`);
  - a `member-of-groups:` or `applied-permissions/groups:` group the caller is not in: "The
    user: '<caller>' is not a member of the following groups: <g,...>"
    (`assertValidGroupsForNonAdmin`); 7.x joins a hash set, so with several groups the order
    is sorted here **[I]**;
  - `applied-permissions/user` asked by a token whose own scope lacks it: "user cannot create
    token with 'applied-permissions/user' if it not exists in authentication token"
    (`assertUserPermissionScopeForNonAdmin`);
  - a negative `expires_in`, which the lifetime bound above covers.

  `applied-permissions/admin` keeps the 403: 7.x accepts it through a matcher whose source is
  not open, so its text for it is unknown. `jfrt@*:admin` is refused as an administrator's is.
  7.x lets a
  non-administrator mint a token for its own groups, `api:*` with them, and repository-path
  tokens; artifactweave still refuses those with the Access route's 403.
- The legacy route refuses a create or refresh whose caller authenticated with a reference
  token, administrators included, as Bearer, as the Basic password or as the API key header:
  400 `{"error":"invalid_request","error_description":"This endpoint does not support
  reference tokens as the bearer credential. Use the Access API to create or refresh
  tokens."}`. 7.161.26's `TokenResource.assertNotReferenceToken` does so while
  `access.token.block.reference.legacy.token.endpoint` is at its default, true
  (`ConstantValues.blockReferenceTokenOnLegacyTokenEndpoint`); its default provider,
  `AccessTokenAuthenticationProviderV2`, keeps the presented value for each of those
  credentials. artifactweave has no setting for it. The same user's JWT and the Access route
  are unaffected, so `jf rt atc` configured with a reference token fails as it does on 7.x.
  The user's encrypted password is not refused, though ours is a reference token: 7.x's is
  a credential of its own that it checks as a password, and `jf config add` stores it in
  place of the password, then asks this route for its refreshable token with it.
- A refreshable token is revocable, and listed, whatever its lifetime
  ([revoketokenbyvalue](https://docs.jfrog.com/administration/reference/revoketokenbyvalue):
  "created with `force_revocable: true` or `refreshable: true`";
  [#406](https://github.com/weaveplatform/artifactweave/issues/406)).
- Revoking a non-revocable token by id answers 400 (KB
  [000005622](https://jfrog.com/help/r/artifactory-how-to-troubleshoot-failed-to-revoke-tokens-when-trying-to-revoke-a-token-through-the-ui);
  [#406](https://github.com/weaveplatform/artifactweave/issues/406)).
- Revoking a non-revocable token by value answers 404, "Token not found or not revocable"
  ([revoketokenbyvalue](https://docs.jfrog.com/administration/reference/revoketokenbyvalue);
  [#406](https://github.com/weaveplatform/artifactweave/issues/406)).
- 7.x differs: a token whose lifetime is below `persistent-expiry-threshold` (10800 s) is not
  stored, so its id reads 404
  ([supported Access configurations](https://docs.jfrog.com/installation/docs/supported-access-configurations)).
  artifactweave stores every token so that `artifactory_scoped_token` can read its token back,
  but that resource treats a 404 after create as a warning only
  (`resource_artifactory_scoped_token.go`, lines 512 to 523, terraform-provider-artifactory
  v12.11.14). Kept, as a deviation registered by #378.
- A password sent with Basic creates tokens through the Access token API only once an
  administrator turns on "Enable Token Generation via API" (`token.allow-basic-auth: false` by
  default; [createtoken](https://docs.jfrog.com/administration/reference/createtoken),
  [supported Access configurations](https://docs.jfrog.com/installation/docs/supported-access-configurations),
  [security configuration](https://docs.jfrog.com/administration/docs/security-configuration)).
  artifactweave matches it with `token.allow_basic_auth`, off by default (**Token API** above,
  [#385](https://github.com/weaveplatform/artifactweave/issues/385)). Captured on JFrog
  7.184.0, the whole Access API refuses Basic credentials.
- A token an administrator mints for a user that does not exist authenticates as a transient
  user, and a groups-scoped one acts with its groups' permissions
  ([access tokens](https://docs.jfrog.com/administration/docs/access-tokens), "Support
  Authentication for Non-existing Users";
  [#406](https://github.com/weaveplatform/artifactweave/issues/406)).
  Under `applied-permissions/user` the transient user also acts through the auto-join groups,
  as the page's table gives it: "Explicitly mapped groups plus any local Auto Join groups".
  The page says such a user "exists only for the duration of that session and is not saved
  to the database", but not how the user API answers for it or how its tokens are revoked.
  The 404 from the user API, nothing revoked by deleting the name, and revocation through the
  token API as for any other token are inferred **[I]**, and on
  [#216](https://github.com/weaveplatform/artifactweave/issues/216).
- A transient user's token mints further tokens for that user: on 7.5.7 "access token with
  time limit is eligible to be used for new access tokens" (**[J]**
  [RTFACT-23934](https://jfrog.atlassian.net/browse/RTFACT-23934), closed without a fix), and
  the access-tokens page lets every user assign tokens to themselves. JFrog 7.184.0 refuses it
  on the Access route and, for the caller's own name, on the legacy route, so artifactweave
  refuses it too (**Token API** above). The legacy route still gives a token to
  `token:<transient username>` with a groups scope;
  [DV-093](../../implementation/deviations.md#security) records why artifactweave does not.

**Account policies and seeded principals:**
- Failed Basic logins also suspend the account for a moment, answering 403 for a delay that
  grows to at most 60 seconds, and `seconds-to-unlock` defaults to 1
  ([security configuration](https://docs.jfrog.com/administration/docs/security-configuration),
  "Temporary Login Suspension";
  [supported Access configurations](https://docs.jfrog.com/installation/docs/supported-access-configurations)).
  artifactweave matches both (**Account policies** above,
  [#408](https://github.com/weaveplatform/artifactweave/issues/408)), and its 403 carries the
  REST body's wording, "recurrent login failures, please try again in N seconds" (**[J]**
  [RTFACT-29934](https://jfrog.atlassian.net/browse/RTFACT-29934) on 7.61.1;
  [#493](https://github.com/weaveplatform/artifactweave/issues/493)). The doubling, the day
  after which failures are forgotten, that the wording outlived the move into Access in 7.98,
  and leaving tokens alone are inferred, and on
  [#216](https://github.com/weaveplatform/artifactweave/issues/216).
- A locked account is refused whatever password it sends, its lock checked before the
  password (**Account policies** above;
  **[J]** [RTFACT-29453](https://jfrog.atlassian.net/browse/RTFACT-29453);
  [#475](https://github.com/weaveplatform/artifactweave/issues/475)). The 403, its Basic
  challenge and its message, "Login has failed. Due to Incorrect username/password or locked
  user.", are 7.161.26's entry point and `UserLockedException`
  ([#1485](https://github.com/weaveplatform/artifactweave/issues/1485); **[J]**
  [RTFACT-24156](https://jfrog.atlassian.net/browse/RTFACT-24156)).
- Credentials that do not verify answer 401 "Bad Credentials", 7.117 and later's
  `AccessAuthProviderUtils` text for a password Access refuses while it handles the internal
  realm, as its shipped config has it (**[J]**
  [RTFACT-31253](https://jfrog.atlassian.net/browse/RTFACT-31253) on 7.117.12;
  [#1486](https://github.com/weaveplatform/artifactweave/issues/1486)). A token or API key
  that does not verify answers the same text; 7.x's "Token failed verification: " and Access's
  reason, and the API key provider's message, are on
  [#216](https://github.com/weaveplatform/artifactweave/issues/216) (research 05).
- Since 7.84.3 `anonymous` is in neither the `Anything` nor the `Any Remote` permission
  ([permissions](https://docs.jfrog.com/administration/docs/permissions)), and artifactweave
  seeds both that way. Decision
  [0006](0006-authorization-native-permission-model.md#seeded-permissions-383) records what
  the seed grants.

**OIDC token exchange** ([research 21](../21-oidc-token-exchange.md#3-matching-and-the-token-issued)
section 3 describes each point, from
[OpenID Connect integration](https://docs.jfrog.com/administration/docs/openid-connect-integration)).
These match 7.x since [#409](https://github.com/weaveplatform/artifactweave/issues/409), as
**OIDC token exchange** above describes:
- A mapping that resolves a username adds `applied-permissions/user`, so the token acts
  through its named groups and the auto-join groups; from 7.133.10 not with a project roles
  scope (JA-18771 in
  [7.133.3](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed),
  JA-19609 in
  [7.133.10](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-713310-self-managed)).
- One mapping may combine a user with a groups pattern, and a user pattern with a groups
  pattern. It may not combine groups with a groups pattern, a user with a user pattern, or
  admin with anything (the page's combination table).
- A two-part pattern matches its template against the claim, the claim's place being a
  capture group, and a claim that does not match fails the request ("Dynamic Mapping").
- From 7.130.0 a pattern may chain more than three parts and use `op:replaceAll`,
  `op:replaceFirst` and `op:replaceLast` ("Advanced Dynamic Mappings").
- A Resource Scope mapping turns a claim such as `jfrog_scope` into an `artifact:` scope,
  and a bare repository name becomes `artifact:<repo>/**:r` (SaaS
  [7.172.1](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71721-saas)).
- With no `project_key`, "all identity mappings compete equally based on priority and
  creation time", a project's mappings included ("Identity Mappings").

These match 7.x since [#476](https://github.com/weaveplatform/artifactweave/issues/476) and
[#493](https://github.com/weaveplatform/artifactweave/issues/493)
([manage project-scoped identity mappings](https://docs.jfrog.com/administration/docs/manage-project-scoped-identity-mappings)):
- A project roles mapping may leave out `username`, as the jfrog/platform provider's
  documented example does, and its token is the synthetic subject's ("If you need strict
  group-scoped permissions, leave the Username field blank").
- An update may not change a mapping's project: "Attempting to change the project key
  returns `400 Bad Request`". The page gives no message; artifactweave's is its own.
- A mapping's scope names project roles in one project at most: "Only one project key is
  allowed per mapping" (#493). The page gives neither a status nor a message for a scope
  naming two; the `400`, the one it gives for a changed project key, is **[I]**, and the
  message is artifactweave's own.

Two choices go further than the page. First, the resource scope's entries narrow the user's
and groups' permissions, as every artifact entry does here
([0006](0006-authorization-native-permission-model.md)). The
[create-scoped-token](https://docs.jfrog.com/administration/reference/create-scoped-token)
page says resource scopes give access "without requiring any permissions to be predefined in
the platform or in any project", but a scope, and above all a claim from an external token,
never grants anything on its own here
([DV-092](../../implementation/deviations.md#security)). Second, a claim naming a wildcard
repository, another resource type or several entries fails the request. The details no
source states are inferred and listed on
[#216](https://github.com/weaveplatform/artifactweave/issues/216):
- the template read as a regular expression with its whitespace dropped, which the page's
  `({{actor}}) @jfrog.com|$1` example needs, and limited to one claim;
- which parts of a long chain are expressions and which replacements, operators replacing
  literal text, and `$1_$2` read as Java reads it;
- the table's "User" being the `username` field or an `applied-permissions/user` scope;
- another project's mappings not being tried when the request names a project;
- the `400` for a scope that names project roles in two projects;
- the bounds on claims and patterns, and the refusal of over-broad resource claims;
- the synthetic subject's form, `oidc-<provider>-<mapping>`, for a project roles mapping as for
  a groups one. The JFrog CLI reads a token subject without `/users/` as the user name
  itself, commented as the form of an OIDC groups-scope token (jfrog-cli
  `ExtractUsernameFromAccessToken`), so 7.x's synthetic subject may not be a user path at all.

## Constraints

- The signing key is sealed at rest ([0017](0017-sealed-columns-and-master-key.md)) and
  rotation keeps the previous key for verification until the longest token expiry.
- Token scopes are evaluated after the permission model, never instead of it.
- Anonymous access is off by default.

## Verification

- Token issue, refresh, revoke and reference-token tests through the Access API
  (`TestAccScopedTokenLifecycle` and `TestAccTokenRefreshAndRevokeByValue`), and what a
  refresh asks for on both routes and every store (`TestAccRefreshAsksForTheReplacedToken`).
- `TestAccProjectAdministratorMintsCurrentOwnProjectRoles` checks current project-role
  delegation.
- `TestUnitCLIDecodesThePayload` checks that issued JWT payloads decode with
  `base64.RawStdEncoding`.
- `jf c add` and `jf rt access-token-create` in the acceptance suite.
- Transient users, the admin scope, the default lifetime and the revocation statuses (#406):
  `TestAccTransientUserToken`, `TestAccRevokeNonRevocable`, `TestAccDefaultExpiryApplies`, the status
  table, the matrix's `tok-transient` and `tok-admin-scope` principals, and `tokens.feature`.
- A token needs its user: `TestAccTokenNeedsItsUser` for the refusals, and
  `TestAccTransientSelfMint` and `TestAccOIDCSelfMint` for a token whose user is stored later,
  each following the new token to what it may read and deploy;
  `TestUnitNotAfterCapsTheLifetime`; the status table's `transient` rows; the matrix's
  transient principals; and `oidc.feature`, where `jf atc` is refused with an exchanged token
  and mints once its user is stored.
- The legacy admin scope: `TestAccLegacyAdminScopeNamesThisInstance`.
- The Access API and Basic credentials: `TestAccAccessAPITakesNoBasic` for the captured
  answers, the unchanged store, the failed login a wrong password counts and the first token,
  `TestAccAccessTokenWithPassword` for the setting, and `TestAccExpiredPasswordChangesItself`.
- A locked account (#475): `TestUnitLockoutThroughBasic`, `TestUnitLockBeforeSuspensionAndPassword`,
  `TestAccLockout`, and the status table's `locked` rows before and after the unlock.
- The wording of credentials that do not verify (#1486): 401 "Bad Credentials", the exact
  body of a wrong password, a token that does not verify and a refused API key on the REST API,
  the item route and npm (`TestAccBadCredentialsWording`), and every status table row that
  quotes it.
- The entry point's challenge (#1485): `TestUnitEntryPoint` for each refusal and the UI's
  requests, `TestAccRefusedAccountsCarryTheChallenge` for a locked account, an expired password
  and a suspended login on the item route, the REST API, Docker, npm, NuGet, Access and pub,
  with the exact header and body, and `TestAccUIRequestsGetNoChallenge`.
- OIDC projects (#476): `TestUnitProjectRolesWithoutUser`, `TestUnitMappings`, the status table's
  `project-roles` rows, and `oidc.feature`'s project roles mapping in the provider example's
  shape. One project per mapping (#493): `TestUnitMappingNamesOneProject` and the status table's
  create and update rows whose scope names two projects.
- The login suspension's body (#493): `TestUnitSuspendedForMessage` pins the text, and
  `TestAccLoginSuspension` reads it on both surfaces.
  `TestAccAccessLockPolicyIsTheArtifactoryPolicies` and `TestAccLockout` run with the suspension
  off and check each answer's message, so the suspension's `403` cannot pass for the lock's
  however fast the logins come.
- Token creation with a password: `TestAccAccessTokenWithPassword`, the status table and the
  route by principal matrix at the default, and `basic_auth_tokens.feature`, where the Access
  route refuses the password, the legacy route and `jf c add` with a password still work, and
  the token from the legacy route creates one through the Access route.
- `artifactory_scoped_token` and `platform_permission` Terraform acceptance.
- OIDC: `internal/access/core/oidc` and `internal/access/core/idtoken` tests against a
  fake issuer (`idtokentest`), including every dynamic mapping example on the integration
  page; `TestAccOIDCDynamicMappings`, which follows a narrowed token to what it may read;
  `oidc.feature`, where the real `jf eot` exchanges a token and downloads with it, also
  through a dynamic mapping narrowed to one repository;
  `deploy/artifactweave/terraform/oidc` in the `terraform` job.
- Docker token flow in the OCI conformance job, and `docker login` and `crane auth login`
  against the binary; tests for scope intersection, refusal across images and routes, and
  expiry capped by the credentials.
- `TestAccSystemEndpoints` checks that the version endpoints report the configured
  compatibility version. `TestAccTelemetrySinks` checks that the usage and JFConnect metrics
  sinks answer 2xx.

## References

- [05-platform-identity-and-security-apis](../05-platform-identity-and-security-apis.md),
  tokens, auth mechanisms and JSON shapes
- [08-terraform-providers](../08-terraform-providers.md), configure-time probes
- [09-jfrog-cli-compatibility](../09-jfrog-cli-compatibility.md), token and version rows
- [21-oidc-token-exchange](../21-oidc-token-exchange.md), the exchange's wire behaviour
- <https://docs.jfrog.com/administration/docs/access-tokens>
- <https://docs.jfrog.com/user-management/docs/identity-tokens>
