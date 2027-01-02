# 08: The JFrog Terraform providers

Checked against: Artifactory 7.161.32

The three JFrog providers are the GitOps client artifactweave must satisfy unchanged. This
document records what each provider calls at configure time, every resource and data
source, the endpoints and exact status codes each resource needs, and the version gates
that the reported Artifactory version unlocks.

Research baseline: **2026-10-12**. Sources: the provider sources on GitHub at the versions
below, the shared client library `jfrog/terraform-provider-shared`, and the Terraform
Registry documentation. Versions and dates match the GitHub release pages. Items marked
*(unverified)* lack a primary source.

| Provider | Version | Released | Source |
|---|---|---|---|
| `jfrog/artifactory` | v12.11.14 | 2026-09-11 | https://github.com/jfrog/terraform-provider-artifactory |
| `jfrog/platform` | v2.2.11 | 2026-08-25 | https://github.com/jfrog/terraform-provider-platform |
| `jfrog/project` | v1.9.9 | 2026-08-24 | https://github.com/jfrog/terraform-provider-project |
| shared client | main | | https://github.com/jfrog/terraform-provider-shared |

The Terraform Registry's jfrog namespace (https://registry.terraform.io/namespaces/jfrog,
read 2026-12-21) has nine more providers, none pinned and none used by a scenario; each has an owning phase:
`jfrog/xray` (P26), `jfrog/apptrust` and `jfrog/unifiedpolicy` (P25), `jfrog/distribution`
(P24), `jfrog/runtime` (P27), and `jfrog/mission-control`, `jfrog/myjfrog`, `jfrog/pipeline`
and `jfrog/bridge` (P40).

## Provider configuration and configure-time behaviour

Configuration: `url` (`JFROG_URL` / `ARTIFACTORY_URL`), `access_token`
(`JFROG_ACCESS_TOKEN`, sent as Bearer), `api_key` (deprecated, `X-JFrog-Art-Api`, ignored
when a token is set), `oidc_provider_name` (Terraform Cloud workload identity exchanged
through `POST /access/api/v1/oidc/token`). The shared client discards the URL path and
keeps only `scheme://host`, then prefixes `/artifactory`, `/access`, `/event`,
`/lifecycle` and `/worker` itself
(https://github.com/jfrog/terraform-provider-shared/blob/main/client/client.go), so
`url = "https://host/artifactory"` and `url = "https://host"` are equivalent.

At configure time (https://github.com/jfrog/terraform-provider-artifactory/blob/master/pkg/artifactory/provider/framework.go,
https://github.com/jfrog/terraform-provider-shared/blob/main/util/util.go,
https://github.com/jfrog/terraform-provider-shared/blob/main/util/provider.go):

1. `GET /artifactory/api/system/version`; only `version` is parsed.
2. Asynchronous `POST /artifactory/api/system/usage` with
   `{"productId":"terraform-provider-artifactory/<v>","features":[{"featureId":"Partner/ACC-007450"},{"featureId":"Terraform/<tfver>"}]}`;
   failures are ignored.
3. The platform provider additionally calls `GET /access/api/v1/system/version` and parses
   the `name` field as the Access version. A missing endpoint is only a warning, but
   `platform_lifecycle_stage`, `platform_lifecycle` (≥7.155.0) and newer OIDC fields
   (≥7.138.0 / 7.144.0) then misbehave.

There is **no licence check**. `CheckArtifactoryLicense` exists in the shared library with
no callers, the `check_license` provider attribute was removed, and only the
`platform_license` resource reads `/artifactory/api/system/license`.

User-Agent: `jfrog/terraform-provider-{artifactory,platform,project}/<version>`.

Version gates enforced per resource (`ValidArtifactoryVersion` and `CheckVersion`):

| Artifactory version | Resource or field |
|---|---|
| 7.53.1 | project environments on repositories |
| 7.72.0 | `platform_permission` |
| 7.84.3 | users through Access v2 (older servers use `/api/security/users`) |
| 7.90.10 | `platform_aws_iam_role` |
| 7.104.0 | Helm enforce-layout fields |
| 7.107.1 | multiple `environments` on a repository |
| 7.122.0 | remote Terraform repository fields |
| 7.128.0 | `roles` on groups |
| 7.146.0 | `customHttpHeaders` on remote generic repositories |
| Access 7.138.0 / 7.144.0 | newer OIDC configuration fields |
| Access 7.155.0 | `platform_lifecycle_stage`, `platform_lifecycle` |

artifactweave reports 7.155.0 or newer on both endpoints so no code path is silently
disabled (see [06-system-configuration-and-descriptor.md](06-system-configuration-and-descriptor.md)).

## `jfrog/artifactory`

The endpoint/status tables record provider requirements, not universal current
availability. [Research 10](10-scope-and-tiers.md) distinguishes implemented handlers,
generated/prefix stubs and missing routes. A successful provider configure step does not
prove a resource works.

### Repository resources

`artifactory_<local|remote|virtual|federated>_<type>_repository`, one resource per package
type. Each calls:

| Call | Expected status |
|---|---|
| `PUT /artifactory/api/repositories/{key}` (create) | any 2xx |
| `GET /artifactory/api/repositories/{key}` | 200 |
| `POST /artifactory/api/repositories/{key}` (update) | 2xx |
| `DELETE /artifactory/api/repositories/{key}` | **exactly 200** (framework resources); 200, 400 or 404 (sdkv2 resources) |
| `HEAD /artifactory/api/repositories/{key}` | 200 / 404 |
| `PUT` / `DELETE /access/api/v1/projects/_/attach/repositories/{repo}[/{project}]` | 204 |

`GetArtifactCount` (`GET /api/storage/{key}?list&deep=1&listFolders=0`) exists in the
code but is never called. There are no untyped `artifactory_local`, `artifactory_remote` or
`artifactory_virtual` resources in v12.

Package types per class (from `provider/resources.go` and `provider/framework.go`):

| Class | Types |
|---|---|
| local (40) | alpine, ansible, bower, cargo, chef, cocoapods, composer, conan, conda, cran, debian, docker_v1, docker_v2, gems, generic, gitlfs, go, gradle, helm, helmoci, hex, huggingfaceml, ivy, machinelearning, maven, nix, npm, nuget, oci, opkg, pub, puppet, pypi, rpm, sbt, swift, terraform_module, terraform_provider, terraformbackend, vagrant |
| remote (41) | aieditorextensions, alpine, ansible, bazel, bower, cargo, chef, cocoapods, composer, conan, conda, cran, debian, docker, gems, generic, gitlfs, go, gradle, helm, helmoci, hex, huggingfaceml, ivy, jetbrainsplugins, maven, nix, npm, nuget, oci, opkg, p2, pub, puppet, pypi, rpm, sbt, swift, terraform, vcs |
| virtual (33) | alpine, ansible, bower, chef, cocoapods, composer, conan, conda, cran, debian, docker, gems, generic, gitlfs, go, gradle, helm, helmoci, hex, ivy, maven, nix, npm, nuget, oci, p2, pub, puppet, pypi, rpm, sbt, swift, terraform |
| federated (37) | alpine, ansible, bower, cargo, chef, cocoapods, composer, conan, conda, cran, debian, docker, docker_v1, docker_v2, gems, generic, gitlfs, go, gradle, helm, helmoci, huggingfaceml, ivy, maven, npm, nuget, oci, opkg, puppet, pypi, releasebundles, rpm, sbt, swift, terraform_module, terraform_provider, vagrant |

Current dedicated local format support covers `docker_v2`, `generic`, `go`, `gradle`,
`ivy`, `sbt`, `helm`, `helmoci`, `maven`, `npm`, `nuget`, `oci`, `pypi`,
`terraform_module`, `terraform_provider` and `terraformbackend`. P9/P10 implement
remote/virtual protocol behavior; P13 adds federation synchronization. Repository
configuration acceptance for other types does not provide a native package protocol:
P29–P33 own the remaining ecosystems, and P15/P24 own release bundles. See the
[capability roadmap](../implementation/capability-roadmap.md) for every type and class.
P8 implements the local Terraform backend state API and native exit checks
([research 32](32-terraform-backend.md), [decision 0041](decisions/0041-terraform-backend.md)).
`artifactory_local_terraform_module_repository` and `..._provider_repository` send
`packageType: "terraform"` with `terraformType` `module` or `provider`; bare `terraform` is no
local type in the map ([research 31](31-terraform.md) section 5).

Provider-specific quirks captured in [03-repository-configuration-model.md](03-repository-configuration-model.md):
`terraformType` is sent lower-case; `priorityResolution`, `downloadRedirect`,
`cdnRedirect`, `enableFileListsIndexing` and `blockPushingSchema1` are typed as strings on
local and federated repositories by JFrog's JSON documentation, but Artifactory sends
booleans and the provider decodes them as Go `bool`, so artifactweave writes booleans and
reads both ([research 03](03-repository-configuration-model.md#typing-traps), DV-027);
several JSON keys (`dockerTagRetention`, `pyPIRepositorySuffix`,
`symbolServerUrl`, `terraformRegistryUrl`, `terraformProvidersUrl`, `dockerProjectId`,
`useNamespaces`, `hideUnauthorizedResources`, `resolveDockerTagsByTimestamp`,
`rejectInvalidJars`, `forceMetadataNameVersion`, `forceNonDuplicateChart`) are known only
from the provider structs.

### Other resources

| Group | Resource | Endpoints and required status |
|---|---|---|
| Artifacts | `artifactory_artifact` | `PUT /artifactory/{repo}/{path}` 201, `GET /artifactory/api/storage/{repo}/{path}` 200, `DELETE /artifactory/{repo}/{path}` 204 |
| | `artifactory_item_properties` | `GET /artifactory/api/storage/{repo}/{path}?properties` 200; `PATCH /artifactory/api/metadata/{repo}/{path}?recursiveProperties=0\|1` with `{"props":{...}}` 204; `DELETE /artifactory/api/storage/{repo}/{path}?properties=...` 204 |
| Users | `artifactory_user`, `artifactory_managed_user`, `artifactory_unmanaged_user`, `artifactory_anonymous_user` | ≥7.84.3: `POST /access/api/v2/users` 201, `GET/PATCH/DELETE /access/api/v2/users/{name}` 200/200/204, `PATCH .../groups`; otherwise `PUT/GET/POST/DELETE /artifactory/api/security/users/{name}`. `artifactory_anonymous_user` reads the seeded `anonymous` user |
| Groups | `artifactory_group` | `PUT /artifactory/api/security/groups/{name}` **201** (create and update-with-members), `GET ...?includeUsers=true\|false` 200, `POST` 2xx, `DELETE` 200 |
| Permissions | `artifactory_permission_target` (deprecated in favour of `platform_permission`) | `/artifactory/api/v2/security/permissions/{name}`: POST 201, PUT 200, GET 200, HEAD 200/404, DELETE 200 |
| Tokens | `artifactory_scoped_token` | `POST /access/api/v1/tokens` **200**; reads `token_id` from the response; sends `project_key` even when `""`; never sends `force_revocable`; `GET /access/api/v1/tokens/{id}` 200, 404 removes from state; `DELETE` 200 |
| | `artifactory_api_key` (deprecated) | `POST /artifactory/api/security/apiKey` **201**, `GET` 200, `PUT` 200, `DELETE` 200 |
| | `artifactory_access_token` | removed in v12 |
| Keys | `artifactory_keypair` | `POST /artifactory/api/security/keypair/` **201**; `GET .../{name}` 200 returning `{pairName,pairType,alias,publicKey}`; `DELETE` 200 |
| | `artifactory_certificate` | `POST /artifactory/api/system/security/certificates/{alias}` 200 (PEM, `text/plain`), `GET .../certificates` 200 (`fingerPrint`, matched case-insensitively), `DELETE` 200 |
| | `artifactory_distribution_public_key` | `POST /artifactory/api/security/keys/trusted` **201**; `GET` 200 `{"keys":[{kid,alias,fingerprint,key,issued_on,issued_by,valid_until}]}`; `DELETE .../{key_id}` 204 or 200 |
| Security config | `artifactory_general_security` | YAML `PATCH /artifactory/api/system/configuration` 200 with `{security:{anonAccessEnabled, passwordSettings:{encryptionPolicy}}}`; reads `GET /artifactory/api/securityconfig` (JSON), not the XML descriptor; served (CFG-04, [#1828](https://github.com/weaveplatform/artifactweave/issues/1828)) with the policy in upper case, so a refreshed plan is empty ([research 06](06-system-configuration-and-descriptor.md#general-security-read)). Delete sends no request and only warns that the security configuration cannot be deleted, so the settings stay as last applied |
| | `artifactory_password_expiration_policy` | `GET/PUT /artifactory/api/security/configuration/passwordExpirationPolicy` 200; decodes `enabled` as bool and `passwordMaxAge` as int |
| | `artifactory_user_lock_policy` | `GET/PUT /artifactory/api/security/userLockPolicy` 200 |
| | `artifactory_vault_configuration` | `GET /access/api/v1/vault/configs`, `PUT/DELETE .../{name}`; generated 501s; P38 |
| | `artifactory_global_environment` | `POST /access/api/v1/environments` **201** `{name}`; `GET` 200; `POST .../{name}/rename` 200; `DELETE` 204 or 404 |
| System config (YAML PATCH) | `artifactory_backup`, `artifactory_mail_server`, `artifactory_property_set`, `artifactory_proxy`, `artifactory_repository_layout`, `artifactory_ldap_setting`, `artifactory_ldap_group_setting`, `artifactory_oauth_settings`, `artifactory_trashcan_config`, `artifactory_saml_settings` (deprecated) | `PATCH /artifactory/api/system/configuration` with `application/yaml` 200 (sections `backups`, `mailServer`, `propertySets`, `proxies`, `repoLayouts`, `security.ldapSettings`, `security.ldapGroupSettings`, `security.oauthSettings` (the provider nests it under a top-level `security` key; this page earlier listed it as a top-level `oauthSettings`, which is wrong), `trashcanConfig`); reads `GET /artifactory/api/system/configuration` (XML); `artifactory_oauth_settings` reads `GET /artifactory/api/oauth` (JSON). The export carries no `ldapSettings` or `ldapGroupSettings`, as 7.161.26's descriptor has neither (#1893, #1905), so `artifactory_ldap_setting` and `artifactory_ldap_group_setting` apply but cannot read back, here as on 7.x, where JFrog's own tests of both skip from 7.57.1; `artifactory_ldap_setting_v2` and `artifactory_ldap_group_setting_v2` manage them ([research 06](06-system-configuration-and-descriptor.md#what-artifactweave-serves)). The required `configuration` reference qualifies `artifactory_backup`, `artifactory_mail_server`, `artifactory_property_set`, `artifactory_proxy` and `artifactory_repository_layout` ([#1837](https://github.com/weaveplatform/artifactweave/issues/1837)) |
| Access LDAP | `artifactory_ldap_setting_v2`, `artifactory_ldap_group_setting_v2` | `POST/PUT /access/api/v1/ldap/settings/`, `GET/DELETE .../{id}`; `POST/PUT /access/api/v1/ldap/groups/`, `GET/DELETE .../{id}`, `POST .../{name}/refresh`; the settings are implemented (LDAP-01, [#1832](https://github.com/weaveplatform/artifactweave/issues/1832)): create answers 201, update 200, read and delete of a gone key 404, and the write-only `manager_password` is kept when omitted and never returned, so a refreshed plan is empty ([research 05](05-platform-identity-and-security-apis.md#ldap-connections)); the group settings are implemented (LDAP-03, [#1834](https://github.com/weaveplatform/artifactweave/issues/1834)): create answers 201 and update 200, the refresh the provider sends after each answers 200, or 400 when the setting's connection is disabled, which the provider reports as a warning, and read and delete of a gone name 404 ([research 05](05-platform-identity-and-security-apis.md#ldap-groups)). The required `ldap-groups` reference qualifies `artifactory_ldap_group_setting_v2` in two settings with `artifactory_ldap_setting_v2`, and the connection itself in two revisions with an omitted and a cleared manager password ([#1837](https://github.com/weaveplatform/artifactweave/issues/1837)) |
| Retention | `artifactory_package_cleanup_policy` | `POST /artifactory/api/cleanup/packages/policies/{key}` 201 (`enabled` omitted on create), `POST .../enablement` 200 only when true, `GET` 200, `PUT` 200 then enablement, `DELETE` **200**; ≥7.111.2 for day-based fields |
| | `artifactory_archive_policy` | `/artifactory/api/archive/v2/packages/policies/{key}[/enablement]` (≥7.102.0). The provider creates the policy, posts enablement separately, reads it back and requires HTTP 200 on delete. The [archive-policy scenario](../../deploy/artifactweave/terraform/archive-policy) exercises this lifecycle with 12.11.14. |
| | `artifactory_release_bundle_v2_cleanup_policy` | `/artifactory/api/cleanup/bundles/policies/{key}[/enablement]` (≥7.104.2); generated 501s; P24 |
| Replication | `artifactory_local_repository_single_replication`, `artifactory_local_repository_multi_replication`, `artifactory_remote_repository_replication`, `artifactory_pull_replication` (deprecated), `artifactory_push_replication` (deprecated) | `PUT/GET/POST/DELETE /artifactory/api/replications/{repo}`; multi `/replications/multiple/{repo}`; each verifies `rclass` through `GET /artifactory/api/repositories/{key}` |
| Lifecycle | `artifactory_release_bundle_v2`, `artifactory_release_bundle_v2_promotion` | `POST /lifecycle/api/v2/release_bundle?async=false[&project=]` (+ `X-JFrog-Signing-Key-Name`), `GET/DELETE /lifecycle/api/v2/release_bundle/records/{name}/{version}`; `POST /lifecycle/api/v2/promotion/records/{name}/{version}`, `GET/DELETE .../{created}`; prefix 501; P24 |
| Webhooks (24) | `artifactory_{artifact, artifact_property, artifact_lifecycle, docker, build, release_bundle, distribution, artifactory_release_bundle, destination, user, release_bundle_v2, release_bundle_v2_promotion}_webhook` and the matching `_custom_webhook` | `POST /event/api/v1/subscriptions` **201**, `GET .../{key}` 200, `PUT` **204**, `DELETE` 204. Event names are validated client-side and echoed verbatim; see [07-webhooks-retention-projects.md](07-webhooks-retention-projects.md) |

`artifactory_ldap_group_setting` deletes by reading every group setting from the XML
descriptor, sending `security.ldapGroupSettings: ~` and then PATCHing back the settings it
read, apart from its own (`resourceLdapGroupSettingsDelete`, provider 12.11.14). The XML
carries no group settings, as 7.161.26's does not (#1905), so here that delete clears every
group setting, including those `artifactory_ldap_group_setting_v2` manages, and writes none
back. Even where
the XML carried them it was a read-modify-write on the client that could restore a setting
deleted through the Access API in between. A configuration manages group settings with the
v2 resource only, as the `ldap-groups` reference does.

Data sources: `artifactory_file`, `artifactory_fileinfo`, `artifactory_file_list`,
`artifactory_group`, `artifactory_user`, `artifactory_permission_target`,
`artifactory_repositories` (`GET /artifactory/api/repositories/?type=&packageType=&project=`; observed against artifactweave on 2026-10-12: the provider sends a **trailing slash** on this path, so the router must treat `/api/repositories/` and `/api/repositories` alike),
`artifactory_local` (deprecated), and one data source per repository type
(`artifactory_local_*`, `artifactory_remote_*`, `artifactory_virtual_*`,
`artifactory_federated_*`).

## `jfrog/platform`

| Resource | Endpoints and required status | Gate |
|---|---|---|
| `platform_permission` | `POST /access/api/v2/permissions` 201, `GET/DELETE .../{name}` 200/204, `PUT/DELETE .../{name}/{artifact\|build\|release_bundle\|destination\|pipeline_source}` | 7.72.0 |
| `platform_group`, `platform_group_members` | `POST /access/api/v2/groups` **201**, `GET/PATCH .../{name}` 200, `DELETE` **204**, `PATCH .../{name}/members` 200 | `roles` 7.128.0; no other gate |
| `platform_global_role` | `POST /access/api/v1/roles` 201 (`{code,message}`), `GET/PUT/DELETE .../{name}` 200 | |
| `platform_oidc_configuration` | `POST /access/api/v1/oidc` **200**, `GET/PUT/DELETE .../{name}` 200; sends `organization` (required for GitHub types) and `project_key`; `provider_type` in `generic`, `GitHub`, `GitHub Enterprise`, `Azure` | 7.73.1; Access 7.138 / 7.144 |
| `platform_oidc_identity_mapping` | `POST /access/api/v1/oidc/{provider}/identity_mappings` 200, `GET/PUT/DELETE .../{name}` 200 | |
| `platform_saml_settings` | `POST /access/api/v1/saml`, `GET/PUT/DELETE .../{name}`; settings managed ([SAML-01](https://github.com/weaveplatform/artifactweave/issues/2624)); an enabled setting signs users in through native login since SAML-02 ([#2632](https://github.com/weaveplatform/artifactweave/issues/2632)); `TestAccSAMLSettingsProviderShape` replays v2.2.11's calls | 7.83.1 |
| `platform_scim_user` ([source](https://github.com/jfrog/terraform-provider-platform/blob/v2.2.11/pkg/platform/resource_scim_user.go)) | Arguments: `username` (required, replaces on change), `emails` (required set of at least one `{value, primary}`, both required; **replaces on change**), `active` (optional, computed, default true); read-only `groups` (set of `{value}`) and `meta` (map of strings). Create `POST /access/api/v1/scim/v2/Users` with `schemas`, `userName`, `active`, `emails[value, primary]`; Read `GET .../Users/{username}`; Update `PUT .../Users/{username}` with the Create body; Delete `DELETE .../Users/{username}`. No PATCH and no list. Every call treats a status of 400 or more as an error and any other as success, so it requires no one status (artifactweave answers 201, 200, 200 and 204); the error body is decoded as `status` (an integer), `detail` and `schemas`, and only `detail` is shown. A 404 on Read is an error too: the check for it that would drop the resource from state comes after the error check and never runs, so a user deleted behind the provider fails the refresh instead of being planned again. Import is by `username`, passed through and then read. Served ([research 45](45-scim-provisioning.md#users), SR-18); the Terraform scenario is [QUA-02](https://github.com/weaveplatform/artifactweave/issues/2696)'s | The resource source has no version check; SCIM is served from 7.17.0 (SR-01) |
| `platform_scim_group` ([source](https://github.com/jfrog/terraform-provider-platform/blob/v2.2.11/pkg/platform/resource_scim_group.go)) | Arguments: `id` (required, replaces on change), `display_name` (required, replaces on change), `members` (required set of at least one `{value, display}`, both required); read-only `meta` (map of strings). Create `POST /access/api/v1/scim/v2/Groups` with `schemas`, `id`, `displayName`, `members[value, display]`; Read `GET .../Groups/{id}`; Update `PUT .../Groups/{id}` with the Create body; Delete `DELETE .../Groups/{id}`. No PATCH and no list. Statuses, the error body and the 404 on Read are as for `platform_scim_user` (artifactweave answers 201, 200, 200 and 204). Import is by `id`, passed through and then read. Served ([research 45](45-scim-provisioning.md#groups), SR-18); the Terraform scenario is [QUA-02](https://github.com/weaveplatform/artifactweave/issues/2696)'s | The resource source has no version check; SCIM is served from 7.17.0 (SR-01) |
| `platform_crowd_settings`, `platform_http_sso_settings` | `PUT/GET /access/api/v1/crowd`, `/access/api/v1/httpsso`; generated 501s; P21 | 7.64.0 / 7.57.1 |
| `platform_aws_iam_role` | `PUT /access/api/v1/aws/iam_role`, `GET/DELETE .../{username}`; generated 501s; P38 | 7.90.10 |
| `platform_license` | `POST /artifactory/api/system/licenses`, `GET /artifactory/api/system/license` | |
| `platform_reverse_proxy` | `GET/POST /artifactory/api/system/configuration/webServer` 200; reads and writes `httpsPort` (docs say `sslPort`: both are emitted), never sends `serverNameExpression` or `artifactoryPort`; its `server_provider` (`DIRECT`, `NGINX`, `APACHE`) is sent as `webServerType`, and `dockerReverseProxyMethod` is one of `SUBDOMAIN`, `REPOPATHPREFIX`, `PORTPERREPO` (an earlier revision listed `DIRECT` as a method). Its delete sends no request and warns "Reverse proxy cannot be deleted", so the settings outlive `terraform destroy`; the required `reverse-proxy` reference qualifies it ([#1837](https://github.com/weaveplatform/artifactweave/issues/1837)) | |
| `platform_workers_service` | `POST /worker/api/v1/workers` 201, `PUT` 200, `GET .../{key}` 200 (404 removes the resource), `DELETE .../{key}` 204. Secrets are sent and never read back; a secret dropped from the configuration is sent with `markedForRemoval`. `description` is read back as a string, so a configuration always sets it. A worker without a filter reads back an empty `filterCriteria` object, which the provider maps to null. The required [workers scenario](../../deploy/artifactweave/terraform/workers) qualifies all three filter shapes in two revisions ([#2252](https://github.com/weaveplatform/artifactweave/issues/2252)) | 7.94 |
| `platform_lifecycle_stage`, `platform_lifecycle` | `POST /access/api/v2/stages`, `GET/PATCH/DELETE .../{name}[?project_key]`; `GET/PATCH /access/api/v2/lifecycle`; served, and proved by the [`lifecycle` scenario](../../deploy/artifactweave/terraform/lifecycle/README.md). The delete of `platform_lifecycle` sends no request, so a stage it lists has to leave the lifecycle before that stage is deleted | Access 7.155.0 |
| `platform_myjfrog_ip_allowlist` | deprecated provider resource; replaced by the `jfrog/myjfrog` provider resource. IP allowlisting remains in P40, with explicit account/hosting contracts | |

No active data sources.

## `jfrog/project`

| Resource | Endpoints and required status |
|---|---|
| `project` (legacy) and `project_project` | `POST /access/api/v1/projects` 201, `GET/PUT/DELETE .../{key}` 200/200/204, the DELETE 400 while a repository that Terraform does not manage still belongs to the project; sends `admin_privileges{manage_members,manage_resources,manage_remote_repository,index_resources}`, `soft_limit`, `storage_quota_email_notification`; nested users, groups, roles and repositories go through the endpoints below |
| `project_user`, `project_group` | `GET /access/api/v1/projects/{key}/users\|groups` 200, `PUT/DELETE .../{users\|groups}/{name}` 200/204 |
| `project_role` | `GET/POST /access/api/v1/projects/{key}/roles` 200/201, `PUT/DELETE .../roles/{name}` 200/204; validator has 32 actions and omits `READ_POLICIES_SECURITY` |
| `project_repository` | `PUT /access/api/v1/projects/_/attach/repositories/{repo}/{key}?force=true` **204**, then polls `GET /artifactory/api/repositories/{key}` with backoff until `projectKey` equals the project (attach must be synchronous); `DELETE .../attach/repositories/{repo}` 204; `GET /artifactory/api/repositories?project={key}`; `GET /access/api/v1/projects/_/repositories/{repo}` |
| `project_share_repository`, `project_share_repository_with_all` | `PUT/DELETE /access/api/v1/projects/_/share/repositories/{repo}/{target_project}` 204 (≥7.90.1); `.../share/repositories/{repo}` for all |
| `project_environment` | `POST/GET /access/api/v1/projects/{key}/environments` 201/200, `POST .../{env}/rename` 200, `DELETE .../{env}` 204 |

No data sources.

Pinned provider 1.9.9 exposes both project aliases; it deprecates the legacy `project`
resource. The [pinned source](https://github.com/jfrog/terraform-provider-project/blob/v1.9.9/docs/resources/project.md)
defines that compatibility. P11/#1748 exercises both aliases and every standalone resource
above through the required `projects` fixture, including empty plans, native role/share
revocation, quota effects and verified destruction. This is ArtifactWeave application
evidence, separate from vendor runtime observations.

## CI notes

In the JFrog-provider configuration fixture, `terraform init` installs the providers;
the provider contacts artifactweave when it configures for `plan` or `apply`. P0 proved
that configure step before repository reads were implemented. P4 completed apply,
an empty plan and destroy, and P7/P8 extended the repository-type coverage.

P9/#637 adds the `remote-repositories` reference: generic, Docker, OCI, Helm OCI,
npm, Go, Maven, Gradle, Ivy, SBT, PyPI, NuGet, Helm and Terraform, using the fourteen
resource schemas in pinned provider 12.11.14. Terraform remote modules and providers
share `artifactory_remote_terraform_repository` with distinct endpoint fields; no
remote `terraformbackend` resource exists. The fixture exercises both revisions of
configuration, empty refreshed plans, secret redaction/sealing and destroy, without
using configuration round-trip as evidence of native package retrieval. Resource names
and fields were checked against the pinned binary's `terraform providers schema -json`
and [pinned source](https://github.com/jfrog/terraform-provider-artifactory/tree/v12.11.14/pkg/artifactory/resource/repository/remote).

P10/#1531 adds the `virtual-repositories` reference: all 33 virtual resources of the
table above, each over a local and a remote member of its type (P2 over a P2 remote and a
local Maven repository: no local P2 resource exists, and 7.x refuses a Generic member
under a P2 virtual, [decision 0008](decisions/0008-virtual-repositories.md) R11) and deploying to the local
one, with every field the
[pinned virtual resources](https://github.com/jfrog/terraform-provider-artifactory/tree/v12.11.14/pkg/artifactory/resource/repository/virtual)
offer set away from its default. Thirty-one are SDKv2 resources whose virtual fields
come from `virtual.go`'s base schema and the type's own file; Hex and Nix are framework
resources (`NewHexVirtualRepositoryResource`, `NewNixVirtualRepositoryResource`), and
Hex's `hex_primary_keypair_ref` is required. OCI and Helm OCI send
`resolve_oci_tags_by_timestamp` as `resolveDockerTagsByTimestamp`. A second revision
reverses every member list. The provider posts a usage report for each resource
operation (`util.SendUsageResource*`), so this scenario makes several hundred a
minute; they are ordinary requests
([decision 0043](decisions/0043-api-reliability.md#classes-moved-since)), so the
default request budgets hold them.

The current roots are in `deploy/artifactweave/terraform/`; `test/terraform/run.sh`
installs the pinned JFrog release archives into a checksum-verified filesystem mirror
and drives the CI apply/plan/destroy checks. The separate native registry/backend
scenarios do contact artifactweave during `terraform init`: they install private
modules/providers and configure remote state. See
[CI's Terraform scenarios](../testing/ci.md#terraform-scenarios) and the P8 protocols in
[research 31](31-terraform.md) and [32](32-terraform-backend.md).

Primary URLs: https://registry.terraform.io/providers/jfrog/artifactory/latest/docs,
https://registry.terraform.io/providers/jfrog/platform/latest/docs,
https://registry.terraform.io/providers/jfrog/project/latest/docs,
https://github.com/jfrog/terraform-provider-artifactory/tree/master/docs/resources,
https://github.com/jfrog/terraform-provider-artifactory/blob/master/pkg/artifactory/provider/framework.go,
https://github.com/jfrog/terraform-provider-artifactory/blob/master/pkg/artifactory/provider/resources.go,
https://github.com/jfrog/terraform-provider-artifactory/blob/master/pkg/artifactory/resource/repository/repository.go,
https://github.com/jfrog/terraform-provider-shared/blob/main/util/util.go,
https://github.com/jfrog/terraform-provider-shared/blob/main/util/provider.go,
https://github.com/jfrog/terraform-provider-shared/blob/main/client/client.go,
https://github.com/jfrog/terraform-provider-platform/tree/main/pkg/platform,
https://github.com/jfrog/terraform-provider-project/tree/master/pkg/project/resource.
