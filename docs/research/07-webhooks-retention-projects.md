# 07: Webhooks, retention policies and projects

Checked against: Artifactory 7.161.32

Three platform features that GitOps users manage through Terraform and that artifactweave
delivers in P11 (administration and documented execution) and P19a (webhook delivery, cleanup path criteria, project-scoped remotes): event subscriptions (`/event/api/v1`), package cleanup policies
(`/artifactory/api/cleanup`) and projects (`/access/api/v1/projects`). Each section records
the exact names, shapes and status codes the `jfrog/artifactory` and `jfrog/project`
providers depend on.

Project lifecycle and effective authorization, repository attachment and standard
sharing, quota accounting, typed service events and durable consumers, webhook
subscription administration and package cleanup execution/reports are implemented.
The project workflows use the durable authority foundations from #1730/#1731 rather
than treating repository `projectKey` persistence as sufficient. Webhook outbound
delivery, subscription test execution and troubleshooting are implemented in P19a.
Single push and pull replication is also implemented. P11 passed its exact
merged-main qualification (#1765) on 2026-11-23, recorded in the
[build status](../implementation/plan.md#build-status); the P19a capabilities above
have [their own record](../implementation/p19a-qualification.md).

Research baseline: **2026-10-12**. Sources: the per-endpoint pages under
https://docs.jfrog.com/integrations/reference/jfrog-platform-webhooks-api/llms.txt,
https://docs.jfrog.com/administration/reference/storage-and-archive/llms.txt and
https://docs.jfrog.com/projects/reference/llms.txt, plus the provider sources. Items marked
*(unverified)* lack a primary source.

## Webhooks (`/event/api/v1`)

**Current phase ownership:** P11 implements subscription CRUD, validation and secret
management, with the 24 required Terraform resources. P19a implements
serialization, signing, handler delivery, test and troubleshooting from the documentation
and the 7.161.26 source ([0011](decisions/0011-webhooks.md)).

Auth: platform admin, project admin (limited to the domains `artifact`, `artifact_property`,
`docker`, `build`), the Manage Webhooks role (7.137+), or a token scoped
`system:webhooks@<project_key>/<jfrog_url>:r|w|d|x` (7.135+).

The qualified URL names the configured JFrog platform, not the webhook receiver or
an incoming Host header. The implementation compares it exactly and retains any
token project boundary and stored project lifetime. Unqualified `system:webhooks`
uses the existing service-wide system-capability grammar as a local interpretation;
this is not a captured vendor authorization result. Project administrators' current
role selection stays limited to their own four documented domains; content Read and
repository management are not webhook administration privileges.

CRUD validates Go-template syntax and the documented `json` and `yaml` functions
without rendering templates, resolving hosts or sending requests. Each
URL/header/payload template is limited to 64 KiB as a local parser bound. Delivery
validates the rendered URL separately: it must be absolute `http` or `https`, and its
address must not be loopback, private or link-local unless
`webhooks.allow_private_targets` is set.


| Method | Path | Status | Notes |
|---|---|---|---|
| GET | `/event/api/v1/subscriptions` | 200 | array of subscriptions, secrets redacted. From SaaS 7.172.1 ([release notes](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71721-saas)) both GET endpoints return an empty `secret` and a boolean `secret_configured`; not yet in self-managed 7.161.32 |
| POST | `/event/api/v1/subscriptions` | **201** | |
| GET | `/event/api/v1/subscriptions/{key}` | 200 | |
| PUT | `/event/api/v1/subscriptions/{key}` | **204** | `project_key` is immutable; custom-webhook secrets: omit keeps, a value rotates, `""` wipes, an absent name removes |
| DELETE | `/event/api/v1/subscriptions/{key}` | 204 | the [reference page](https://docs.jfrog.com/integrations/reference/deletewebhooksubscription) documents 204, 401, 403 and 404 |
| PUT | `/event/api/v1/subscriptions/{key}/secrets/{name}` | 204 **[I]** | `text/plain` body replaces one named custom-webhook secret ([custom webhooks](https://docs.jfrog.com/integrations/docs/custom-webhooks.md)); 404 for an unknown subscription or secret name, 400 for a predefined handler |
| POST | `/event/api/v1/subscriptions/test` | 200, 400 **[I]** | body is a create body; scope `:x`. One sample event, sent once, nothing stored: 200 when the receiver answered 2xx, 400 with `test delivery failed: <reason>` otherwise |
| GET | `/event/api/v1/troubleshooting?subscription&target&start&end&count` | 200 | newline-separated JSON records; `target` matches a URL substring; no `start` streams new records, `start` alone sends stored records and then streams, `start` with `end` or `count` ends; 400 for `end` or `count` without `start` **[I]**. Records are kept only with `webhooks.troubleshooting_enabled`, off by default as self-managed `event.webhooks.troubleshooting.enabled` is ([system YAML](https://docs.jfrog.com/installation/docs/artifactory-system-yaml.md)); off, every mode answers 200 with no record and ends **[I]** |

Subscription shape:

```json
{"key":"npm-deploys","description":"...","enabled":true,"project_key":"myproj","debug":false,
 "event_filter":{"domain":"artifact","event_types":["deployed","deleted"],
   "criteria":{"anyLocal":true,"anyRemote":false,"anyFederated":false,
               "repoKeys":["npm-local"],"includePatterns":["**"],"excludePatterns":[]}},
 "handlers":[{"handler_type":"webhook","url":"https://ci.example.com/hook",
              "secret":"...","use_secret_for_signing":true,"proxy":"corp-proxy",
              "custom_http_headers":[{"name":"X-Env","value":"prod"}]}]}
```

`key` matches `^[A-Za-z][A-Za-z0-9_\-]+$` and is at most 500 characters. `handlers` has
exactly one element.

Handler types:

| `handler_type` | Fields |
|---|---|
| `webhook` | `url, proxy, secret, use_secret_for_signing, custom_http_headers[{name,value}]` |
| `custom-webhook` | `url, proxy, method (POST\|PUT\|GET\|PATCH\|DELETE), payload, http_headers[{name,value}], secrets[{name,value}]`; `payload` is a Go template with `{{.data.x}}`, `{{json .data}}`, `{{yaml .data}}`, `{{.secrets.name}}`, `{{.userContext.id}}`; the roots are `domain, event_type, data, subscription_key, jpd_origin, source, userContext, secrets`, and a missing key renders `<no value>` ([RTFACT-29750](https://jfrog.atlassian.net/browse/RTFACT-29750), [RTFACT-29754](https://jfrog.atlassian.net/browse/RTFACT-29754)) [J] |

Domains and event types. The Terraform provider validates names client-side with `OneOf`
and the server must echo them verbatim
(https://github.com/jfrog/terraform-provider-artifactory/blob/master/pkg/artifactory/resource/webhook/resource_artifactory_webhook.go,
https://docs.jfrog.com/integrations/docs/webhook-event-types):

| Domain | Event types | Criteria |
|---|---|---|
| `artifact` | `deployed`, `deleted`, `moved`, `copied`, `cached` | `anyLocal, anyRemote, anyFederated, repoKeys[], includePatterns[], excludePatterns[]` |
| `artifact_property` | `added`, `deleted` | as `artifact` |
| `docker` | `pushed`, `deleted`, `promoted` | as `artifact` |
| `build` | `uploaded`, `deleted`, `promoted` | `anyBuild, selectedBuilds[], includePatterns[], excludePatterns[]`; project-scoped from 7.122.2 |
| `user` | `locked` | none |
| `release_bundle` | `created`, `signed`, `deleted` | `anyReleaseBundle, registeredReleaseBundlesNames[]` |
| `distribution` | `distribute_started`, `distribute_completed`, `distribute_aborted`, `distribute_failed`, `delete_started`, `delete_completed`, `delete_failed` | as `release_bundle` |
| `artifactory_release_bundle`, `destination` | `received`, `delete_started`, `delete_completed`, `delete_failed` | as `release_bundle` (7.15.1+) |
| `release_bundle_v2` | `release_bundle_v2_started`, `release_bundle_v2_failed`, `release_bundle_v2_completed` | `anyReleaseBundle, selectedReleaseBundles` (map of the storing repository's key to bundle names, as the Terraform provider sends it), `includePatterns[], excludePatterns[]`; project from 7.125.3 |
| `release_bundle_v2_promotion` | `release_bundle_v2_promotion_started`, `release_bundle_v2_promotion_failed`, `release_bundle_v2_promotion_completed` | `selectedEnvironments[]` |
| `artifact_lifecycle` | `archive`, `restore` | as `artifact` |
| `xray_scan_status` | `done`, `failed`, `partial`, `not_supported` | Xray 3.150+; P26 producer, not emitted today |
| `app_trust` | the 24 documented gate, application, version and release names, for example `exit_gate_evaluation_validation_failed` | `projectKey, applicationKeys[], stages[]`; P25 producer, not emitted today |
| `curation` | block, waiver and policy events | none; P27 producer, not emitted today |

P11 service producers emit internal events; the delivery engine (#1767,
`internal/notifications/core/delivery`) serializes `artifact`, `artifact_property`,
`docker`, `build`, `user`, `release_bundle`, `distribution`, `artifactory_release_bundle`
and `destination` events in the documented envelope, with one fixture per domain in
`deliverytest`. WEB-02 serves the five protected subscription CRUD operations; #1768
serves test execution and troubleshooting. Release/Distribution producers belong to
P15: the releases module stages typed `release_bundle`, `distribution`, `artifactory_release_bundle` and
`destination` events (topics `<domain>.<event_type>` in `internal/releases/api/events.go`) in the transaction
of each write they describe, the source emitting the first, second and fourth and the edge the third **[I]**
([0023](decisions/0023-release-bundles-and-distribution.md#decision), "Events as built"; DIST-08). The archive and restore operations are P16's and their
`artifact_lifecycle` webhook producer is P28's; AppTrust belongs to P25, Xray to P26 and
Curation to P27. P24 added the producers of `release_bundle_v2` and `release_bundle_v2_promotion`
([47](47-release-lifecycle.md#webhooks), PRO-04). Additional
estate/pipeline integration events belong to P40 under the
[capability roadmap](../implementation/capability-roadmap.md).

Signing: the `X-JFrog-Event-Auth` request header carries the raw secret when
`use_secret_for_signing` is false ([predefined webhooks](https://docs.jfrog.com/integrations/docs/predefined-webhooks.md),
step 12; JFrog's own example receiver checks the header the same way) [D]. When it is true
the body is signed: the documented check is `echo -n '<payload>' | openssl sha256 -hmac
"<secret>"`, the lowercase hex HMAC-SHA256 of the exact body bytes [D]. No JFrog page names
the header the signature travels in; artifactweave sends it in `X-JFrog-Event-Auth`, where a
third-party receiver checks it **[I]** (see [12-open-questions.md](12-open-questions.md)).
From 7.161.15, artifact event payloads carry a `user_context` naming the user or token that
caused the event ([7.161.15 self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)).
The [event types](https://docs.jfrog.com/integrations/docs/webhook-event-types) page shows
the top-level `userContext` with `id`, `isToken` and `realm` [D]; a token caller's `id` is
`jfac@<service id>/users/<name>`, and an event no user caused names `_system_` or
`anonymous` with an empty realm, as Workers events do (7.161.26
`UnifiedEventContextProvider.getUserContext`) **[I]**.

## Package cleanup policies (`/artifactory/api/cleanup`, Artifactory ≥7.98.2)

Auth: Basic, API key or Bearer; platform admin, or project admin with `projectKey`.

| Method | Path | Status | Notes |
|---|---|---|---|
| GET | `/artifactory/api/cleanup/packages/policies[?projectKey=]` | 200 | |
| POST | `/artifactory/api/cleanup/packages/policies/{policyKey}` | **201** | `enabled` must be false (or absent) on create; sending true fails |
| GET | `/artifactory/api/cleanup/packages/policies/{policyKey}[?checkRepoAvailability=]` | 200 | |
| PUT | `/artifactory/api/cleanup/packages/policies/{policyKey}` | 200 | |
| DELETE | `/artifactory/api/cleanup/packages/policies/{policyKey}` | **200** | the provider requires 200 |
| POST | `/artifactory/api/cleanup/packages/policies/{policyKey}/enablement` | 200 | `{"enabled":true}`; the provider sends `enabled` with `omitempty` on create and calls this only when true; update is PUT then enablement |
| PUT | `/artifactory/api/cleanup/packages/policies/{policyKey}/run?dryRun=` | 202 | `{"triggerId":"..."}` |
| PUT | `/artifactory/api/cleanup/policies/runs/{runId}` | 202 | `{"action":"stop"}` |
| PUT | `/artifactory/api/cleanup/policies/runs/forceStopAll` | 200 | |
| PUT | `/artifactory/api/cleanup/policies/forceDisableAll[?projectKey]` | 200 | |
| GET | `/artifactory/api/cleanup/policies/view?itemTypes=package,build,releaseBundle&policyKey&projectKey` | 200 | |
| GET | `/artifactory/api/cleanup/policies/runs/view?itemTypes&from&to&policyKey&projectKey&page&pageSize&sortBy&sortOrder&status&excludeBlankExecutions&projectKeyList` | 200 | |
| GET | `/artifactory/api/cleanup/policies/runs/{policyKey}/{triggerId}` | 200 | |
| GET | `/artifactory/api/cleanup/policies/runs/downloadReport?policyKey&runId` | 200 | `application/octet-stream` CSV |
| GET | `/artifactory/api/cleanup/policies/runs/summaryReports?policyKey&triggerId` | 200 | |

The same shape exists for `/artifactory/api/cleanup/builds/policies` (7.125+, `itemType`
`build`) and `/artifactory/api/cleanup/bundles/policies` (7.104.2+, `itemType`
`releaseBundle`). Build and release-bundle cleanup remain P24 capabilities; their
routes retain 501 in P11. Archive/cold-storage policy execution remains P16.

Policy shape:

```json
{"key":"cleanup-old-npm","description":"at most 256 chars","cronExp":"0 0 2 ? * MON-SAT *",
 "projectKey":"myproj","itemType":"package","durationInMinutes":60,"enabled":false,"skipTrashcan":false,
 "searchCriteria":{"packageTypes":["npm","docker"],"repos":["**"],"excludedRepos":["npm-keep"],
   "includedPackages":["**"],"excludedPackages":["@acme/core"],
   "includeAllProjects":false,"includedProjects":["default","myproj"],
   "includeAllStages":true,"includedStages":[],
   "createdBeforeInDays":90,"lastDownloadedBeforeInDays":60,"keepLastNVersions":3,
   "includedProperties":{"cleanup":["true"]},"excludedProperties":{"pinned":["true"]},
   "includedPackageVersions":["1.*"],"excludedPackageVersions":["*.0"]}}
```

Required: `key`, `searchCriteria.packageTypes`, `searchCriteria.repos`,
`searchCriteria.includedPackages`. The `*InMonths` fields are pre-7.111 legacy. Package
types accepted by the provider: alpine, ansible, cargo, chef, cocoapods, composer, conan,
conda, debian, docker, gems, generic, go, gradle, helm, helmoci, huggingfaceml,
machinelearning, maven, npm, nuget, oci, puppet, pypi, sbt, swift, terraform,
terraformbackend, yum. `itemType` is `package | build | releaseBundle`.

Later additions in the release notes: version patterns (7.125.7, SaaS 7.127.0), lifecycle
stages and optional path patterns (SaaS 7.147.1, self-managed 7.161.15), and time, property
and version conditions combined in one policy (SaaS 7.161.5, self-managed 7.161.15)
([7.161.15 self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)).
The newer [Create a Cleanup Policy](https://docs.jfrog.com/administration/docs/create-cleanup-policy.md)
page dates path patterns to self-managed 7.146.7.

**Path patterns (#1770, checked 2026-12-17).** The wire names are
`searchCriteria.includedFolderPaths` and `searchCriteria.excludedFolderPaths`, each a set
of strings, in the shared `PackagePolicySearchCriteria`, the cleanup and retention
criteria DTOs and `PackageCleanupPolicyDtoMapper`, which trims each entry and drops nulls;
the run's frozen `CleanupRunConfig` records both [S]. The published create-policy reference
still lacks them, and the public route lives in the closed cleanup add-on, so that the
public route uses the UI route's names is **[I]**, strong ([RTFACT-31282](https://jfrog.atlassian.net/browse/RTFACT-31282), Done 2026-03-08 [J]).
The docs give the matching [D]: both lists are optional; a wildcard only at the start or
the end (`releases/*` starts with `releases/`, `*/production` ends with `/production`,
no wildcard is an exact match); no `**`, no wildcard in the middle, no regex; up to 10
entries each; the lists may not overlap; excluded paths protect their packages; and the
folder holding the file matches nothing alone, so a pattern needs a parent folder.
`GavcSearcher.addIncludedFolderPathsFilter` compares each pattern with `node_path`, the
folder holding the file from the repository root, `*` becoming SQL `%` [S, Maven].
artifactweave compares every pattern with the folder holding the version's lead file,
from the repository root; for formats other than Maven that basis is **[I]**. REST
enforces the documented limits with 400; the wording is **[I]**. The summary report and
CSV document no path fields and gain none.

**Default conditions [S][D].** When a package policy names no age, keep-count or
included-property condition, `PackageCleanupPolicySearchCriteriaDto` (and the smart
archive `PackageRetentionPolicySearchCriteriaDto`) sets `createdBeforeInDays` and
`lastDownloadedBeforeInDays` to 730 and `keepLastNVersions` to 0; the docs say "The
default is 2 years". artifactweave stores the same two ages. The source tests for null
only, while its helper is named `isAllNullOrZero`; artifactweave stores 0 as absent, so
an explicit 0 is defaulted too **[I]**.

Run status enum: `IN_PROGRESS`, `IN_PROGRESS_WITH_ERRORS`, `COMPLETED`,
`COMPLETED_WITH_ERRORS`, `STOPPED`, `STOPPING`, `FAILED`, `PENDING_WARM`, `PARTIAL_WARMED`,
`WARMED`.

`cronExp` uses Quartz syntax (six or seven fields with seconds, `?`, `L`, `W`, `#` and an
optional year); see [ADR 0010](decisions/0010-retention-trash-and-gc.md).
`keepLastNVersions`, `includedPackageVersions` and `excludedPackageVersions` are evaluated
over the package index ([ADR 0018](decisions/0018-package-index.md)) with the per-type
version comparator.

P11 selection now supplies bounded metadata snapshots with fresh project and
environment admission, a fixed policy/clock, lead-based age/properties and
current comparator protection. Remote and virtual repositories are excluded
from cleanup. Federated policy configuration remains accepted, and the
empty-members subset uses the same indexed selection as local content.
Selection requiring configured-member download evidence is owned by P13
([#1798](https://github.com/weaveplatform/artifactweave/issues/1798)). Index reads
remain generic. See [ADR 0010's candidate selection
contract](decisions/0010-retention-trash-and-gc.md) for snapshot revalidation,
format classifier semantics and existing index limits. Internal selection reasons do not
define the later vendor report fields or authorize deletion.

Cold-storage archive policies (`/artifactory/api/retention/archive/*`, Enterprise+) and
smart archiving (`/artifactory/api/archive/v2/*`, Cloud only, 7.111+) are served
([0024](decisions/0024-cold-storage-tier.md)). Release
bundle v1 retention (`/artifactory/api/v1/bundle/retention/*`, Distribution) serves its
eight operations from P15 (RET-01): configuration, enablement, keep marks, the report,
deletion, the audit and the scheduled run, in the releases module
([0023](decisions/0023-release-bundles-and-distribution.md#decision), "Retention v1 as
served").

## Projects (`/access/api/v1/projects`)

Auth: Bearer; platform admin unless noted. Source:
https://docs.jfrog.com/projects/reference/llms.txt and
https://docs.jfrog.com/projects/docs/create-a-project.

| Method | Path | Status | Notes |
|---|---|---|---|
| GET | `/access/api/v1/projects` | 200 | platform admin sees all; project admins see their own (7.117.5+) |
| POST | `/access/api/v1/projects` | **201** | 409 on conflict |
| GET | `/access/api/v1/projects/{projectKey}` | 200 | platform or project admin |
| PUT | `/access/api/v1/projects/{projectKey}` | 200 | `project_key` is immutable and absent from the body |
| DELETE | `/access/api/v1/projects/{projectKey}` | 204 | 400 while a repository belongs to the project, its own `<project_key>-build-info` and `<project_key>-release-bundles-v2` aside (captured on JFrog 7.184.0, [0013](decisions/0013-projects-and-environments.md)) |
| GET | `/access/api/v2/projects?role_name=&limit&descending_order&cursor` | 200 | projects for a global role: `{"projects":[{name,projectKey}],"cursor":"..."}` |
| GET | `/access/api/v1/projects/{k}/users` | 200 | or scope `project:<k>/members/users:r`; `{"members":[{name,roles[]}]}` |
| GET / PUT / DELETE | `/access/api/v1/projects/{k}/users/{user}` | 200 / 204 | PUT `{"roles":[...]}` |
| GET | `/access/api/v1/projects/{k}/groups` | 200 | scope `project:<k>/members/groups:r` |
| GET / PUT / DELETE | `/access/api/v1/projects/{k}/groups/{group}` | 200 / 204 | PUT `{"roles":[...]}` |
| GET / POST | `/access/api/v1/projects/{k}/roles` | 200 / 201 | scope `project:<k>/roles:r`; POST `{name,type,description,environments[],actions[]}` |
| GET / PUT / DELETE | `/access/api/v1/projects/{k}/roles/{role}` | 200 / 204 | PUT requires `type: "CUSTOM"` |
| PUT | `/access/api/v1/projects/_/attach/repositories/{repo}/{targetProjectKey}?force=` | **204** | the `project_repository` resource then polls `GET /artifactory/api/repositories/{repo}` until `projectKey` equals the project, so the attach must be reflected in repository configuration synchronously; with `force` the repository keeps its global environments and loses the old project's own (captured on JFrog 7.184.0) |
| DELETE | `/access/api/v1/projects/_/attach/repositories/{repo}` | 204 | unassign |
| GET | `/access/api/v1/projects/_/repositories/{repo}` | 200 | `{resource_name, assigned_to, environments[], shared_with_projects[], shared_with_all_projects, shared_read_only, share_permissions}`; `share_permissions` (7.174.0) is the effective mode, `shared_read_only` is deprecated and true only for `READ_ONLY` |
| PUT / DELETE | `/access/api/v1/projects/_/share/repositories/{repo}?mode=&readOnly=` | 204 | share or unshare with all projects; a missing repository is 400, and a repository already shared with all projects cannot switch to or from `READ_ONLY` (400) |
| PUT / DELETE | `/access/api/v1/projects/_/share/repositories/{repo}/{targetProjectKey}?mode=&readOnly=` | 204 | share with one project (7.90.1+); a repeated target is 409 and a repository shared with all projects is 400 |

`mode` (7.174.0) is `READ_WRITE`, `READ_ONLY`, `READ_ONLY_PROXIED` or `READ_WRITE_PROXIED`,
case-insensitive, and wins over `readOnly`; a direct mode with a `readOnly` that disagrees is
400. The proxied modes grant no direct permission: members of the receiving project read the
repository through a project-scoped remote of their project (#487). A share in another mode
than the repository's existing shares is 400 [I]
([share with target project](https://docs.jfrog.com/projects/reference/sharerepositorywithtargetproject.md),
[share with all projects](https://docs.jfrog.com/projects/reference/sharerepositorywithallprojects.md)).
| POST / GET | `/access/api/v1/projects/{k}/environments` | 201 / 200 | rename and delete as for global environments |

Project shape (create):

```json
{"project_key":"myproj","display_name":"My Project","description":"...",
 "storage_quota_bytes":10737418240,"soft_limit":false,"storage_quota_email_notification":true,
 "admin_privileges":{"manage_members":true,"manage_resources":true,"index_resources":true,
   "manage_remote_repository":true,"create_remote_repository":true,"delete_remote_repository":true,
   "create_local_repository":true,"delete_local_repository":true,
   "create_virtual_repository":true,"delete_virtual_repository":true}}
```

The `jfrog/project` provider sends only `manage_members`, `manage_resources`,
`manage_remote_repository` and `index_resources` plus `soft_limit` and
`storage_quota_email_notification`; artifactweave accepts and returns all of them. The
granular repository privileges exist from 7.146; when any is set, the legacy
`manage_resources` and `manage_remote_repository` mappings are ignored.

Semantics:

- `project_key` matches `^[a-z][a-z0-9-]{1,31}$` (2 to 32 characters, lower-case
  alphanumeric and hyphen, starting with a letter) and is immutable.
- Repositories created inside a project carry the `<project_key>-` prefix on their key
  (the docs example is `us-dev-docker_remote`), and the project's build-info repository is
  `<project_key>-build-info`.
- A repository created through the Artifactory API with `projectKey` must also set
  `environments`; each repository belongs to exactly one environment, `DEV` by default.
- Storage quota: warning at 75 percent, block at 100 percent on self-hosted; Terraform
  exposes `max_storage_in_gibibytes` (-1 unlimited), `block_deployments_on_limit`,
  `email_notification`.
- Predefined roles: Project Admin, Developer, Contributor, Viewer, Release Manager, Security
  Manager, Application Admin. The reference pages do not enumerate them; the names come
  from the UI docs and the provider examples *(unverified as an exhaustive list)*.

Role action vocabularies (from the provider validators):

- Global roles (25): `READ_REPOSITORY`, `ANNOTATE_REPOSITORY`, `DEPLOY_CACHE_REPOSITORY`,
  `DELETE_OVERWRITE_REPOSITORY`, `MANAGE_XRAY_MD_REPOSITORY`, `READ_RELEASE_BUNDLE`,
  `ANNOTATE_RELEASE_BUNDLE`, `CREATE_RELEASE_BUNDLE`, `DISTRIBUTE_RELEASE_BUNDLE`,
  `DELETE_RELEASE_BUNDLE`, `MANAGE_XRAY_MD_RELEASE_BUNDLE`, `READ_BUILD`, `ANNOTATE_BUILD`,
  `DEPLOY_BUILD`, `DELETE_BUILD`, `MANAGE_XRAY_MD_BUILD`, `READ_SOURCES_PIPELINE`,
  `TRIGGER_PIPELINE`, `READ_INTEGRATIONS_PIPELINE`, `READ_POOLS_PIPELINE`,
  `REPORTS_SECURITY`, `WATCHES_SECURITY`, `POLICIES_SECURITY`, `RULES_SECURITY`,
  `READ_POLICIES_SECURITY`.
- Project roles (32): the 25 above without `READ_POLICIES_SECURITY`, plus
  `MANAGE_INTEGRATIONS_PIPELINE`, `MANAGE_SOURCES_PIPELINE`, `MANAGE_POOLS_PIPELINE`,
  `TRIGGER_SECURITY`, `ISSUES_SECURITY`, `LICENCES_SECURITY`, `MANAGE_MEMBERS`,
  `MANAGE_RESOURCES`.
- `type` is `PREDEFINED | CUSTOM | CUSTOM_GLOBAL`; global roles are created with
  `CUSTOM_GLOBAL` and the create response is `{code,message}`.

### Current project authorization in artifactweave

[PRJ-02](https://github.com/weaveplatform/artifactweave/issues/1745) resolves current
direct-user, selected-group and explicitly delegated named roles through `access/api`.
Artifact/build actions are limited to canonical repository ownership and matching
environments, then intersected with native resource scopes and any token project.
An empty repository environment uses DEV; an empty role environment grants nothing.
The latter is a local fail-closed choice, not a claimed vendor observation.

Repository administration uses the normalized granular local/remote/virtual
create/delete flags. Explicit false values override the legacy aggregate flag.
Project/member management and webhook capabilities remain separate from content
Read; a `project:…/roles:r` scope reads definitions without granting content access.
Role-token minting validates live delegation and definitions. Private stored project
lifetime bindings prevent deletion/recreation of a key from reviving old tokens;
the access-token wire format is unchanged.

Publication owners take the shared authority guard before identity, source, work
or item locks, refresh credentials and policy, then retain that guard through the
metadata commit. Client and upstream streams are staged first. Batched trash and
repository deletion retain their native partial-progress boundaries and recheck
authority for each independent commit. The implemented attachment/sharing, quota
and cleanup owners consume this current authority. Project-aware source
sharing is P19a's (#487).

Primary URLs: https://docs.jfrog.com/integrations/reference/jfrog-platform-webhooks-api/llms.txt,
https://docs.jfrog.com/integrations/docs/webhook-event-types,
https://docs.jfrog.com/administration/reference/storage-and-archive/llms.txt,
https://docs.jfrog.com/projects/reference/llms.txt,
https://docs.jfrog.com/projects/docs/create-a-project,
https://github.com/jfrog/terraform-provider-artifactory/tree/master/pkg/artifactory/resource/webhook,
https://github.com/jfrog/terraform-provider-artifactory/blob/master/pkg/artifactory/resource/configuration/resource_artifactory_package_cleanup_policy.go,
https://github.com/jfrog/terraform-provider-project/tree/master/pkg/project/resource.
