# OIDC token exchange for CI workload identity

Checked against: Artifactory 7.161.32 (self-managed; SaaS 7.174.0); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)); [the 7.x check](#6-artifactory-7x-check) records it.

Research baseline: **2026-10-14**.

Access lets a CI system trade the ID token its platform signs (GitHub Actions, GitLab,
Azure DevOps, Jenkins and others) for a short-lived JFrog access token, so a pipeline
needs no stored JFrog secret. Decision [0019](decisions/0019-human-authentication-tiers.md)
puts the exchange in v1; decision [0005](decisions/0005-authentication-and-tokens.md)
records how artifactweave implements it. This report collects the wire behaviour the
clients depend on. The configuration and mapping shapes the Terraform provider sends are
also in [research 08](08-terraform-providers.md) and [research 17](17-undocumented-shapes.md).

Each claim is labelled:

| Label | Means |
|---|---|
| **[D]** | documented by JFrog at the cited URL, read on 2026-10-14 |
| **[S]** | seen in source code at the cited commit |
| **[I]** | inferred from the documented facts; not stated by any source |

## 1. The operations

- **[D]** Providers: `POST /access/api/v1/oidc` creates and answers 200;
  `GET /access/api/v1/oidc` lists; `GET|PUT|DELETE /access/api/v1/oidc/{name}`. The
  fields are `name`, `issuer_url`, `audience`, `description`, `provider_type`,
  `token_issuer`, `enable_permissive_configuration`, `use_default_proxy` and
  `azure_app_id` (the cached `createoidcconfiguration` definition). "Unless otherwise
  specified, all APIs require admin privileges."
- **[D]** Identity mappings: `POST|GET /access/api/v1/oidc/{provider_name}/identity_mappings`,
  `GET|PUT|DELETE .../identity_mappings/{mapping_name}`. A mapping has `name`,
  `description`, `claims` (a free-form object), `priority` and `token_spec`
  (`username`, `scope`, `audience`, `expires_in`, `username_pattern`, `groups_pattern`,
  `groups_patterns`, `self_revocable`); the response adds `project_key` (`createoidcidentitymapping`).
- **[D]** The operation schemas checked on 2026-12-11 document two forms of dynamic groups.
  A singular `groups_pattern` reads back as a string. A `groups_patterns` array reads back
  exactly as submitted, including a one-element list. A list accepts at most ten non-null,
  non-blank strings of up to 2,048 characters each. Uniqueness is checked after trimming.
  A non-empty list conflicts with a non-blank singular pattern and with a static groups scope.
  A blank singular field beside a list is treated as unset. Invalid elements produce HTTP 400
  with the element index, and an oversized list reports both its size and the limit.
  [Create OIDC identity mapping](https://docs.jfrog.com/administration/reference/createoidcidentitymapping.md).
- **[D]** Updating replaces the whole `token_spec`. When a list is stored, omission or JSON
  null for `groups_patterns` returns HTTP 400 and preserves the mapping. Send `[]` to clear
  the list, optionally with a replacement `groups_pattern`. To switch from singular to list,
  omit the singular field and send the list. A stored document with both forms uses the
  list during exchange. Every list entry must resolve at least one group. The groups are
  merged into one scope, and failure of any entry returns HTTP 400 with its index before
  issuance. Older nodes can discard or ignore the list during a rolling upgrade.
  [Update OIDC identity mapping](https://docs.jfrog.com/administration/reference/updateoidcidentitymapping.md).
- **[D]** The exchange, `POST /access/api/v1/oidc/token`: request `grant_type`,
  `subject_token_type`, `subject_token`, `provider_name`, `project_key`,
  `application_key`, `identity_mapping_name`, `include_reference_token`,
  `provider_type`, `job_id`, `run_id`, `repo`, `revision`, `branch`; response
  `access_token`, `token_type`, `expires_in`, `issued_token_type`, `username`,
  `reference_token`. It answers 200, 400 (bad request) or 401 (bad credentials)
  (`oidctokenexchange`). The grant type is
  `urn:ietf:params:oauth:grant-type:token-exchange` and the subject token type
  `urn:ietf:params:oauth:token-type:id_token`
  (<https://docs.jfrog.com/administration/docs/openid-connect-integration>).
- **[D]** Licensing: Enterprise X or Enterprise+ (same page).

## 2. What the clients send and read

| Client | Request | Reads | Source |
|---|---|---|---|
| jfrog-client-go `ExchangeOidcToken` | the documented fields plus `audience`, sent with no credentials; 200 required | `access_token`, `username`, `issued_token_type`, `scope`, `expires_in`, `token_type`, `refresh_token` | **[S]** `access/services/accesstoken.go`, `auth/authutils.go` at jfrog-client-go `6053434e9301` |
| `jf eot <provider> <token>` (jfrog-cli 2.75+) | `provider_type` is `GitHub`, `Azure` or `GenericOidc` (default `GitHub`); `--oidc-audience` fills `audience`; CI variables fill `job_id`, `run_id`, `repo`, `revision`, `branch` | prints `{"AccessToken":…,"Username":…}` | **[S]** `general/token/oidctokenexchange.go` at jfrog-cli-core `b47892ded3a0`; `general/token/cli.go` at jfrog-cli `8ea6691fe701` |
| setup-jfrog-cli | runs `jf eot … --url … [--oidc-audience]`; for older CLIs posts the exchange itself with `project_key` (possibly empty) and `gh_job_id`, `gh_run_id`, `gh_repo`, `gh_revision`, `gh_branch` | requires both `AccessToken` and `Username` to be non-empty; the fallback reads `errors` from a failure and derives the user from the JWT `sub` after its last `/` | **[S]** `src/oidc-utils.ts` at setup-jfrog-cli `1e5845068719` |
| jfrog/platform 2.2.11 `platform_oidc_configuration` | sends `provider_type` as `Generic OpenID Connect`, `GitHub`, `GitHub Enterprise` or `Azure`; always sends `organization` (empty for generic) and `use_default_proxy` | maps `Generic OpenID Connect` back to `generic`; for GitHub types reads `organization`, falling back to `token_issuer`; refreshes `enable_permissive_configuration` for GitHub only when in state | **[S]** `pkg/platform/resource_oidc_configuration.go` at terraform-provider-platform `1dd3a35263a3` |
| jfrog/platform 2.2.11 `platform_oidc_identity_mapping` | always sends `priority` (≥1), `claims`, `token_spec.scope`, `token_spec.audience` (default `*@*`) and `token_spec.expires_in` (default 60); `username` conflicts with both patterns; group scopes in quotes, `applied-permissions/groups:"readers"` | reads `claims` back as JSON for `claims_json`, and `token_spec` fields only when non-empty; 404 on read removes the resource | **[S]** `pkg/platform/resource_oidc_identity_mapping.go` at the same commit |

## 3. Matching and the token issued

From <https://docs.jfrog.com/administration/docs/openid-connect-integration>:

- **[D]** "If the user does not exist, they become a transient user for that request"
  and "automatically inherit all groups configured with Automatically Join New Users".
  The platform issues the token "without validating whether that user actually exists".
- **[D]** "If you need strict group-scoped permissions, leave the Username field blank
  in your identity mapping. The token will use a synthetic subject instead, preventing
  Auto Join group expansion." The synthetic subject's form is not documented.
- **[D]** Claims may use wildcards (`"repository": "jfrog/*"`,
  `"repository": "jfrog/jfrog-cli/**"`), several values, and dotted paths into nested
  claims (`custom_claims.department.group`, Artifactory 7.161.5+). How `*` differs from
  `**`, and whether a list matches any element, is not stated.
- **[D]** Priority: with a `project_key`, the project's mappings are tried before global
  ones; lower numbers first; equal priorities go to the mapping created first. "When no
  `project_key` is supplied, all identity mappings compete equally based on priority and
  creation time", a project's mappings included ("Identity Mappings").
- **[D]** The expiration time is "Limited to 24 hours, or 1440 minutes". JFrog 7.184.0 accepts
  `token_spec.expires_in` 86400 and answers 400 to 86401, and to 0 and below, as captured.
- **[D]** A mapping's token may carry several scopes, user and group scopes together,
  from 7.104.5 (SaaS 7.104.2) ([7.104.5 self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed)).
- **[D]** From 7.161.15 (SaaS 7.161.5) administrators can stop project admins seeing
  global identity mappings ([7.161.15 self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)). SaaS 7.172.1 ([release notes](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71721-saas)) adds a Resource Scope
  dynamic mapping; it is not yet in self-managed 7.161.32. The integration page dates it from
  7.161.5: a claim such as `jfrog_scope` becomes the token's resource scope, and a bare
  repository name is normalised to `artifact:<repo>/**:r`. Its patterns take the same
  syntax as the user and group patterns ("Add a Resource Scope to an Identity Mapping").
  Neither the API reference (`createoidcidentitymapping`, read 2026-10-19) nor the
  jfrog/platform provider names the `token_spec` field that carries the pattern.
- **[D]** Dynamic mapping (7.95+), "Dynamic Mapping": a pattern names its claim as
  `{{claim}}`, and "If the claim is not found, the token request fails."
  - `{{claim}}` alone takes the claim's value as it is.
  - `template | replacement` matches the template against the claim. `{{claim}}` stands for a
    capture group, and the text around it must match. The replacement builds the
    result from `$0`, the whole match, and `$1`, the group: `jf{{actor}}jf|$1` turns
    `jfuser-f12jf` into `user-f12`, and `{{actor}} | hub$0jfrog` turns `user` into
    `hubuserjfrog`. A claim that does not match fails the request:
    `jf{{mail}}jfrog.com|$0` fails for a mail that does not start with `jf`.
  - `({{actor}}) @jfrog.com|$1` turns `username@jfrog.com` into `username`. That works only
    if the template's text is a regular expression, its parentheses a group, and its
    whitespace is ignored (section 4).
  - `{{claim}} | regex | replacement` matches the claim against a regular expression.
  - A groups pattern "is applied to all groups and adds the pattern to the group scope".
- **[D]** Advanced dynamic mappings (7.130.0+, "Advanced Dynamic Mappings"): a pattern may
  chain more than three parts, and a part may be `op:replaceAll("a","b")`,
  `op:replaceFirst(…)` or `op:replaceLast(…)`. For example
  `{{actor}} | op:replaceAll("-","_") | ^([^_]+)_([^_]+)_([^_]+)_mac$ | $1_$2_$3_artifactory_cicd`
  turns `Si-for-abced_mac` into `Si_for_abced_artifactory_cicd`. The page's other examples:
  - `{{email}} | ^([^@]+)@jfrog\.com$ | $1_com | op:replaceAll(".","-")` turns
    `nick.v.goose@jfrog.com` into `nick-v-goose_com`;
  - `{{data}} | ^([^-]+)-([^-]+)$ | op:replaceFirst("a","A") | op:replaceLast("t","T") | $1_$2`
    turns `team-project` into `teAm_projecT`;
  - for a resource scope, `{{repo}} | op:replaceAll(".","-") | $1` turns `my.docker.repo`
    into `my-docker-repo`, and
    `{{email_path}} | op:replaceAll(".","-") | ^([^@]+)@.*$ | $1` turns
    `team.a@company.com/docker-prod` into `team-a`.
- **[D]** A mapping that resolves a username issues "a token with the
  `applied-permissions/user` scope", which is added to any groups scope ("Transient Users in
  OIDC Token Exchange"). User only acts through the auto-join groups, groups only through the
  named groups, and user with groups through both. 7.133.3 fixed a token from group mapping
  with dynamic user mapping that lacked the user scope (JA-18771,
  [release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed)).
  From 7.133.10 a mapping with a project roles scope no longer gets it (JA-19609,
  [release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-713310-self-managed)).
- **[D]** Which scopes one mapping may combine (the page's table under "Identity Mappings"):

  | Scope | Combines with |
  |---|---|
  | Admin | nothing |
  | User | Groups, Groups Dynamic, Resource Dynamic |
  | Groups | User, User Dynamic, Resource Dynamic |
  | User Dynamic | Groups, Groups Dynamic, Resource Dynamic |
  | Groups Dynamic | User, User Dynamic, Resource Dynamic |
  | Resource Dynamic | every scope but Admin |

  The table marks each cell with an icon; `30c2518e…svg` is a cross and `a8f4274b…svg` a
  tick.
- **[D]** Project-scoped mappings
  ([manage project-scoped identity mappings](https://docs.jfrog.com/administration/docs/manage-project-scoped-identity-mappings),
  read 2026-10-19): "There is no separate `project_key` input field on the create or update
  API. The `project_key` in the response is derived from the scope." "Only one project key is
  allowed per mapping." "The project scope of an identity mapping can't be changed after
  creation. The `token_spec.scope` must imply the same project key as the existing mapping.
  Attempting to change the project key returns `400 Bad Request`." No message is given.
- **[S]** A project roles mapping needs no `username`. The jfrog/platform provider's documented
  example `my-github-oidc-project-roles-identity-mapping` sends only
  `scope = "applied-permissions/roles:my-project:\"Project Admin\",\"Developer\""`, `audience`
  and `expires_in = 7200`, and its acceptance test creates a roles mapping without one too
  (terraform-provider-platform `docs/resources/oidc_identity_mapping.md` and
  `pkg/platform/resource_oidc_identity_mapping_test.go`, at `main`, read 2026-10-19). In the
  platform UI a project mapping asks for its project roles alone, and only a global one for a
  user name.
- **[D]** GitHub: `organization` is mandatory unless `enable_permissive_configuration`
  is true (7.110.1+), and case sensitive. Token issuer is needed "only when the OIDC
  provider URL differs from the token's issuer". Azure's `azure_app_id` is "required
  only for custom signing keys".
- **[D]** The errors for a token that matches no mapping, or does not verify, are not
  documented beyond the 400 and 401 of the operation.

## 3a. Exchanged tokens at the Docker registry

Researched for #248 on 2026-10-16: whether a token from the exchange is meant to reach
Artifactory's Docker registry, and as whom.

- **[S]** `setup-jfrog-cli` declares the outputs `oidc-token` ("JFrog OIDC token generated
  by the Setup JFrog CLI when setting oidc-provider-name") and `oidc-user` ("JFrog OIDC
  username from the OIDC token") (`action.yml` at setup-jfrog-cli `1e5845068719`).
- **[D]** Its README's OIDC examples configure the CLI with `oidc-provider-name` alone, then
  run `jf docker build` and `jf docker push` to a `docker-local` repository
  (`README.md` at the same commit).
- **[S]** `jf docker push` and `pull` log the Docker client in before running it: the
  password is the configured access token, and the user name is the configured one or,
  when there is none, the one extracted from the access token
  (`ContainerManagerLogin`, `artifactory/commands/ocicontainer/containermanager.go`, lines
  248-257, at jfrog-cli-artifactory `4a0f3827cfa0`). With an exchanged token that is
  Basic with the exchanged user and token, from which the Docker client fetches a registry
  token at the realm.
- **[S]** The JFrog Terraform providers' `oidc_provider_name` posts
  `{grant_type: "urn:ietf:params:oauth:grant-type:token-exchange", subject_token_type:
  "urn:ietf:params:oauth:token-type:id_token", subject_token, provider_name}` to
  `/access/api/v1/oidc/token`, taking the subject token from `TFC_WORKLOAD_IDENTITY_TOKEN`
  (Terraform Cloud's workload identity, not GitHub's), reads only `access_token`, and uses
  it as the Bearer credential (`OIDCTokenExchange`, `util/util.go`, and `client/client.go`
  `SetAuthToken`, at terraform-provider-shared `adad42471470`). They never reach the
  registry.
- **[D]** As section 3 records, the exchanged token's user may be transient, with its
  permissions coming from the auto-join groups, or a synthetic subject acting through its
  groups scope.
- **[I]** Artifactory therefore authorizes a `docker login` and the registry token behind
  it as it authorizes the exchanged token itself: the same user, the same scope. How it
  binds a registry token to the exchanged one, and whether revoking the exchanged token
  ends registry tokens already issued, is not documented; artifactweave binds them and
  revokes them together, the more secure reading (decision 0005). Both points are on
  #216 for the live capture.

## 4. Inferred

- **[I]** GitHub's organisation check compares the token's `repository_owner` claim,
  the claim GitHub uses for the owning organisation.
- **[I]** Azure's application signing keys are fetched with `?appid=` on the JWKS URI,
  as Microsoft documents for applications with custom signing keys.
- **[I]** `*` stops at `/` and `**` does not, by analogy with the two examples above and
  with Artifactory's Ant-style repository patterns.

Dynamic mappings, from the examples of section 3 (implemented for
[#409](https://github.com/weaveplatform/artifactweave/issues/409)):
- **[I]** The template is a regular expression with its whitespace dropped, which
  `({{actor}}) @jfrog.com|$1` needs. A template names one claim, and a template alone
  verifies the claim and yields it unchanged.
- **[I]** The operators replace literal text, since `op:replaceAll(".","-")` replaces only
  periods. They apply to the whole value, and a replacement takes its groups from matching
  the latest expression again afterwards: that is how `team-project` becomes `teAm_projecT`.
- **[I]** `$1_$2` reads group numbers as Java does (group 1, `_`, group 2). Read as Go reads
  it, `$1_` would name a group called `1_`.
- **[I]** Of the parts that are not operators, one is an expression when another follows it
  and the one before it is not an expression; the others are replacements. That reading fits
  every example on the page.
- The table's "User" is the `username` field. JFrog 7.184.0 accepts `username_pattern` with an
  `applied-permissions/user` scope, as captured, and refuses it with `username`, and a user scope
  without any name. **[I]** artifactweave still refuses the pattern with a user scope that stands
  beside project roles, which was not captured.
- The Resource Scope pattern is `token_spec.resource_scope_pattern`: of five candidate names sent
  to 7.184.0 it is the only one that reads back, and the others, `resource_pattern` among them, are
  dropped without an error. artifactweave answers 400 to `resource_pattern`, the name it used before,
  so that a request cannot lose its limit unnoticed. 7.184.0 also accepts the pattern beside an
  artifact scope and without a user, groups or roles; both are refused here
  ([DV-092](../implementation/deviations.md#security)).
- **[I]** With a `project_key`, another project's mappings are not tried; the page says only
  that the project's own come first.
- **[I]** A create or update whose scope names project roles in two projects answers 400, the
  status the page gives for a changed project key; the page says only "Only one project key
  is allowed per mapping". Several roles entries in one project are one project key.
- **[I]** A project roles mapping without a `username` issues its token for the synthetic
  subject a groups-only mapping gets, `oidc-<provider>-<mapping>` here, as the page's "leave
  the Username field blank" describes. The form is not documented: jfrog-cli's
  `ExtractUsernameFromAccessToken` reads a subject without `/users/` as the user name itself,
  commented as an OIDC groups-scope token's, so 7.x's synthetic subject may not be a user path.

## 5. Versions at the research baseline

| Component | Version |
|---|---|
| JFrog Access docs | read 2026-10-14 |
| JFrog CLI | 2.126.0 (acceptance) |
| jfrog/platform Terraform provider | 2.2.11 |
| go-jose | v4.1.5 |
| setup-jfrog-cli | `1e5845068719` (section 3a) |
| jfrog-cli-artifactory | `4a0f3827cfa0` (section 3a) |
| terraform-provider-shared | `adad42471470` (section 3a) |

## 6. Artifactory 7.x check

Audited on 2026-10-18 against Artifactory 7.161.32 (SaaS 7.174.0) with the KB, Jira and
client sources ([#378](https://github.com/weaveplatform/artifactweave/issues/378)). The
integration page was read as `.md`, updated 2026-10-13.

**Confirmed for 7.x:** the operations and shapes of section 1, what the clients send and read
(section 2), transient users and the synthetic subject, nested claims, the 24-hour limit and
the order of mappings with a `project_key`.

**Corrected here:** section 3 left out how a two-part pattern matches, the 7.130.0
operators, the user scope that a resolved username adds, which scopes one mapping may
combine, and how mappings compete without a `project_key`.

**Where artifactweave differs:** since
[#409](https://github.com/weaveplatform/artifactweave/issues/409), artifactweave follows
section 3 on those five points and the Resource Scope mapping, and since
[#476](https://github.com/weaveplatform/artifactweave/issues/476) on project roles mappings
without a `username` and the project that cannot change, and since
[#493](https://github.com/weaveplatform/artifactweave/issues/493) on one project key per
mapping. One choice differs: a resource scope from a claim narrows the permissions of the
token's user and groups and never grants on its own, where 7.x grants it without permissions
([DV-092](../implementation/deviations.md#security)). Decision 0005's
[7.x check](decisions/0005-authentication-and-tokens.md#artifactory-7x-check) records it.

**Unconfirmed for 7.x**, for the live check on
[#216](https://github.com/weaveplatform/artifactweave/issues/216):
- `*` and `**` in claims (section 4);
- the dynamic mapping details of section 4: the template as a regular expression, the
  operators, `$1_$2`, which parts are expressions and
  another project's mappings;
- the status for a scope that names project roles in two projects (section 4);
- the synthetic subject's form, for a project roles mapping without a `username` as for a
  groups-only one (section 4);
- what `self_revocable` changes;
- whether an exchanged token shorter than six hours can be revoked. 7.133.3 fixed revoking one
  with a project roles scope (JA-18290,
  [release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed)).
