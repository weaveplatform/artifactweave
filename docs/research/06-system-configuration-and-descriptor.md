# 06: System API and the configuration descriptor

Checked against: Artifactory 7.161.32; audited against KB, Jira and client sources on
2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)). **[KB]** marks
a JFrog KB article and **[J]** a JFrog Jira issue, as in the
[research README](README.md#target-version-and-sources).

The system endpoints every client touches (ping, version, health, telemetry), the inputs to
the version-string decision, and the Artifactory configuration descriptor in its YAML and
XML forms. The YAML descriptor is the configuration-as-code format artifactweave accepts on
`PATCH /api/system/configuration` and through `artifactweave config apply`
([ADR 0009](decisions/0009-configuration-as-code.md)).

Research baseline: **2026-10-12**. Sources: the per-endpoint pages under
https://docs.jfrog.com/administration/reference/jfrog-platform-artifactory-system-api/llms.txt
and https://docs.jfrog.com/administration/reference/jfrog-platform-rest-apis/llms.txt, the
installation docs on YAML configuration, the Terraform provider and JFrog CLI sources.
Items marked *(unverified)* have no primary-source confirmation. Other claims carry a label
where the source matters:

| Label | Means |
|---|---|
| **[D]** | documented at the cited JFrog page |
| **[S]** | seen in a JFrog client's source at the cited tag |
| **[J]** | JFrog's public Jira, under the [rules for Jira claims](README.md#target-version-and-sources) |
| **[I]** | inferred; no source states it |

## System endpoints

The status column is the Artifactory compatibility contract. Notes identify current
artifactweave gaps and their owners in the
[capability roadmap](../implementation/capability-roadmap.md); a generated route or
schema does not establish the successful behavior. Hosted or commercial APIs remain planned integrations, subject to observed
contracts and provider access.

| Method | Path | Auth | Status | Notes |
|---|---|---|---|---|
| GET | `/artifactory/api/system/ping` | anonymous | 200 / 500 | `text/plain` body `OK`; 500 "Internal Server Error" when Artifactory is not working ([ping](https://docs.jfrog.com/administration/reference/artifactoryping.md)). 7.161.26 checks storage and Access **[S]**. Artifactweave answers 500 with `The server is shutting down` while stopping **[I]** |
| GET | `/artifactory/api/v1/system/readiness` | anonymous | 200 / 500 | `{"code":"OK"}`; 500 "with reason if not working properly" ([readiness](https://docs.jfrog.com/administration/reference/getreadinessprobe.md)). The failure body is **[I]**: no page shows one. While stopping, Artifactweave answers 500 with `The server is shutting down` **[I]** |
| GET | `/artifactory/api/v1/system/liveness` | anonymous | 200 / 500 | `{"code":"OK"}`; 500 as for readiness ([liveness](https://docs.jfrog.com/administration/reference/getlivenessprobe.md)). 7.161.26 can fail after sustained unavailability **[S]**. Artifactweave stays at 200 while stopping **[I]** |
| GET | `/artifactory/api/system/version` | any user; anonymous only while anonymous access is on | 200 / 401 | 401 without credentials while anonymous access is off (**[J]** [RTFACT-26414](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-26414), fixed in 7.35.1; the status and the anonymous-on case are **[I]**, see [research 01](01-jfrog-api-landscape.md#authentication-schemes)). `{"version":"...","revision":"...","addons":[]}`; also served as `application/vnd.org.jfrog.artifactory.system.Version+json`. The 7.x reference has no `license` field; the 6.20 source (`VersionResource.java`) adds the licence key hash there when a licence is installed, **[I]** for 7.x; no client parses it |
| GET | `/artifactory/api/system` | admin | 200 | `text/plain` system info; currently 501, P38 |
| POST | `/artifactory/api/system/verifyconnection` | admin | 200 | `{endpoint,username,password}`; currently 501, P38 |
| GET | `/artifactory/api/system/license` | admin | 200 | `{"type":"...","validThrough":"...","licensedTo":"..."}`; read only by `platform_license`. Current shim reports `type`/`licensedTo` `artifactweave`, `validThrough` `never`; it asserts no JFrog entitlement |
| POST | `/artifactory/api/system/license` | admin | 200 | `{"licenseKey":"..."}`; currently 501. P40 owns external entitlement integration, not simulated licence installation |
| GET / POST / DELETE | `/artifactory/api/system/licenses[?licenseHash=a,b]` | admin or `system:info/licenses:r` | 200 | HA list `[{type,validThrough,licensedTo,licenseHash,nodeId,nodeUrl,expired}]`. JFrog documents an array body for `POST`, but `platform_license` installs by posting one `{"licenseKey":"..."}` object here and then reads `/license` back ([`resource_license.go`](https://github.com/jfrog/terraform-provider-platform/blob/1dd3a35/pkg/platform/resource_license.go)) |
| GET | `/artifactory/api/system/service_id` | anyone, also while anonymous access is off (captured on 7.184.0) | 200 | `text/plain` `jfrt@<uuid>`, the instance id, with no trailing newline; see below |
| GET | `/artifactory/api/storageinfo` | admin or `system:info/storage:r` | 200 | shape in [02-artifactory-core-api-inventory.md](02-artifactory-core-api-inventory.md) |
| POST | `/artifactory/api/storageinfo/calculate` | admin | 202 | |
| POST | `/artifactory/api/system/storage/gc` | admin | 200 | |
| GET | `/artifactory/api/tasks` | admin | 200 | background tasks; currently 501, P38 |
| GET | `/artifactory/api/v1/metrics` | admin or `system:metrics:r` | 200 | Metrics text; self-managed only in Artifactory; implemented in P18; P38 operational extensions. [7.x metrics contract](41-open-metrics-7x.md) |
| GET | `/artifactory/api/v1/metrics/application` | admin | 200 | Cloud only in Artifactory; currently 501, P38; to observe on #216 |
| GET | `/artifactory/api/system/configuration` | admin | 200 | `application/xml`, current delivered descriptor sections (P12 CFG-01) |
| POST | `/artifactory/api/system/configuration` | admin | 200 | full XML replace; currently 501, P36 |
| PATCH | `/artifactory/api/system/configuration` | admin | 200 | `application/yaml`, partial; `null` deletes an element; an empty document deletes every repository |
| PUT | `/artifactory/api/system/configuration/baseUrl` | admin | 200 | `text/plain` URL, stored as the descriptor's `urlBase`; blank clears it. Answers `URL base has been successfully updated to "<url>".` (P12 CFG-02) |
| GET / POST | `/artifactory/api/system/configuration/webServer` | GET: any signed-in user; POST: admin | 200 | reverse proxy settings, shape below. "Non-admin users will get the proxy method and ports and the list of repositories based on their user permissions" ([Get Reverse Proxy Configuration](https://docs.jfrog.com/administration/reference/getreverseproxyconfiguration.md)); the schema has no field for the list, so its name is **[I]** |
| GET | `/artifactory/api/system/configuration/reverseProxy/nginx` | admin | 200 | `text/plain` snippet rendered from the stored NGINX settings; 400 when none are stored or the type is not NGINX (P12 CFG-02) |
| POST / DELETE / GET | `/artifactory/api/system/debug/loggers[/{class}]` | admin | 200 | `{"classes":{"<logger>":"debug"},"timer":<int>}`, 1–100 loggers; implemented P12 process-local controls; P38 owns operational extensions |
| GET | `/artifactory/api/system/locks[?category=]`, `/locks/local` | admin | 200 | PostgreSQL advisory locks; currently 501, P38 with P35 HA state |
| POST | `/artifactory/api/system/migration/sha2/start`, `/stop` | admin | 200 | currently 501, P36 |
| POST | `/artifactory/api/metadata_server/reindex?async&delete_first` | admin | 200 | `{"paths":[]}`; currently 501, P38. Implemented package-format reindex routes are separate |
| GET / PUT | `/artifactory/api/curation/interfaceSettings` | admin | 200 | Curation add-on; currently 501, P27 |
| POST | `/artifactory/api/system/support/bundle` (+ list, get, delete) | admin | 200 | currently 501, P38; to observe on #216 |
| GET | `/access/api/v1/system/ping` | anonymous | 200 | `OK`; a failure status and body are **[I]**. Artifactweave answers 500 with `The server is shutting down` while stopping **[I]** |
| GET | `/access/api/v1/system/readiness`, `/access/api/v1/system/liveness` | anonymous | 200 | polled through the public URL by JFrog's tools: the secret rotator fails a rotation unless readiness answers 200 ([jfrog-secret-rotator-lambda `lambda_function.py`](https://github.com/jfrog/jfrog-secret-rotator-lambda/blob/main/secret-rotator/lambda_function.py), lines 159-165), and the Artifactory chart probes it ([jfrog/charts `stable/artifactory/values.yaml`](https://github.com/jfrog/charts/blob/master/stable/artifactory/values.yaml)). No page documents them; the bodies are **[I]**. While stopping, Artifactweave answers readiness 500 with `The server is shutting down` and liveness 200 **[I]** |
| GET | `/access/api/v1/system/version` | anonymous | 200 | `{"name":"<version>","version":"<version>"}`; the `jfrog/platform` provider parses `name` as the Access version |
| GET | `/router/api/v1/system/health` | anonymous | 200 / 503 | `{"router":{"node_id","state","message"},"services":[{"service_id":"jfrt@...","node_id","state","message"}]}`; 503 when a service is unhealthy, with a state such as `UNHEALTHY` or `UNHEALTHY_PEER` and the failure in `message`. The reference page `https://docs.jfrog.com/administration/reference/routerhealthcheck` now answers 404 and `https://jfrog.com/help/r/jfrog-rest-apis/health-check` redirects to Mission Control's `mcsystemping`; the fields and the 503 come from the search-indexed copy of the removed page, which "returns health state and general information regarding the router and locally registered services". A **[KB]** [article](https://jfrog.com/help/r/artifactory-how-to-use-artifactory-health-check/sample-response-for-health-check-on-artifactory-ha) shows ids such as `jfrt@01d8m3sm6q0rj21rqj47331ayc` and `jfac@01cbdrkbfvv5t20g5ke9rk0339`, read from the router's `topology/health`. Which entry carries which unhealthy state, and the exact messages, are **[I]**. JFrog's clients read only the status (jfrog/charts `migrationStatus.sh`, the Ansible roles) |
| GET | `/router/api/v1/system/readiness`, `/router/api/v1/system/liveness` | anonymous | 200 | polled through the public URL: Wingman "polls `<jfrogUrl>/router/api/v1/system/readiness` before startup" (jfrog/charts `stable/wingman/CHANGELOG.md`). No page documents them; the bodies are **[I]**. While stopping, Artifactweave answers readiness 500 with `The server is shutting down` and liveness 200 **[I]** |
| GET | `/router/api/v1/system/ping` | anonymous | 200 | only in the third-party mirror; no 7.x page documents it: **[I]**, unconfirmed for 7.x |
| POST | `/artifactory/api/system/usage` | any **[I]** | 200 / 202 | undocumented usage ping sent by the Terraform providers at configure time and by `jf` on servers ≥6.9.0; accepted and ignored up to 1 MiB, 413 above it ([0016](decisions/0016-observability-and-health.md#decision)). The open [RTFACT-22629](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-22629) lists it as "Auth required" |
| POST | `/jfconnect/api/v1/backoffice/metrics/log` | any | 200 / 201 | sent by every `jf` command when the server reports ≥7.102; failures are only debug-logged; accepted and ignored up to 1 MiB, 413 above it |
| GET / POST | `/artifactory/api/import/system` | admin | 200 | `{importPath,includeMetadata,verbose,failOnError,failIfEmpty}`; currently 501, P36 |
| POST | `/artifactory/api/import/repositories?path&repo&metadata&verbose` | admin | 200 | currently 501, P36 |
| GET / POST | `/artifactory/api/export/system` | admin | 200 | `{exportPath,includeMetadata,createArchive,bypassFiltering,verbose,failOnError,failIfEmpty,m2,incremental,excludeContent}`; currently 501, P36 |
| POST | `/artifactory/api/artifactexport/repository` | admin | 200 | `{action:"repository",path,repository,excludeMetadata,m2,verbose}`; currently 501, P36 |

How artifactweave answers the probes ([decision 0016](decisions/0016-observability-and-health.md#decision)):
each service's probes check what that service needs. Artifactory's ping and readiness, and
the router's readiness, check the database and the binary store; Access's ping and
readiness check the database. A probe reads the instance identity and asks the binary store
for one blob, each within 5 seconds, and a failure answers 500 with a reason that names the
part that failed and nothing else. The liveness probes check no store. Router health names
the services `jfrt@<uuid>` and `jfac@<uuid>` by the stored instance id, gives every entry
the host name as its `node_id`, marks a failing service `UNHEALTHY` with the reason as its
message and the router `UNHEALTHY_PEER`, and then answers 503. `GET .../webServer` gives a
signed-in user who is not an administrator `dockerReverseProxyMethod` and the port fields,
and nothing else. `POST .../webServer` stores the settings (see "Base URL and reverse
proxy" below). HA licence
list/install/delete routes are also `501`; their external entitlement contract belongs
to P40. The single licence GET shim does not implement them.

`service_id` returns the instance id, `jfrt@<uuid>`, as `text/plain`
([Get Service ID](https://docs.jfrog.com/administration/reference/getserviceid-1.md),
example `jfrt@ee27b1d1-534d-4723-80b5-5bd893d19c43`). The page says "Security: Requires an
admin user", but JFrog 7.184.0 answers an administrator, a user and a caller without
credentials alike, with anonymous access off too (captured), and so does artifactweave. Two
`jf` commands read it:
- `jf rt atc --grant-admin` (`jf rt access-token-create`) asks the legacy token API for the
  scope `<service id>:admin`, appending `:admin` to the body as read
  ([`createaccesstoken.go`](https://github.com/jfrog/jfrog-cli-artifactory/blob/4a0f3827cfa0a92d7c74c315335b3c8800044b25/artifactory/commands/generic/createaccesstoken.go),
  lines 112-131; [`system.go`](https://github.com/jfrog/jfrog-client-go/blob/3b4b900/artifactory/services/system.go),
  `GetServiceId`), so the body carries no trailing newline.
- `jf rt transfer-files` reads the source instance's
  ([`transfer.go`](https://github.com/jfrog/jfrog-cli-core/blob/25dbeb0335c03f14a284b1a34c654a9ceadf85b5/artifactory/commands/transferfiles/transfer.go),
  line 372).

The top-level `jf atc --grant-admin` does not call it: it asks Access for
`applied-permissions/admin` directly
([`accesstokencreate.go`](https://github.com/jfrog/jfrog-cli-core/blob/25dbeb0335c03f14a284b1a34c654a9ceadf85b5/general/token/accesstokencreate.go),
lines 146-147). artifactweave serves the stored instance id, the one its token issuer
`jfac@<uuid>` is derived from ([decision 0005](decisions/0005-authentication-and-tokens.md)),
so the scope the CLI builds names this instance. Anonymous callers get 401 and other users
403, as for the licence; that anonymous gets 401 while anonymous access is on is **[I]**.

Temporary logger administration (P12, [#1827](https://github.com/weaveplatform/artifactweave/issues/1827))
uses the primary [Set](https://docs.jfrog.com/administration/reference/setloggerdebuglevels),
[Delete](https://docs.jfrog.com/administration/reference/deleteloggerdebuglevels) and
[Get](https://docs.jfrog.com/administration/reference/getloggerdebuglevel) contracts,
rechecked 2026-11-22. Set requires 1–100 classes and resets previous settings after
its timer; changing an active session requires DELETE first. Unknown classes are
accepted without creating a logger, and GET falls back to the root level.
The primary pages do not show exact success-message bodies or the active-POST
refusal status: retaining JSON confirmation strings and 400 for a conflicting POST
are explicit local engineering choices in the existing served spec. The primary
400 description says a timer below zero is invalid; the existing positive-timer
contract is retained to keep every accepted session bounded. Durations that would
overflow Go's timer (more than 9,223,372,036 seconds) are rejected before publication.

artifactweave names its actual structured log producers `artifactweave` (root),
`artifactweave.http` (access and panic records), `artifactweave.access`,
`artifactweave.artifacts`, `artifactweave.configuration` and `artifactweave.work`.
These are local component names, not captured JFrog Java classes. A registered
child inherits a root override unless a more specific registered name is listed;
unknown override keys do not change existing loggers. `trace`/`debug` map to slog
Debug, `fatal`/`error` to Error, with `info` and `warn` unchanged, as the pre-existing
schema states. GET reports that effective slog level as a lowercase JSON string.

Configuration core validates the whole request and owns one session/timer; the
platform logging mechanism changes real handler decisions while retaining the
original structured sink, attributes, groups and redaction. A failed guarded
current-credential/current-admin check or failed authority transaction changes no
runtime setting. DELETE, expiry and module/runtime Close discard the temporary
override and restore the original handler's current baseline, including baseline
changes made during the session. Cancelled old callbacks cannot clear replacement
sessions; Close joins callbacks already running. Overrides are never configuration
documents, are not exported, and do not survive restart. This P12 implementation is
process-local; vendor HA propagation remains P35, while P38 owns live log streaming,
downloads, support bundles and operational collection.

All three logger module API operations require a standalone context. A context
carrying an enclosing transaction on the configuration metadata store is rejected
before entering the logger lock or changing a decision/timer. In particular, a
transaction-scoped Level must not wait behind a mutation whose authority check
needs that same store/administration guard. Volatile changes also cannot
acknowledge the outer transaction's future outcome. Each accepted call finishes
its own current-authority transaction before reading or publishing. Descriptor
transaction composition is unchanged.

A standalone `app.NewRouter` binds an internally owned logger API only when its
caller supplies `OnClose` and runs those registered callbacks after draining the
handler. Without a registrar it creates no internal logger control or session
service; ordinary records can still use an externally supplied control. The
unbound logger endpoints return 501. An injected Loggers API, including a partial configuration API, retains its
external owner. Production passes the runtime-owned API and control; runtime
shutdown performs that module's cleanup. Registered cleanup is safe to repeat.

Reverse proxy (`webServer`) shape:

```json
{"key":"nginx","webServerType":"NGINX","artifactoryAppContext":"artifactory","publicAppContext":"artifactory",
 "serverName":"artifactory.example.com","serverNameExpression":"*.example.com","artifactoryServerName":"localhost",
 "artifactoryPort":8081,"sslCertificate":"","sslKey":"","dockerReverseProxyMethod":"REPOPATHPREFIX",
 "useHttps":true,"useHttp":true,"sslPort":443,"httpsPort":443,"httpPort":80}
```

`webServerType` is `NGINX | APACHE | DIRECT`: the `platform_reverse_proxy` resource
(v2.2.11) sends its `server_provider`, one of those three, as `webServerType`, with
`key` its lower-cased value. `dockerReverseProxyMethod` is
`SUBDOMAIN | REPOPATHPREFIX | PORTPERREPO`, which is also the resource's validator; it
never sends `DIRECT` there. An earlier revision of this page and of research 08 put
`DIRECT` in the method enum. The resource reads and writes `httpsPort` where the docs say
`sslPort`, and never sends `serverNameExpression` or `artifactoryPort`, so both port keys
are emitted and the two unsent fields are optional.

### Base URL and reverse proxy

P12 CFG-02 ([#1826](https://github.com/weaveplatform/artifactweave/issues/1826)) stores
both through the descriptor service, so `PUT baseUrl`, `POST webServer`, `PATCH` and
`config apply` share one whole-patch validation and one transaction, after current
administrator authority is rechecked under the configuration guard.

- `urlBase` is a top-level YAML scalar ([D] General settings in the
  [YAML configuration page](https://docs.jfrog.com/installation/docs/artifactory-yaml-configuration.md)).
  `PATCH`, `PUT baseUrl`, `config apply` and the bootstrap descriptor accept an absolute
  `http` or `https` URL, or blank or null to
  clear it, as 6.20's `ConfigResource.setUrlBase` does ("we allow removing custom
  urlBase") [I: 6.20 fallback]. User information, a query or a fragment is refused,
  because no link built on the base could carry it **[I]**, and so is a host that a
  configured CDN domain is, or sits under, the rule `base_url` already follows
  ([research 19](19-cdn-and-download-redirect.md)) **[I]**; each of the four is bound
  with the installation's CDN hosts, so all four refuse it and write nothing
  ([#1902](https://github.com/weaveplatform/artifactweave/issues/1902)). Surrounding whitespace is
  trimmed. The CFG-01 export writes `<urlBase>` after `<propertySets>`.
- The effective configured base URL is the stored `urlBase`, else the installation's
  `base_url` ([decision 0002](decisions/0002-api-compatibility-fidelity.md)). Every link
  a request builds, the derived `webServer` answer and the Docker subdomain parent use it.
  A write through this process applies from the next request; a write by another process
  sharing the store (`config apply` against a live database) applies within 5 seconds
  **[I]**. Token scope service URLs keep `base_url`.
- `POST webServer` replaces the single reverse proxy whole, as
  `CentralConfigDescriptorImpl.updateReverseProxy` does [S 7.161.26]. Omitted fields take
  `ReverseProxyDescriptor`'s defaults (key `nginx`, `artifactoryPort` 8081, `useHttp`
  true, `useHttps` false, `sslPort` 443, `httpPort` 80) and `ReverseProxyMethod`'s
  default, `SUBDOMAIN`. It enforces the descriptor's annotations: `key`,
  `publicAppContext` and, for NGINX and APACHE, `serverName` and `artifactoryServerName`
  not blank; `webServerType` not null; ports positive. Local refusals, each **[I]**:
  `HAPROXY` (in 7.161.26's enum, but neither the docs, the resource nor
  `artifactory.xsd` names it); `PORTPERREPO` (no port per repository is offered,
  DV-009); `sslPort` and `httpsPort` that disagree; a port above 65535; NGINX or APACHE
  with no listener, with both listeners on one port, or with HTTPS but no certificate and
  key paths (the resource requires them too); and any value that would change the
  snippet's nginx syntax: host names must be DNS names or bracketed IPv6, contexts URL
  path segments, certificate paths absolute and free of spaces, quotes, `;`, braces, `$`,
  `#` and `\`.
- `GET webServer` returns stored settings with every field and both port keys, so the
  resource reads back what it sent without drift. A signed-in user who is not currently
  an administrator gets the method and ports only; certificate and key paths, host names
  and contexts stay administrator-only. Without stored settings it describes the server,
  as before. The XML export writes the stored proxy in `ReverseProxyType` order with the
  XSD's spellings (`nginx`, `subDomain`, `path`) and an empty `upStreamName`, which
  artifactweave does not store.
- The snippet follows the shape of the [Get Reverse Proxy Snippet](https://docs.jfrog.com/administration/reference/getreverseproxysnippet.md)
  example: certificate settings, one `server` block with the enabled listeners, the
  forwarded protocol, and one `location /` that proxies to
  `artifactoryServerName:artifactoryPort` and sets `X-JFrog-Override-Base-Url`. Because
  artifactweave serves every product from one listener, there is no separate router
  upstream **[I]**. Under `SUBDOMAIN` it matches `<repo>.<parent>`, the parent being
  `serverNameExpression` without `*.` or else `serverName`, and rewrites `/v1` and `/v2`
  to `/artifactory/api/docker/<repo>/`. Returning a snippet installs nothing, and the
  stored method does not change how artifactweave routes Docker requests, which
  `docker.subdomain_match` still decides.
- No YAML page documents a `reverseProxies` section, so `PATCH` still refuses one.

## Version-string inputs

What each client reads, from the provider and CLI sources
(https://github.com/jfrog/terraform-provider-artifactory/blob/master/pkg/artifactory/provider/framework.go,
https://github.com/jfrog/terraform-provider-shared/blob/main/util/util.go,
https://github.com/jfrog/terraform-provider-shared/blob/main/util/provider.go,
https://github.com/jfrog/jfrog-cli-core/blob/master/common/commands/command.go):

| Client | Calls at configure or start | Parses |
|---|---|---|
| `jfrog/artifactory` provider | `GET /artifactory/api/system/version`, then async `POST /artifactory/api/system/usage` | `version` only |
| `jfrog/platform` provider | the above plus `GET /access/api/v1/system/version` | `version`, and `name` from Access |
| `jfrog/project` provider | `GET /artifactory/api/system/version`, usage ping | `version` |
| `jf` CLI | no startup check; `GET /artifactory/api/system/version` for usage reporting and before uploads; `POST /artifactory/api/system/usage`; `POST /jfconnect/api/v1/backoffice/metrics/log` on ≥7.102 | `version` |

No provider calls `/api/system/license` at configure time. `CheckArtifactoryLicense` exists
in the shared library with no callers, and the `check_license` attribute was removed.

Per-resource gates that the version string unlocks:

| Version | Feature |
|---|---|
| 6.9.0 | CLI usage reporting |
| 7.53.1 | project environments on repositories |
| 7.72.0 | `platform_permission` |
| 7.82.2 | CLI multipart upload for files ≥200 MiB (probes `GET /api/v1/uploads/config`) |
| 7.84.3 | users through Access v2 |
| 7.90.10 | AWS IAM role mapping |
| 7.102 | CLI jfconnect metrics |
| 7.104.0 | Helm enforce layout |
| 7.107.1 | multiple `environments` per repository |
| 7.122.0 | remote Terraform fields |
| 7.128.0 | group roles |
| 7.146.0 | remote generic `customHttpHeaders` |
| Access 7.138 / 7.144 | newer OIDC fields |
| Access 7.155.0 | lifecycle stages |

Decision ([ADR 0001](decisions/0001-mirror-the-jfrog-api-surface.md)): report a configurable
version defaulting to 7.155.0 or newer on both endpoints, keep the real artifactweave
version in `revision`, and return an empty `addons` list. Readiness reports health, not a
build version. Multipart upload is implemented: `GET /api/v1/uploads/config` reports
support when its service is configured, with `{"supported":false}` only when it is
unavailable (`internal/artifacts/adapters/http/items.go`, `GetUploadsConfig`). The
earlier unconditional fallback is historical, not the current CLI path.

## The configuration descriptor

No JSON endpoints exist for mail, backups, garbage collection, property sets, repository
layouts or proxies. They are sections of the descriptor, edited either as a YAML patch
(`PATCH /api/system/configuration`, `Content-Type: application/yaml`) or as a full XML
replacement. Sources: https://docs.jfrog.com/installation/docs/artifactory-yaml-file-format.md,
https://docs.jfrog.com/installation/docs/delete-an-existing-element-in-artifactory-yaml.md,
https://docs.jfrog.com/installation/docs/artifactory-configuration-xsd.

### Semantics

- The format is `key: [entity]`; named entities are maps keyed by their name
  (`localRepositories.docker-local`).
- A patch creates what does not exist and updates what does; omitted keys are untouched.
- Deletion is `key: null` (or `~`). Inside a repository element, only string fields other
  than `type` may be set to `null`; other fields take a value of their own type
  ([D] https://docs.jfrog.com/installation/docs/delete-an-existing-element-in-artifactory-yaml.md).
- An empty document deletes every local, remote and virtual repository. artifactweave
  rejects an empty patch with 400 instead.
- `security.ldapSettings` (LDAP-01, [#1832](https://github.com/weaveplatform/artifactweave/issues/1832))
  writes through the access module's LDAP service, the one behind
  `/access/api/v1/ldap/settings` ([research 05](05-platform-identity-and-security-apis.md#ldap-connections)),
  so the descriptor and the Access API read back one connection. Each entry is a change
  field by field: an omitted field keeps its stored value (or its default on create), a
  `null` string clears it, an omitted `managerPassword` keeps the sealed one and a `null`
  or `''` one clears it, and an entry set to `null` deletes the connection. A `key` field,
  when present, must equal the entry key. A `null` flag or `search` block, an unknown
  field (including the Access API's snake_case names) and every connection the Access API
  would refuse answer 400 naming `security.ldapSettings.<key>` and the field, before anything
  in the document is written. **[I]** A whole-section `ldapSettings: null` is refused; the
  deprecated `artifactory_ldap_setting` resource deletes with it,
  and `artifactory_ldap_setting_v2` deletes through the Access API instead. Reapplying a
  document changes nothing and keeps each connection's revision. The first enabled
  connection turns internal password login off while that switch was never written, in
  the same transaction ([research 05](05-platform-identity-and-security-apis.md#internal-password-login)).
- `security.samlSettings` (SAML-01, [#2624](https://github.com/weaveplatform/artifactweave/issues/2624))
  is the one block 7.x's YAML carries (`enableIntegration, loginUrl, logoutUrl, certificate,
  serviceProviderName, noAutoUserCreation, allowUserToAccessProfile, useEncryptedAssertion,
  autoRedirect, syncGroups, groupAttribute, emailAttribute, nameIdAttribute,
  verifyAudienceRestriction`). It reads and writes the Access SAML setting named `Default`
  **[I]** (the name JFrog's SAML page gives the original setting; no 7.x source shows the
  migration), so the descriptor and `/access/api/v1/saml/Default`
  ([research 05](05-platform-identity-and-security-apis.md#saml-settings)) read back one
  setting. `noAutoUserCreation` is the inverse of Access's `auto_user_creation`. A new
  `Default` starts from the defaults and needs the five create fields; an existing one keeps
  what the block omits, and a `null` string clears it. An unknown field (including
  `ldapGroupSettings`, which the YAML page does not document), a `null` flag and a block set
  to `null` answer 400 naming `security.samlSettings` and the field, before anything is
  written; deleting the setting goes through `DELETE /access/api/v1/saml/Default`. The block
  plans and applies after `ldapGroupSettings`, so a setting may name a group setting the
  same patch creates. **Deliberate deviation:** JFrog documents that setting `nameIdAttribute`
  through the PATCH "has no effect: the request returns 200"; artifactweave applies it,
  because an accepted field that does nothing is the silent success rule 2 forbids. The XML
  export carries no `samlSettings`: 7.161.26's `SecurityType` has none. An applied enabled
  setting signs users in through native login (SAML-02, research 05 "SAML sign-in").
- `security.userLockPolicy` and `security.passwordSettings` (CFG-04,
  [#1828](https://github.com/weaveplatform/artifactweave/issues/1828)) write the state of
  `PUT /api/security/userLockPolicy`, `PUT /api/security/configuration/passwordExpirationPolicy`
  and the Access `password-encryption` setting through the access module, checked by the
  REST APIs' rules, so each surface reads back what the other wrote. An omitted field keeps
  its stored value; `loginAttempts: 0` is the default 5, below that, a `passwordMaxAge`
  below 1 or another `encryptionPolicy` answers 400 naming the field, and the whole document
  is refused. `encryptionPolicy` takes `REQUIRED`, `SUPPORTED` or `UNSUPPORTED` in any
  case. A `null` anywhere in the two blocks is refused **[I]**: no field there is a free
  string, and 7.x documents no `null` that resets a policy. Each block the document names
  is reported as updated or unchanged. `passwordSettings.resetPolicy`, which 7.161.26's
  XSD keeps, is not in the YAML page and answers 400 as an unknown field. Turning the lock
  policy off clears every lock, as the REST API does.
- `security.ldapGroupSettings` (LDAP-03,
  [#1834](https://github.com/weaveplatform/artifactweave/issues/1834)) writes the group
  settings the Access API serves at `/access/api/v1/ldap/groups`, through the access
  module, so each surface reads back what the other wrote. Entries are keyed by name with
  `LdapGroupSetting`'s fields `name, groupBaseDn, groupNameAttribute,
  groupMemberAttribute, subTree, filter, descriptionAttribute, strategy, enabledLdap,
  forceAttributeSearch`; a `name` other than the key answers 400. A new entry starts from
  `LdapGroupSetting`'s defaults and a stored one keeps what the document omits; an entry
  set to `null` deletes it, a `null` string field clears it, and a value the Access API
  would refuse answers 400 naming `security.ldapGroupSettings.<name>` and the field. Unlike
  `ldapSettings`, the whole section set to `null` deletes every group setting **[I]**: the
  pinned `artifactory_ldap_group_setting` deletes one setting by sending exactly that and
  then the settings it keeps, so refusing it would leave the resource unable to delete.
  The groups imported through a deleted setting stay. The XML export carries no
  `ldapGroupSettings` ([#1905](https://github.com/weaveplatform/artifactweave/issues/1905)):
  7.161.26's `SecurityType` has none, and its PATCH moves the section to Access
  (`LdapGroupSettingsMigrationHandler`), so the settings are read at
  `/access/api/v1/ldap/groups` (see "The security element" below).
- `crowdSettings` (CRWD-01, [#2626](https://github.com/weaveplatform/artifactweave/issues/2626))
  writes the Access Crowd settings, which sign Crowd users in once enabled (CRWD-02), and
  the XML export carries no `crowdSettings` **[I]** (read them at `GET /access/api/v1/crowd`).
  The keys are JFrog's YAML page's: `enableIntegration`, `serverUrl`, `applicationName`,
  `password`, `sessionValidationInterval`, `useDefaultProxy`, `noAutoUserCreation` (the inverse
  of `auto_user_creation`), `allowUserToAccessProfile`, `customCookieTokenKey`,
  `directAuthentication` and `overrideAllGroupsUponLogin`. An omitted key keeps the stored
  value; `password: null` keeps the stored password and any other `null` is refused **[I]**; the
  template's bare `enable` key is refused, because the page does not say what it means **[I]**
  ([research 05](05-platform-identity-and-security-apis.md#crowd-settings)).
- `security.httpSsoSettings` (HSSO-01, [#2627](https://github.com/weaveplatform/artifactweave/issues/2627))
  writes through the access module's HTTP SSO service, the one behind
  `/access/api/v1/httpsso` ([research 05](05-platform-identity-and-security-apis.md#http-sso-settings)),
  so both read back one document. The five fields are `httpSsoProxied`,
  `remoteUserRequestVariable`, `allowUserToAccessProfile`, `syncLdapGroups` and
  `noAutoUserCreation`, the inverse of Access's `auto_create_user`. An omitted field keeps
  its stored value (its default when nothing is stored); a `null` anywhere and an unknown
  field answer 400, and a refused name answers 400 naming
  `security.httpSsoSettings: remoteUserRequestVariable` before anything in the document is
  written. Enabling answers 400 naming `security.httpSsoSettings: httpSsoProxied` while
  `http_sso.trusted_proxies` is empty, and a committed change applies to the next request
  ([HTTP SSO login](05-platform-identity-and-security-apis.md#http-sso-login)). **[I]** The XML
  export carries no `httpSsoSettings`. **[I]** The trusted reverse proxies are the
  application setting `http_sso.trusted_proxies`, never a descriptor field.
- The other documented security fields answer 400 with their own reason, before anything
  is written: `anonAccessToBuildInfosDisabled` is deprecated since 6.6 and not applied
  (decision
  [0019](decisions/0019-human-authentication-tiers.md)). The internal password switch is
  in neither the YAML page nor the XSD, so it is not a descriptor field.
- `security.oauthSettings` (OAUTH-01) is applied through access's `OAuthSettings`, one
  provider document each, with the `secret` sealed, and read back at
  `GET /artifactory/api/oauth` (research 05, "OAuth SSO settings"). The fields are
  `enableIntegration`, `persistUsers`, `allowUserToAccessProfile` and
  `oauthProvidersSettings.<name>{enabled, providerType, id, secret, apiUrl, authUrl,
  tokenUrl, domain}`; the untagged `name`, `availabletypes` and `providers` that
  yaml.v3 writes are tolerated when equal to the key or empty. A present
  `oauthProvidersSettings` is the **whole provider set [I]**: providers it leaves out are
  deleted and `{}` deletes all, as `artifactory_oauth_settings`' delete body and its
  updates need, the same reasoning as `ldapGroupSettings: null`. Enabled providers sign
  in through native-login approval (OAUTH-02); the XML export has no `oauthSettings` element, as
  7.161.26's `SecurityType` has none.
- A successful patch answers `<n> changes to config merged successfully` ([J]
  [RTFACT-31174](https://jfrog.atlassian.net/browse/RTFACT-31174) quotes "14 changes to
  config merged successfully" from 7.84; [RTFACT-17040](https://jfrog.atlassian.net/browse/RTFACT-17040)).
  The `curl` output RTFACT-31174 quotes ends in `%`, the mark zsh prints for output without
  a final newline.
- `<n>` counts the document, not what it changed. The 6.20 `ConfigResource.patchConfig`
  answers `newDataDiffs.size()`, the size of the set `MapToDiffConverter.mapToListOfChanges`
  builds from the parsed YAML before anything is merged. **[I]** for 7.x, which only the
  6.20 source shows. The converter is in JFrog's `jfrog-annotation-processing` library, whose 7.87.1 source
  JFrog publishes
  ([sources jar](https://releases.jfrog.io/artifactory/jfrog-jars/org/jfrog/common/jfrog-annotation-processing/7.87.1/jfrog-annotation-processing-7.87.1-sources.jar)):
  it makes one change for each scalar and each null, descends into mappings, and descends
  into each element of a list, so an empty mapping or list adds nothing ([S]
  `org/jfrog/common/config/diff/MapToDiffConverter.java`). A patch applied a second time
  gives the same number.
- Artifactory's bootstrap file,
  `$JFROG_HOME/artifactory/var/etc/artifactory/artifactory.config.import.yml`, is not this
  format. It holds `version`, `GeneralConfiguration{licenseKey, baseUrl, proxies[]}` and
  `OnboardingConfiguration{repoTypes[]}`, the package types to create default repositories
  for. Artifactory applies it once at first start, only when no repositories exist, and
  deletes it after loading ([D] https://docs.jfrog.com/installation/docs/artifactory-bootstrap-yaml-file.md).
- artifactweave's `--bootstrap <file>` takes the PATCH format instead, the same document as
  `artifactweave config apply <file>`, and applies it once, on the first start
  (`internal/app/descriptor.go`). A real `artifactory.config.import.yml` is refused, because
  none of its sections is one the PATCH applies, and the start stops.
- The YAML repository keys differ from the JSON ones: `type` for `packageType`,
  `repoLayout` for `repoLayoutRef`, `xray.enabled` for `xrayIndex`, and per-type blocks such
  as `helm.chartsBaseUrl`, `nuget`, `vcs`, `externalDependencies`. [Research
  03](03-repository-configuration-model.md#json-and-yaml-name-differences) lists every
  difference and where artifactweave stores each key.

### Top-level elements (XSD order)

`repositoriesGeneralConfig`, `forceNativeDbLocksMechanismInAutoMode`,
`useOnlyTokenForIdentifyingXrayUser`, `serverName`, `offlineMode`, `fileUploadMaxSizeMb`,
`revision`, `addons`, `mailServer`, `xrayConfig`, `security`, `backups`, `indexer`,
`localRepositories`, `remoteRepositories`, `virtualRepositories`, `federatedRepositories`,
`releaseBundlesRepositories`, `proxies`, `reverseProxies`, `propertySets`,
`systemProperties`, `urlBase`, `federatedRepoUrlBase`, `footer`, `repoLayouts`,
`remoteReplications`, `localReplications`, `gcConfig`, `cleanupConfig`,
`virtualCacheCleanupConfig`, `quotaConfig`, `folderDownloadConfig`, `trashcanConfig`,
`itemsBrowserPagingSize`, `replicationsConfig`, `sumoLogicConfig`, `releaseBundlesConfig`,
`rlmConfig`, `signedUrlConfig`, `downloadRedirectConfig`, `eula`, `subscription`, `keyPairs`,
`retentionSettings`, `authentication`: 46 elements in the XSD published on 2026-10-19
(namespace 3.4.8) [D]. `dateFormat`, which the YAML general page still documents, is no
longer one of them.

`systemMessageConfig` is not an XSD element either: the published `artifactory.xsd` (namespace
3.4.8) has no `systemMessage` type, while the YAML page documents the section ([D]
https://docs.jfrog.com/installation/docs/artifactory-yaml-configuration.md, "General
Configuration"). It is accepted by `PATCH` and absent from the XML descriptor.

### Section shapes

| Section | Keys |
|---|---|
| `urlBase`, `fileUploadMaxSizeMb`, `dateFormat`, `offlineMode`, `serverName` | scalars |
| `proxies.<key>` | `host, port, username, password, domain, ntHost, redirectedToHosts, platformDefault, services[jfrt,jfmc,jfxr,jfds]` |
| `mailServer` | `enabled, artifactoryUrl, from, host, port, username, password, subjectPrefix, ssl, tls` |
| `propertySets.<name>` | `properties{<prop>{predefinedValues, closedPredefinedValues, multipleChoice}}, visible` |
| `backups.<name>` | `cronExp, retentionPeriodHours, createArchive, excludedRepositories, excludeNewRepositories, sendMailOnError, enabled`; the `artifactory_backup` resource also sends `key`, `precalculate` and `exportMissionControl` ([S] provider 12.11.14 [`resource_artifactory_backup.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_backup.go)). XSD `BackupType` order: `key, enabled, dir, cronExp, retentionPeriodHours, createArchive, excludedRepositories{repositoryRef*}, sendMailOnError, excludeBuilds, excludeNewRepositories, precalculate, exportMissionControl` |
| `indexer` | `enabled, cronExp, includedRepositories` |
| `gcConfig`, `cleanupConfig`, `virtualCacheCleanupConfig` | `cronExp` |
| `quotaConfig` | `enabled, diskSpaceLimitPercentage, diskSpaceWarningPercentage` |
| `trashcanConfig` | `enabled, retentionPeriodDays` |
| `replicationsConfig` | `blockPullReplications, blockPushReplications` |
| `systemMessageConfig` | `enabled, message, title, titleColor` |
| `repoLayouts.<name>` | `artifactPathPattern, distinctiveDescriptorPathPattern, descriptorPathPattern, folderIntegrationRevisionRegExp, fileIntegrationRevisionRegExp` (field names from the XSD; the YAML page does not list them). The `artifactory_repository_layout` resource also sends `name`, repeating the entry key ([S] provider 12.11.14 [`resource_artifactory_repository_layout.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_repository_layout.go)) |
| `security` | `anonAccessEnabled, anonAccessToBuildInfosDisabled (deprecated), userLockPolicy{enabled, loginAttempts}, passwordSettings{encryptionPolicy: REQUIRED\|SUPPORTED\|UNSUPPORTED, expirationPolicy{enabled, passwordMaxAge, notifyByEmail}}, ldapSettings.<key>{key, ldapUrl, emailAttribute, ldapPoisoningProtection, allowUserToAccessProfile, search{managerDn, managerPassword, searchBase, searchFilter, searchSubTree}, userDnPattern, autoCreateUser, enabled, pagingSupportEnabled}, ldapGroupSettings.<name>{name, groupBaseDn, groupNameAttribute, groupMemberAttribute, subTree, filter, descriptionAttribute, strategy: STATIC\|DYNAMIC\|HIERARCHICAL, enabledLdap, forceAttributeSearch}, crowdSettings{enableIntegration, serverUrl, applicationName, password, sessionValidationInterval, useDefaultProxy, noAutoUserCreation, allowUserToAccessProfile, customCookieTokenKey, directAuthentication, overrideAllGroupsUponLogin} (signs Crowd users in once enabled, not exported), samlSettings{...}, oauthSettings{enableIntegration, persistUsers, allowUserToAccessProfile, oauthProvidersSettings.<name>{providerType: github\|openId\|google\|cloudfoundry, ...}}, httpSsoSettings{httpSsoProxied, remoteUserRequestVariable, allowUserToAccessProfile, noAutoUserCreation, syncLdapGroups}` (applied by HSSO-01, read by HTTP SSO login, HSSO-02; not in the XML export) |
| `localRepositories.<key>` | `type, checksumPolicyType, repoLayout, snapshotVersionBehavior, xray{enabled}, downloadRedirect{enabled}, blackedOut, handleReleases, handleSnapshots, includesPattern, excludesPattern, propertySets, yumGroupFileNames, primaryKeyPairDescriptor, secondaryKeyPairRef, ...`; `type` includes `terraformbe` for Terraform backend repositories |
| `remoteRepositories.<key>` | the local keys plus `url, username, password, proxy, socketTimeoutMillis, assumedOfflinePeriodSecs, retrievalCachePeriodSecs, missedRetrievalCachePeriodSecs, bower, cocoaPods{cocoaPodsSpecsRepoUrl}, nuget, helm, composer, vcs, externalDependencies, contentSynchronisation`; `remoteRepoLayout` in JFrog support's YAML ([research 03](03-repository-configuration-model.md#json-and-yaml-name-differences)) |
| `virtualRepositories.<key>` | `repositories[], includesPattern, excludesPattern, p2{urls[]}, keyPair, virtualCacheConfig{virtualRetrievalCachePeriodSecs}, forceMavenAuthentication` |
| `federatedRepositories.<key>` | local keys plus `federatedMembers[]`, `proxy`, `primaryKeyPairRef` (list format in the docs; echoed but treated as local) |

Proxy `platformDefault`, property-set `visible`, property
`closedPredefinedValues`/`multipleChoice`, and predefined-value `defaultValue`
are booleans; the other proxy fields except numeric `port` are strings ([S]
provider 12.11.14 [proxy model](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_proxy.go)
and [property-set model and transformation](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_property_set.go)).
So `services` and `redirectedToHosts` are comma-separated strings, not lists,
as the XSD's `ProxyType` also declares them `xs:string`.
artifactweave validates these merged documents before publication. Property
definitions accept the three fields above. Named predefined values accept
`{defaultValue: <boolean>}` or null; YAML lists also accept strings and
`{value: <string>, defaultValue: <boolean>}` objects. Unknown object fields and
wrong scalar/container types refuse the entire patch; omitted values, explicit
false and the existing null forms remain accepted.

Example (from https://docs.jfrog.com/installation/docs/repositories-configurations-in-artifactory-yaml.md):

```yaml
localRepositories:
  docker-local:
    type: docker
    repoLayout: simple-default
    xray:
      enabled: false
remoteRepositories:
  maven-central:
    type: maven
    url: https://repo1.maven.org/maven2/
    retrievalCachePeriodSecs: 7200
virtualRepositories:
  maven-all:
    type: maven
    repositories:
      - maven-local
      - maven-central
proxies:
  corp:
    host: proxy.example.com
    port: 3128
    platformDefault: true
    services: jfrt,jfxr
security:
  anonAccessEnabled: true
  userLockPolicy:
    enabled: false
    loginAttempts: 5
```

Proxy `domain` and `ntHost` are runtime NTLMv2 settings for artifact remote sources
(#1835), using the configured username and sealed proxy password. This follows the
7.161.26 `ProxyDescriptor` / `artifactory.xsd` field meanings: domain/realm and the
computer name of this client. [MS-NTHT](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-ntht/f8064832-931f-4516-9557-01630745732f)
supplies the HTTP proxy handshake, while the [remote transport contract](../implementation/remote-http-transport.md)
distinguishes local pinning, CONNECT and supported NTLMv2 capability restrictions.
Single-replication push applies the same settings to its target tunnels (#1848).
No Windows administration or LDAP NTLM login is implied.

### Proxy redirect credential contract

The [official proxy guide](https://jfrog.com/help/r/jfrog-platform-administration-documentation/define-proxies)
and pinned 7.161.26 XSD describe reuse of proxy credentials for listed redirect hosts.
`ProxyDescriptor.getRedirectedToHostsList` and the shared client's `ProxyConfig` split
newline, comma, semicolon and ASCII space. The [12.11.14 provider](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_proxy.go)
serializes its set as a comma-separated string and splits commas on read.
The actual 13.21.0 `ProxyConfig.setRedirectedToHosts` bytecode calls
`StringUtils.trim`; [Apache Commons Lang 3.20.0](https://github.com/apache/commons-lang/blob/rel/commons-lang-3.20.0/src/main/java/org/apache/commons/lang3/StringUtils.java#L8722)
delegates to `String.trim`, removing only edge characters through U+0020.
artifactweave preserves that boundary: Unicode edge whitespace is invalid, while
ASCII edge controls are trimmed and embedded tabs/CR remain invalid host tokens.

The [7.161.26 sources](https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz)
name `artifactory-service-core-parent:7.161.15`, whose [public POM](https://releases.jfrog.io/artifactory/jfrog-jars/org/artifactory/artifactory-service-core-parent/7.161.15/artifactory-service-core-parent-7.161.15.pom)
inherits [artifactory-parent-pom:7.161.15](https://releases.jfrog.io/artifactory/jfrog-jars/org/artifactory/artifactory-parent-pom/7.161.15/artifactory-parent-pom-7.161.15.pom).
That parent sets `jfrog.commons.version=13.21.0`. `HttpRepo.createHttpClient` calls
`HttpClientConfigurator.proxy(ProxyDescriptor)`, which delegates to inherited
`HttpBuilderBase.proxy(ProxyConfig)`. The official
[jfrog-http-client:13.21.0 JAR](https://releases.jfrog.io/artifactory/jfrog-jars/org/jfrog/common/jfrog-http-client/13.21.0/jfrog-http-client-13.21.0.jar)
(SHA-256 `434cd89d56efc5b6e78c6ba7b5d45aa612db550f4b1266902908fb4c10b30511`)
has no published sources classifier. Its `javap -c -p` output directly establishes that
`ProxyConfigBuilder.redirectToHostProxies` registers each host with **proxyPort** and
`ANY_REALM` in the credentials provider. The older [7.86.2 source archive](https://releases.jfrog.io/artifactory/jfrog-jars/org/jfrog/common/jfrog-http-client/7.86.2/jfrog-http-client-7.86.2-sources.jar)
has the same method sequence. The deprecated static server `configureProxy` uses
`ANY_PORT`; using that helper to define the ordinary remote's behavior would select
the wrong call path.

The shared provider supplies credentials to target as well as proxy authentication.
The JAR's `PreemptiveAuthInterceptor` looks up target hostname/port. Apache's primary
[TargetAuthenticationStrategy](https://github.com/apache/httpcomponents-client/blob/4.5.x/httpclient/src/main/java/org/apache/http/impl/client/TargetAuthenticationStrategy.java)
uses 401/WWW-Authenticate; its [MainClientExec](https://github.com/apache/httpcomponents-client/blob/4.5.x/httpclient/src/main/java/org/apache/http/impl/execchain/MainClientExec.java)
keeps target Authorization and proxy Proxy-Authorization separate. These are source and
bytecode facts, not observed vendor responses or a claim about every configured scheme.
Apache's [AuthScope](https://github.com/apache/httpcomponents-client/blob/4.5.x/httpclient/src/main/java/org/apache/http/auth/AuthScope.java)
lowercases host keys and compares their strings literally; [HttpHost](https://github.com/apache/httpcomponents-core/blob/4.4.x/httpcore/src/main/java/org/apache/http/HttpHost.java)
preserves the hostname. Credential matching therefore preserves terminal dots and IP
text rather than adding DNS/IP aliases. The local URL syntax contract uses Go's
`URL.Hostname`: IPv6 brackets delimit the authority and are removed for matching;
configured host tokens remain unbracketed IP literals.
DNS label validation follows full root-locale lowercasing. OpenJDK's
[ConditionalSpecialCasing](https://github.com/openjdk/jdk21u/blob/master/src/java.base/share/classes/java/lang/ConditionalSpecialCasing.java#L61)
expands `İ` into `i` plus U+0307; Go's simple `strings.ToLower` would incorrectly
grant ASCII `i`. The existing pinned
[`x/text` Lower](https://github.com/golang/text/blob/v0.44.0/cases/cases.go)
with `language.Und` preserves that expansion and Kelvin-to-`k`. Each invocation owns
its caser because the API permits stateful instances. Unicode 15/17
[`UnicodeData`](https://www.unicode.org/Public/17.0.0/ucd/UnicodeData.txt) and
[`SpecialCasing`](https://www.unicode.org/Public/17.0.0/ucd/SpecialCasing.txt)
have the same ASCII-label boundary: Kelvin is the only non-ASCII rune whose full root
lowercase becomes an ASCII label. Root-context sigma stays non-ASCII. The exhaustive
mapping regression preserves this boundary without Unicode case folding or IDNA conversion.

P12 #1836 implements a single Basic target-challenge retry at that exact host/port,
including permitted HTTP-to-HTTP redirects. **Local choices [I]:** actual redirects
only, bodyless GET/HEAD only, strict host validation without wildcards/URLs/port
tokens, configured repository Authorization precedence and `NoCrossOriginAuth`
restriction. No credential rule adds reachability or forwards repository headers,
TLS identity or cookies beyond their independent rules. DNS is checked and pinned for
both attempts; HTTPS downgrade remains refused. The sealed proxy document/secret
already participates in the source HMAC and transactional publication fence.
Controlled native and SQLite/PostgreSQL proofs cover content and failed publication.
With an NTLM `domain`, `HttpBuilderBase.proxy` registers `NTCredentials` (7.86.2 source;
the 13.21.0 class retains the `NTCredentials`/`redirectToHostProxies` references) for
the same listed hosts, so Apache's `BasicScheme` sends the
[NTUserPrincipal](https://github.com/apache/httpcomponents-client/blob/4.5.x/httpclient/src/main/java/org/apache/http/auth/NTUserPrincipal.java)
name: root-locale upper-case domain, a backslash and the username. artifactweave sends that
name in the redirected Basic retry. P19/#216 retains live comparison. Push replication
(#1848) validates the list with the same parser but follows no cross-origin or write
redirect, so a valid list only stops disabling proxy use; the push client itself is
closed source, so its use of the shared builder is inferred [I].

### General security read

`GET /artifactory/api/securityconfig` is the read `artifactory_general_security` refreshes
from; JFrog documents no REST page for it. [S] 7.161.26's
`GeneralSecurityConfigResource` (`@Path("securityconfig")`, `@RolesAllowed(admin)`) sits in
the UI's Jersey application, which `web.xml` also maps to `/api/*`, and
`GetSecurityConfigService` fills its `SecurityConfig` model: `anonAccessEnabled`,
`buildGlobalBasicReadAllowed`, `buildGlobalBasicReadForAnonymous`,
`hideUnauthorizedResources`, `passwordSettings{encryptionPolicy, encryptionRequired,
encryptionEnabled, expirationPolicy, resetPolicy}`, `userLockPolicy{enabled,
loginAttempts}`, `basicAuthEnabled`, `centralOAuthProviders`, `curationEntitled` and
`allowDownloadWhenUnavailable`, serialized without nulls. `EncryptionPolicy`'s JSON names
are `SUPPORTED`, `REQUIRED` and `UNSUPPORTED`, and provider 12.11.14 compares the value
with its plan as read. 7.x takes `userLockPolicy.enabled` from Access as `loginAttempts > 0`.

artifactweave serves it to administrators (401 without credentials, 403 otherwise) from
the access module's settings (CFG-04,
[#1828](https://github.com/weaveplatform/artifactweave/issues/1828)):
`anonAccessEnabled`, `basicAuthEnabled` (the internal password switch),
`hideUnauthorizedResources` ([#1903](https://github.com/weaveplatform/artifactweave/issues/1903)),
`passwordSettings{encryptionPolicy, encryptionRequired, encryptionEnabled,
expirationPolicy{enabled, passwordMaxAge, notifyByEmail}}` and
`userLockPolicy{enabled, loginAttempts}`, each the value the descriptor PATCH and the
REST APIs write. Of them the descriptor export reports only `hideUnauthorizedResources`
and the expiration policy, the rest being Access's on 7.x (see "The security element"). **[I]** The other fields name features
artifactweave does not have (build-info global read, password reset,
central OAuth providers, curation) and are left out rather than reported as off;
`encryptionEnabled` is taken as "the policy is not `UNSUPPORTED`" and the lock policy's
`enabled` as the stored switch, since artifactweave keeps it apart from the attempt count.
The provider's delete sends no request and only warns that the security configuration
cannot be deleted, so the settings stay as last applied.

### Hiding unauthorized resources

`security.hideUnauthorizedResources` is a boolean, default `false`: [S] 7.161.26's
`artifactory.xsd` makes it `SecurityType`'s first element (`minOccurs="0"
default="false"`), as `SecurityDescriptor`'s `propOrder` does, and 6.20's
`SecurityDescriptor` put it directly after `anonAccessEnabled`. JFrog's
[security configuration page](https://docs.jfrog.com/administration/docs/security-configuration#hide-existence-of-unauthorized-resources)
(updated 2026-11-19) shows the same `<security><hideUnauthorizedResources>` element.
JFrog's YAML security page does not list it; the YAML PATCH applies its document to the
descriptor model by field name (`ConfigResource.patchConfig`), so the YAML spelling is the
field's, `security.hideUnauthorizedResources` **[I]**.

7.x reads the global setting in several places. artifactweave applies the one its
download path evidences: `DownloadServiceImpl.shouldHideUnauthorisedResponse` (1499-1518)
returns the global setting first and the virtual repository's only when it is off, for
whatever repository the request names, and `respondResourceNotFound` (1465-1497) then
answers a 401 or 403 unfound resource as 404 `Resource not found; Path: '<repoPath>'`,
with no challenge. A local, remote, remote-cache and virtual file download is therefore
hidden, a checksum and an archive entry as their file, and so is the trace of one. A
cache fill the remote's deploy check rejects keeps its answer, since
`respondFoundResource` answers it; a folder keeps its listing's answer; and a deployment
the caller may not make keeps its answer, since `assertValidDeployPathAndPermissions`
(2818-2871) does not read the setting for it, except an overwrite without Delete (below). The Git LFS and Hugging
Face virtual handlers, whose 7.x code is closed, hide their anonymous challenge under
either setting, as `PackageSecurityServiceImpl.shouldHideUnauthorizedResources` gives the
global one to package handlers **[I]**.

[#1908](https://github.com/weaveplatform/artifactweave/issues/1908) applies it to the
REST surfaces 7.161.26 also hides, each with its own answer:

- The storage API's item info and statistics: `prepareUnAuthorizedResponse`
  (`ArtifactResource` 300-308) throws `NotFoundException("Resource not found")`, so the
  403 `Request for '<repo>:<path>' is forbidden for user: '<user>'.` becomes 404
  `Resource not found`, to an anonymous caller too. The trash can's views answer as a
  local repository's.
- The latest version search: `VersionsResources.getLatestVersionInternal` (98-108)
  answers a caller without a named user with a bare 404, which `RestResponseFilter`
  fills in as 404 `Not Found` in the error envelope.
- Permission targets v2: `throwForbiddenPermissionErrorMessage` (1011-1018) throws
  `NotFoundException("")`, so a read, an existence check or a replace of a target the
  caller does not manage answers 404 with an empty message.
- Path deletion: `assertNonRootPathDelete` (3428-3444) records `ARTIFACT_NOT_FOUND`, so
  a `DELETE` without Delete answers 404 `Artifact deletion error: Could not locate
  artifact. Path: '<repo>/<path>'`, under a remote's cache key. The root's refusal
  (`isForbiddenRootPathDelete`), which every caller but an administrator gets, is never
  hidden.
- Overwriting on deploy ([#1916](https://github.com/weaveplatform/artifactweave/issues/1916)):
  `assertValidDeployPathAndPermissions` runs the same check with `assertOverwrite`
  (2848-2853), and `UploadServiceImpl.handleInvalidDeployPathError` (379-391) sends its
  404 with no challenge, which it gives only a 403. So the item deploy route answers a
  deploy over a file without Delete with 404 `Artifact deletion error: Could not locate
  artifact. Path: '<repo>/<path>'`, naming the file the 403 names, to an anonymous caller
  too. The PyPI upload answers so as well, as a twine upload showed it under hiding
  ([pypa/twine#918](https://github.com/pypa/twine/issues/918); #2499). The other package
  formats' own upload endpoints keep their 403, their 7.x handlers being closed code
  **[I]**.
- The REST exception mappers: `interceptForbiddenStatus` (84-93) answers an anonymous
  caller's forbidden with a bare 404 instead of the 401 challenge, which
  `RestResponseFilter` fills in as 404 `Not Found`. Jersey applies the
  mappers to every resource, but artifactweave applies this only on the REST roots whose
  7.161.26 resources are open source (`mapperRoots` in `internal/app`), minus the
  operations that build their own 401: `POST /api/security/token`, `system/metrics` and
  the replication channel calls. The archive download and the versions search build
  their own answers too. The package formats' endpoints and the roots served by closed
  resources keep their challenge, since nothing shows that they raise a forbidden
  **[I]**.

Two surfaces have no route in artifactweave, so they wait for their own work. WebDAV
`PROPFIND` (`PropfindMethod.shouldHideUnauthorizedResources` 294-303) is not served, and
neither the plan nor the capability roadmap gives WebDAV a phase **[I]**.
`GET /api/system/configuration/platform/security` (`ConfigResource.getPlatformSecurity`
215-221, `{"anonymous_access_enabled":bool,"hide_unauthorized_resources":bool}`) falls
under the capability roadmap's P12 row for the full descriptor and system configuration,
and no operation serves it yet.

artifactweave stores it in the access module beside the baseline policies, applies it
through PATCH, `config apply` and the bootstrap descriptor, exports it first in the
`security` element, reports it in `GET /api/securityconfig`, and reads it at each
refusal, so a PATCH applies to the next refusal on every instance.

### What artifactweave serves

- `PATCH` applies `localRepositories`, `remoteRepositories`, `virtualRepositories`,
  `federatedRepositories`, `proxies`, `propertySets`, `repoLayouts`, `gcConfig`,
  `quotaConfig`, `trashcanConfig`, `downloadRedirectConfig`, `mailServer`, `urlBase`,
  `federatedRepoUrlBase`, `backups`, `systemMessageConfig`, the `security.anonAccessEnabled` and
  `security.hideUnauthorizedResources` settings, the
  `security.userLockPolicy` and `security.passwordSettings` policies, the
  `security.ldapSettings` connections and the `security.ldapGroupSettings` group settings
  (`internal/configuration/core/descriptor`). Download redirect configuration applies
  the whole-MB `fileMinimumSize` setting used by CDN/storage redirects
  ([research 19](19-cdn-and-download-redirect.md#5-artifactweave-today)). Artifactory
  applies every section its YAML pages document ([D]
  https://docs.jfrog.com/installation/docs/artifactory-yaml-configuration.md). A document
  with any other top-level section answers 400 naming each such section and listing the
  supported sections, and changes nothing. The check runs before `${NAME}` references are resolved, so the
  error names the section rather than a variable inside it. The other sections arrive with
  their features
  ([plan](../implementation/plan.md)). Stored federated repository configuration does
  not establish P13 peer synchronization. P36 completes scheduled backup and migration workflows;
  human identity settings follow P21/P22, and product settings follow their owners in the
  [capability roadmap](../implementation/capability-roadmap.md).
  A 200 for an unapplied section would tell a pipeline that configuration
  is in force when it is not. Unsupported contents are not stored, including any secrets.
  PRJ-04 supplies the narrow documented singleton `mailServer` fields needed for quota
  delivery. Its password is separated into the existing sealed secret store; omitted
  fields are retained and null clears strings. CFG-07
  ([#1831](https://github.com/weaveplatform/artifactweave/issues/1831)) accepts
  `mailServer: null` (or `~`) as deleting the settings and the sealed password, because
  the `artifactory_mail_server` resource deletes with exactly that document ([S] provider
  12.11.14 [`resource_artifactory_mail_server.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_mail_server.go)
  `Delete`); `enabled: false` disables mail and keeps the settings. A cleared `subjectPrefix`
  still falls back to the `[JFrog]` default, as PRJ-04 delivered it. Delivery reads settings and credentials under one
  guarded local transaction before network I/O. CFG-01 exports the public mail fields.
- **Mail test.** 7.x's "Send Test Email" is served only to its UI; no REST endpoint is
  documented. `artifactweave mail test <recipient>` sends it through the stored settings
  and sealed password, from the server's configuration and master key, like `config
  apply`. It answers `A test message has been sent successfully to '<recipient>'` on
  delivery. Missing, disabled or hostless settings answer `Mail server configuration must
  be enabled with a defined host and port.`, and an SMTP failure names the stage (`mail connect`, `mail TLS`, `mail STARTTLS`,
  `mail authentication`, `mail sender`, `mail recipient`, `mail DATA` and the like) followed
  by `mail delivery failed`, without the password or the server's reply.
  **[I]** The subject is `<subjectPrefix> Test` and the body names the configured
  Artifactory URL; the wording is artifactweave's, as 7.x's template is not published.
- **Backups.** Each `backups.<key>` entry is a definition: artifactweave validates,
  stores and exports it, and P36 runs, retains and restores backups, so no backup
  directory is created. Fields merge as in the other keyed sections, defaults
  (`enabled: true`, `retentionPeriodHours: 168`, `sendMailOnError: true`, the other flags
  false) fill a new entry, and `null` on the entry deletes it. `cronExp` is required and
  must be a Quartz expression. Every `excludedRepositories` entry must name a repository
  that exists once the document is applied. An entry is a `repositoryRef` naming the
  repository (`xs:string` in 7.161.26's `BackupType`; 6.20 typed it an IDREF), and 7.x
  drops a deleted repository from every backup, so deleting the repository by any path (the
  descriptor, the REST API) removes its key from every backup in the same transaction,
  and a repository created again under that key is not excluded. `key`, when sent, must equal the entry key; `excludeBuilds`, deprecated in the
  XSD, is accepted and dropped. `dir` is refused: **[I]** a backup target on the server's
  filesystem is P36's decision, and accepting it unused would claim a location is in force.
  The export states every field, with `excludedRepositories` always present so the
  resource reads an empty list back as empty.
- **System message.** `systemMessageConfig` merges `enabled`, `message`, `title` and
  `titleColor` field by field into one singleton; `null` clears a string, and a
  whole-section `null` is refused because no resource or document deletes it that way.
  It is not in the XML descriptor (see "Top-level elements"). The banner is rendered by
  the P39 UI, which reads it through the configuration module's `SystemMessage` read
  contract.
- **Keys shared across sections** ([#1872](https://github.com/weaveplatform/artifactweave/issues/1872),
  [#1893](https://github.com/weaveplatform/artifactweave/issues/1893)).
  An XML document's IDs share one namespace. In 7.161.26's `artifactory.xsd` the
  `xs:ID` keys are `RepoType.key` (every repository class), `ProxyType.key`,
  `ReverseProxyType.key`, `BackupType.key`, `PropertySetType.name`,
  `RepoLayoutType.name`, `KeyPairType.key`, `RetentionPolicyType.key` and
  `SystemPropertyType.key`/`value`; the JAXB class `LdapSetting` marks its `key` `@XmlID`
  too, as 6.20's XSD declared it. The `IDREF`s that point at them are `proxyRef`,
  `propertySetRef`, `repoLayoutRef`, `remoteRepoLayoutRef`, `primaryKeyPairRef`,
  `secondaryKeyPairRef`, `defaultDeploymentRepo`, `remoteRepo` and a virtual repository's
  `repositoryRef`; a backup's `repositoryRef` is `xs:string`. 7.x saves its descriptor only
  after validating it against the XSD ([S] 7.161.26 `CentralConfigServiceImpl.validateDescriptor`,
  `config.descriptor.xsd.validation.enabled` defaulting to true), so a PATCH that leaves
  two equal IDs answers 400 and writes nothing. 7.x keeps repositories and LDAP connections
  outside that descriptor, so neither is in the namespace it serves ([S] 7.161.26):
  - **Repositories.** `CentralConfigServiceImpl.preSaveDescriptor` stores
    `getFilteredDescriptor`, which calls `ConfigDescriptorRepoUtils.cleanupConfigDescriptorRepositories`
    and sets all five repository maps (local, remote, virtual, federated, release bundles)
    to empty maps. The descriptor cache is reloaded from that stored XML
    (`getCentralConfigDescriptorCache`), and outside migration and import only the SaaS-migration
    `CentralConfigDescriptorSanitizer` sets the maps again. `ConfigResource.getConfig` serves
    the cached descriptor, or a clone of it with proxy and mail passwords cleared. Each map's
    `XmlAdapter` marshals an empty map to a wrapper with an empty list, so JAXB writes
    `<localRepositories/>`, `<remoteRepositories/>`, `<virtualRepositories/>`,
    `<federatedRepositories/>` and `<releaseBundlesRepositories/>` with no entries. The
    PATCH still takes the repository sections: `extractRepoConfigs` takes their diffs out of
    the descriptor merge and `bulkUpsertRepoConfigs`/`bulkDeleteRepoConfigs` apply them to
    the repository configuration store.
  - **LDAP connections.** 7.161.26's `SecurityDescriptor` (`SecurityType`) has no
    `ldapSettings` field or element, and the XSD has none. `ConfigResource.patchConfig` hands
    the PATCH to `accessService.moveYamlConfigResourcesToAccess` before the merge, whose
    `LdapSettingsMigrationHandler` creates, updates and deletes the connections in Access and
    removes `security.ldapSettings` from the document.
  - Its `isKeyAvailable` checks only proxies, reverse proxies, backups, property sets,
    layouts, key pairs and retention policies; 6.20's also checked repositories and LDAP
    connections ([S] 6.20 `CentralConfigDescriptorImpl.isKeyAvailable`). The repository REST
    create checks a key only against other repositories (`RepositoryNameRestValidator` →
    `isKeyAvailableInRepositoryConfigService`).

  artifactweave follows 7.161.26 (#1893): the export carries the five repository sections
  empty and no `ldapSettings`, and the descriptor's one write path (PATCH, `config apply`,
  the bootstrap descriptor and `POST /api/system/configuration/webServer`) treats `proxies`,
  the reverse proxy, `backups`, `propertySets` and `repoLayouts` as one namespace: a patch
  that would leave a key in two of them answers 400
  `<section>.<key>: the ID '<key>' is already used by <section>.<key>` and writes nothing,
  dry runs included. The check reads the state the whole patch leaves, so a key the patch
  frees may be reused in it. A repository or an LDAP connection may share any of their keys,
  whether the descriptor or its REST API writes it. Since every section in the namespace is
  written through that check, or is a bundled layout, the export never carries one ID twice.
  **[I]** 7.x's own refusal is its XSD validator's: probably `Found
  config violations: cvc-id-2: There are multiple occurrences of ID value '<key>'.`, the
  JDK's message, which no capture shows; the text here extends 7.x's
  `UniqueXmlIdValidator` wording ("The ID '%s' is already used.") with the holder. Keys
  compare exactly, as XML IDs do. 7.x's reservation of `direct`, `apache` and `nginx`
  for reverse proxies applies only to its UI's add paths, not to the PATCH, and is not
  adopted. `ldapGroupSettings` names are not IDs: 6.20's XSD types `LdapGroupSettingType.name`
  `xs:string`, and 7.161.26's `LdapGroupSetting` does not mark it `@XmlID`, so a group setting
  may repeat any other section's key. **[I]** until P19 ([#216](https://github.com/weaveplatform/artifactweave/issues/216)):
  that a live 7.x's `GET /api/system/configuration` carries no repository entry and writes the
  five sections as empty elements, which rests on the source alone.
- A successful patch answers `<n> changes to config merged successfully` as `text/plain`,
  with no newline after it, `<n>` counted as "Semantics" describes ([J] RTFACT-31174,
  RTFACT-17040; [S] `MapToDiffConverter`). `artifactweave config apply` prints its own
  summary instead, naming the entries created, updated, deleted and unchanged.
- Repository entries accept every key in JFrog's YAML samples ([D] [YAML
  page](https://docs.jfrog.com/installation/docs/repositories-configurations-in-artifactory-yaml.md))
  and `remoteRepoLayout` ([J] RTFACT-29540, RTFACT-29858), alongside the JSON API's names.
  [Research 03](03-repository-configuration-model.md#json-and-yaml-name-differences) says
  where each is stored.
- Inside a repository entry, `null` clears a string field. On `type`, on a block such as
  `xray`, and on any field that does not hold a string it answers 400 naming the field
  ([D] [delete an element](https://docs.jfrog.com/installation/docs/delete-an-existing-element-in-artifactory-yaml.md)).
  A field with a fixed set of values, such as `checksumPolicyType` or `rclass`, counts as
  a string. **[I]** The page names `type`, whose values are fixed too, as the one exception,
  which reads as counting the others as strings; no source shows 7.x with `null` on one.
- A `repoLayouts` entry may repeat its key as `name`, as the `artifactory_repository_layout`
  resource does in every create and update body ([S] provider 12.11.14, "Section shapes").
  A `name` equal to the key, or `null`, is accepted and not stored, because the key is the
  layout's name. A different `name` answers 400 naming the entry. **[I]** What 7.x does with
  a `name` that differs from the key: no source shows it, and refusing it keeps the key as
  the one identity of a layout.
- `GET` returns an XML descriptor generated from current state, so that the
  `artifactory_*` configuration resources can read back what they wrote. CFG-01 serves
  the currently delivered sections as `application/xml`, with the XSD names and nesting,
  including explicit false/zero/empty values. Repositories and LDAP connections are not
  among them (see "Keys shared across sections"): they are read at `/api/repositories`
  and `/access/api/v1/ldap/settings`, as on 7.161.26. No `artifactory_*` resource of
  provider 12.11.14 reads a repository from the XML. Its `artifactory_ldap_setting` reads
  `security/ldapSettings/ldapSetting` back after each apply and finds nothing, here as on
  7.x: JFrog's own acceptance tests of that resource skip every step on Artifactory 7.57.1
  or later (`onOrAfterVersion7571`, [S] provider 12.11.14
  [`resource_artifactory_ldap_setting_test.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_ldap_setting_test.go)),
  and `artifactory_ldap_setting_v2` is the resource that manages a connection. The same
  holds for `artifactory_ldap_group_setting`, which reads
  `security/ldapGroupSettings/ldapGroupSetting` back and finds nothing (#1905): JFrog's tests
  of it skip from 7.57.1 too ([S] provider 12.11.14
  [`resource_artifactory_ldap_group_setting_test.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_ldap_group_setting_test.go)),
  and `artifactory_ldap_group_setting_v2` manages a group setting through the Access API. The `artifactory_repository_layout` resource finds its layout
  by the `name` element of `repoLayouts/repoLayout`, both to read it and before deleting it
  ([S] provider 12.11.14
  [`resource_artifactory_repository_layout.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_repository_layout.go)),
  so the XML gives each layout its key as `name`.
- **The security element** ([#1905](https://github.com/weaveplatform/artifactweave/issues/1905)).
  [S] 7.161.26's `SecurityDescriptor` (`@XmlType(name = "SecurityType", propOrder =
  {"hideUnauthorizedResources", "passwordSettings", "centralOAuthProviders",
  "signingKeysSettings", "sshServerSettings", "buildGlobalBasicReadAllowed",
  "buildGlobalBasicReadForAnonymous"})`) and `artifactory.xsd`'s `SecurityType` have no
  `anonAccessEnabled`, `userLockPolicy`, `ldapSettings` or `ldapGroupSettings`, and
  `PasswordSettingsType` holds only `expirationPolicy{enabled, passwordMaxAge,
  notifyByEmail, currentPasswordValidFor}` and `resetPolicy{enabled,
  maxAttemptsPerAddress, timeToBlockInMinutes}`, no `encryptionPolicy`. The PATCH hands
  `security` to `accessService.moveYamlConfigResourcesToAccess` before the merge:
  `PlatformConfigMigrationHandler` writes `anonAccessEnabled`, `userLockPolicy` (as
  Access's login attempts) and `passwordSettings.encryptionPolicy` to Access,
  `LdapSettingsMigrationHandler` and `LdapGroupSettingsMigrationHandler` the connections
  and group settings. 7.x reports the first three in `GET /api/securityconfig`
  (`GetSecurityConfigService`, from Access) and the others at
  `/access/api/v1/ldap/settings` and `/access/api/v1/ldap/groups`. The
  expiration policy stays in the descriptor: `PUT
  /api/security/configuration/passwordExpirationPolicy`
  (`SecurityConfigurationResource.updatePasswordPolicy`) saves it there.

  artifactweave follows 7.161.26 (decision recorded on #1905, option 2): the export's
  `security` element is `hideUnauthorizedResources`, then `passwordSettings` with
  `expirationPolicy{enabled, passwordMaxAge, notifyByEmail}`, each with its value or its
  default when never written. The PATCH, `config apply` and the bootstrap descriptor still
  apply every security field they did; only the export changed. The pinned
  `artifactory_general_security` already reads `GET /api/securityconfig`, and no other
  `artifactory_*` resource of provider 12.11.14 reads the security element but
  `artifactory_ldap_setting` and `artifactory_ldap_group_setting`, which find nothing, as on
  7.x from 7.57.1 (above). `resetPolicy`, `centralOAuthProviders`, `signingKeysSettings`,
  `sshServerSettings` and the two `buildGlobalBasicRead*` flags (all `minOccurs="0"`)
  name features artifactweave does not have, so they are left out rather than written as
  defaults that would claim them in force, as `GET /api/securityconfig` leaves them out
  **[I]**; `currentPasswordValidFor` is null unless set, so JAXB leaves it out too. **[I]**
  until P19 ([#216](https://github.com/weaveplatform/artifactweave/issues/216)): what a live
  7.x's `GET /api/system/configuration` writes under `security` (7.x's JAXB writes the
  primitive `buildGlobalBasicRead*` flags and the always-present `resetPolicy` too); this
  rests on the source alone.
- `gcConfig.cronExp`, `trashcanConfig.enabled` and `trashcanConfig.retentionPeriodDays`
  (CFG-05, [#1829](https://github.com/weaveplatform/artifactweave/issues/1829)) go
  through the artifacts module's storage policy, which owns the trash can and the
  collector's Quartz schedule: the next deletion, purge and scheduled pass follow them.
  Both are required singletons (XSD `minOccurs="1"` on each section and field), so
  neither a section nor a field can be null, and a field left out keeps its value.
  `allowPermDeletes` is refused as an unknown field. A cron expression that does not
  parse or never fires, a negative retention period and one reaching back before
  February 2003 answer 400 naming the field. The result names each section given as
  `Updated` or `Unchanged`, never `Created`: the policy always exists. The XML export
  always carries both sections after `repoLayouts`, in XSD order, with the effective
  values, so `gcConfig/cronExp` is `0 0 /4 * * ?` and `trashcanConfig` is on for 14 days
  until a descriptor changes them; the `artifactory_trashcan_config` resource reads
  `trashcanConfig/enabled` and `retentionPeriodDays` and drops itself from state when
  the section is missing ([S] provider 12.11.14
  [`resource_artifactory_trashcan_config.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_trashcan_config.go)).
  [Decision 0010](decisions/0010-retention-trash-and-gc.md), "Descriptor policy", has the
  schedule, defaults and bounds.
- `quotaConfig` (CFG-06, [#1830](https://github.com/weaveplatform/artifactweave/issues/1830))
  is the global storage quota, applied by `internal/configuration/core/quota`. See
  "Global storage quota" below.
- CFG-01 collects the repository keys backup exclusions are checked against, proxies,
  property sets, layouts, the security policies, mail and download redirect configuration in one
  metadata transaction under the shared
  `Projects.Guard`, before returning bytes after commit. Export refuses an existing
  transaction on that store before any read; section readers join the transaction
  export creates, while descriptor Apply keeps its nested atomic semantics.
  Current administrator authority
  and token ceilings are checked under that guard. The `configuration/api.Export`
  contract and the ordered core document define the extension seam for subsequent
  sections; section readers join the same transaction and perform no network I/O.
- The XML projection follows `base/config/src/main/resources/artifactory.xsd` and the
  JAXB descriptors from the [official 7.161.26 source archive](https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz)
  (SHA-256 `b867422f3137c542b402c38a2ca2584396ef431b691ca70f038ff5cc3768802c`).
  This version uses namespace `http://artifactory.jfrog.org/xsd/3.5.11`. JFrog's
  [online XSD page](https://docs.jfrog.com/installation/docs/artifactory-configuration-xsd)
  currently publishes an older namespace; its claim to be the latest does not replace
  the pinned archive evidence. The repository sections carry no entries (#1893), so the
  CFG-01 projection of the repository model's fields into `RepoType` elements is retired;
  this export does not claim new runtime capabilities.
- **Local engineering choice:** credentials are omitted from XML. Artifactory's encrypted
  password tokens are vendor-specific; returning sealed storage bytes or fabricated
  ciphertext would not be a portable credential. The pinned proxy reader copies the
  planned password, and the mail reader leaves its password unchanged ([S] provider
  12.11.14 [proxy](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_proxy.go),
  [mail](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/configuration/resource_artifactory_mail_server.go)).
  Sensitive custom HTTP headers retain their names and sensitivity without their values.
  Secret columns are excluded from the XML projection. Secrets inside a descriptor may be given
  as `${ENV_VAR}` references, resolved at apply time and never written back.
- The security descriptor (`GET/POST /api/system/security`, the security configuration as
  raw XML) is not served. JFrog deprecated it as of 1 July 2026 in favour of the security
  REST APIs and the Access bootstrap YAML ([7.146.7 self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed)).
  This is the narrow supersession in the
  [roadmap register](../implementation/capability-roadmap.md#supersession-register):
  Security REST remains served or owned by its feature phase, and P36 owns Access
  bootstrap migration. General system XML `POST` remains in scope in P36.
- `GET /artifactory/api/system/locks` and `/locks/local`, new in 7.161.15 for PostgreSQL
  with native locks ([7.161.15 self-managed release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)), currently answer 501. P38 owns their inspection API, using the coordination model qualified in P35.

### Global storage quota

What 7.x does ([S 7.161.26] unless marked):

- `quotaConfig` (`QuotaConfigType`, between `virtualCacheCleanupConfig` and
  `folderDownloadConfig`, `minOccurs="0"`) holds `enabled`, `diskSpaceLimitPercentage`
  and `diskSpaceWarningPercentage`, with XSD defaults `false`, `0` and `0`
  (`QuotaConfigDescriptor`, whose `propOrder` is that order). Neither the descriptor
  nor the XSD bounds the percentages; the settings form proposes 95 and 85 [I]. The
  documented YAML has the same three keys ([D]
  [advanced configurations](https://docs.jfrog.com/installation/docs/advanced-configurations-in-artifactory-yaml.md)).
- `StorageServiceImpl.getStorageQuotaInfo` measures the binary store's volume (total and
  used space of the partition holding the filestore) and ignores the upload's length.
  `StorageQuotaInfo` reaches the limit when `used / total * 100 >= limit`, and the
  warning likewise, so an enabled quota with a limit of 0 refuses every deployment.
- `RepositoryServiceImpl.assertStorageQuota` runs global first and then
  `ProjectsService.assertProjectStorageQuota`. Its callers, through
  `assertValidDeployPathAndPermissions` or directly, are an upload
  (`UploadServiceImpl`), a remote's cache fill (`RemoteRepoBase.downloadAndSave`, only
  when the remote stores artifacts and only on a cold, expired or forced fetch), WebDAV
  MKCOL (`MkcolMethod`), import (`DbRepoImportHandler`) and build promotion
  (`BuildRepoGateway.assertStorageQuota`). At the limit it answers
  413 (`SC_REQUEST_TOO_LONG`) "Datastore disk usage is too high. Contact your Artifactory
  administrator to add additional storage space or change the disk quota limits.",
  keeping usage out of the client's message, and logs StorageQuotaInfo's error text
  ("N% Storage Space Reached: Your maximum storage limit has been reached. New
  artifact deployments are blocked until more disk space is added."). At the warning
  level it logs "N% storage space reached. Your maximum limit is M%. It is recommended
  to add disk space." The XSD documentation and [D]
  [managing disk space usage](https://docs.jfrog.com/administration/docs/managing-disk-space-usage.md)
  add that administrators see both messages in the UI.
- A refused cache fill is not served: `DownloadServiceImpl` answers the
  `RepoRejectException` 413 "Rejected artifact download request: " and the message
  above, with no challenge, as 413 is not the 403 `shouldSendAuthRequired` turns into
  one. `getResourceStreamHandle`'s fall back to an expired copy catches only
  `IOException`, so it does not apply. A remote with `storeArtifactsLocally` off streams
  the file without the check.
- No resource of the pinned Terraform provider (12.11.14) manages `quotaConfig`, so no
  Terraform reference drives it.

What artifactweave does (CFG-06, [#1830](https://github.com/weaveplatform/artifactweave/issues/1830),
`internal/configuration/core/quota`):

- The section is applied through the descriptor's one write path, merged field by field,
  and exported in XSD order once set. `null` is refused for the section and each field.
- The measurement is the volume of the hot blob store's local root, the one
  `GET /api/storageinfo` reports, with used as total less available, behind
  `configapi.StorageCapacity` so tests supply a fixed one.
- Admission runs inside each root metadata transaction, after the accounting guard that
  already serializes project quotas, on the transaction's net growth, before project
  counters settle; a refusal rolls back the item, the accounting and any warning. The
  measurement includes blobs of racing uploads that have landed but not committed, so no
  interleaving passes the limit. The refused upload's blob is unreferenced and the
  collector removes it after `gc.grace_period`, as for any failed upload.
- Project quotas still apply with the global one enabled, disabled or not reached, and a
  project with room never exempts a write from the global limit.
- The answer at the limit is 7.x's 413 and message, in the route's error envelope.
- A remote's cache fill at the global or a project quota is refused as 7.x refuses it
  ([#2497](https://github.com/weaveplatform/artifactweave/issues/2497)): the item route
  answers 413 "Rejected artifact download request: " and the quota's message, and
  nothing is kept. Through a virtual repository the refusal is answered, not passed over,
  since 7.x's walk has already found the file. A copy the cache holds is still served,
  and a remote that stores nothing still streams. Package routes answer the quota's own
  413, as 7.x's package handlers are closed code **[I]**. The quota is checked at the
  cache's commit, after the download, where 7.x checks before it; the client sees the
  same answer.

Local choices, inferred where 7.x shows no answer **[I]** (posted on
[#216](https://github.com/weaveplatform/artifactweave/issues/216)):

- Only positive net growth is refused; reads, deletions and shrinking or net-zero writes
  pass, so space can always be reclaimed. 7.x checks only on the paths listed above,
  which growth-only admission matches for uploads and cache fills; artifactweave applies
  it to every write that grows storage, copies and moves included. A transformed copy
  (a cleaned POM) is then served without being kept, as for a project quota. WebDAV
  MKCOL is admitted at the limit, because a folder adds no content, where 7.x refuses
  it.
- An enabled quota that cannot measure its volume (503, no 7.x counterpart) leaves a
  cache fill served without being kept.
- Percentages must be whole numbers from 0 to 100 (400 otherwise); 7.x stores any int.
- Enabling the quota is refused (400) where no volume can be measured (object storage);
  an enabled quota whose measurement fails answers 503 to growing writes rather than
  admitting them.
- With no UI to show the messages, every enabled administrator with an email address is
  mailed through `mailServer` once per crossing, with 7.x's message text, until a
  measurement falls back below the threshold; disabling the quota rearms both. A refused
  write cannot record the limit occurrence, so a monitor measures every minute and at
  start. Delivery retries under the work queue's policy with one Message-ID per
  occurrence, so retries and restarts never send a second, different message.

Primary URLs: https://docs.jfrog.com/administration/reference/jfrog-platform-artifactory-system-api/llms.txt,
https://docs.jfrog.com/administration/reference/jfrog-platform-rest-apis/llms.txt,
https://docs.jfrog.com/administration/reference/jfrog-artifactory-import-export-api/llms.txt,
https://docs.jfrog.com/administration/reference/jfrog-artifactory-loggers-api/llms.txt,
https://docs.jfrog.com/installation/docs/artifactory-yaml-configuration.md,
https://docs.jfrog.com/installation/docs/artifactory-yaml-file-format.md,
https://docs.jfrog.com/installation/docs/repositories-configurations-in-artifactory-yaml.md,
https://docs.jfrog.com/installation/docs/security-configurations-in-artifactory-yaml.md,
https://docs.jfrog.com/installation/docs/general-general-property-sets-proxy-mail-configurations-in-artifactory-yaml.md,
https://docs.jfrog.com/installation/docs/service-configurations-in-artifactory-yaml.md,
https://docs.jfrog.com/installation/docs/advanced-configurations-in-artifactory-yaml.md,
https://docs.jfrog.com/installation/docs/delete-an-existing-element-in-artifactory-yaml.md,
https://docs.jfrog.com/installation/docs/artifactory-bootstrap-yaml-file.md,
https://docs.jfrog.com/installation/docs/artifactory-configuration-xsd.

## Server limits and lifecycle

The [7.161.26 OSS distribution ZIP][server-dist] ships the HTTP connectors in
`app/misc/tomcat/server.xml.template` and `app/misc/tomcat/server.xml.rt.template`
(line 20 in each). Both leave `connectionTimeout`, `keepAliveTimeout`,
`maxKeepAliveRequests` and `maxHttpHeaderSize` unset and substitute an empty
`artifactory.tomcat.connector.extraConfig` by default **[S]**.
`app/artifactory/tomcat/RELEASE-NOTES` (line 19) identifies the embedded Tomcat
as 11.0.25 **[S]**.

| Limit | Artifactory 7.x behavior | Source | Mark |
|---|---|---|---|
| Request-header timeout | The 7.161.26 service connector appears to inherit Tomcat's 60 s `connectionTimeout` without an override. This is a socket read timeout that can also apply to the request body. The JFrog Router's effective client-facing header or read deadline is unverified. | [7.161.26 connector templates][server-dist], Tomcat 11.0.25's [timeout constant][server-tomcat-connection-timeout] and [socket read handling][server-tomcat-read], [JFrog KB on stalled uploads][server-jfrog-upload], and [RTFACT-19116][server-jira-ui]. | **[I]** |
| Idle keep-alive timeout | The 7.161.26 service connector appears to inherit the 60 s `connectionTimeout` for `keepAliveTimeout` and Tomcat's 100 requests per keep-alive connection without overrides. The JFrog Router's effective client-facing idle deadline is unverified. | [7.161.26 connector templates][server-dist], Tomcat 11.0.25's [keep-alive timeout fallback][server-tomcat-keep-alive] and [request cap][server-tomcat-request-cap], and [JFrog system.yaml reference][server-jfrog-yaml]. | **[I]** |
| Request-header size | JFrog documents 8 KB for the service, 16 KB for the UI, 64 KB for the Router, and 8 KB for Nginx. Oversized requests can receive 400 or 431. The KB shows how to set `maxHttpHeaderSize` through `extraConfig` on the Artifactory and Access connectors. | [JFrog KB on large request headers][server-jfrog-size]; [Tomcat 11.0.25 connector reference][server-tomcat] gives the service default as 8,192 bytes. | **[D]** |

Neither [7.161.26 connector template][server-dist] sets `disableUploadTimeout`
or `connectionUploadTimeout` **[S]**. [Tomcat's defaults][server-body-tomcat]
apply `connectionTimeout` to body reads **[D]**. The service therefore appears
to allow 60 seconds between reads **[I]**. Its [socket implementation][server-body-read]
raises `SocketTimeoutException` on expiry **[S]**. The public 7.x Router's
effective timeout, response status, text and connection handling remain
unverified **[I]**.

Artifactweave's `server.body_timeout` gives the whole bounded request body
five minutes from its first read. A stalled management JSON request receives
408 and the connection closes. Both the whole-body budget and this response
are local choices pending [live comparison](https://github.com/weaveplatform/artifactweave/issues/216)
**[I]**.

The 7.161.26 distribution's two service connector templates leave `maxPostSize`
and `maxSwallowSize` unset **[S]**. Tomcat uses the first for converting form
data to request parameters and the second for discarding an aborted upload.
Neither imposes a management body cap on JSON. The OSS archive's
`base/config/.../ConstantValues.java` and `web/rest/.../rest/filter` and
`rest/common` filters expose no general JSON request size limit **[S]**.
The system.yaml reference documents payload size settings for outgoing
webhooks **[D]**. JFrog's Helm examples leave proxy body sizes unlimited
**[S]**. JFrog's upload KB attributes its 413 to a reverse proxy **[KB]**,
and the reporter in RTFACT-27350 resolved an artifact upload 413 at ingress
**[J]**. A general management JSON limit and its refusal text remain
unconfirmed at the public 7.x endpoint **[I]**. [Distribution][server-dist],
[Tomcat connector settings][server-body-tomcat], [OSS source][server-body-source],
[system.yaml][server-jfrog-yaml], [Helm values][server-body-helm],
[JFrog upload KB][server-body-proxy], [RTFACT-27350][server-body-jira].

The [system.yaml reference][server-jfrog-yaml] gives a `connectionTimeout`
example under `artifactory.tomcat.connector.extraConfig`. Its
`router.entrypoints` lists the port settings and `externalHost`, which lets the
Router listen on a specific interface for the external port. It lists no
client read or idle timeout settings there. The [JFrog upload
troubleshooting KB][server-jfrog-upload-tuning] also documents a Tomcat
`connectionTimeout` override, and its keep-alive example is for Apache HTTP
Server. Jira's search moved from REST v2 (HTTP 410) to
[REST v3][server-jira-search]. The `connectionTimeout` hits include the
historical [RTFACT-19116][server-jira-ui] report. A `keepAliveTimeout` search
returned no hits, and the `idle timeout` hit [RTFACT-25200][server-jira-idle]
describes intermediary or client timeouts while an active download waits.
The timeout rows are for runtime confirmation in P19
([#216](https://github.com/weaveplatform/artifactweave/issues/216)).

### Stopping a server

[JFrog recommends Router readiness for load balancers][stop-balancer] **[D]**.
The [health check article][stop-kb] **[KB]**, the [system.yaml reference][server-jfrog-yaml]
**[D]** and searches of [public Jira][server-jira-search] for “graceful shutdown”
and “readiness” do not establish the replies between a signal and exit.
`shared.script.serviceStartTimeout` controls startup.

The [7.161.26 OSS sources][stop-src] show the following service behavior
while stopping. The Router can affect which replies reach a client.

| Check | Service behavior in 7.161.26 | Evidence |
|---|---|---|
| Readiness | A fresh check requires a running server. A stopping server fails with the internal error “Artifactory is not running”. The service may return cached readiness. | **[S]** `ProbesServiceImpl.java` 114–129 and 289–297, `ReadinessStatusEnum.java` 13 |
| Ping | When reached, the handler can return 200 with healthy dependencies. It tests lockdown, offline state, storage and Access without a separate stop check. Ordinary requests can instead be refused with 503 while unready. | **[S]** `PingResource.java` 83–111, `ArtifactoryProbesFilter.java` 50–93 and `DelayedFilterBase.java` 94–99 |
| Liveness | The process can remain live at first. A server that never became ready or stays unready past the configured interval (60 s by default) can fail liveness. | **[S]** `ProbesServiceImpl.java` 58–65 and 132–156 |
| Transfer wait | The pre-stop hook polls for active transfers with a default 60 s bound and can answer 408 on timeout. This applies to the hook. A universal signal-to-exit deadline remains unconfirmed. | **[S]** `PreStopHookResource.java` 29–63, `GracefulShutdownServiceImpl.java` 28–44 and 88–105, `ConstantValues.java` 1813 |

The [distribution scripts][stop-base] invoke Tomcat shutdown, wait two seconds,
then poll for the process at one-second intervals. They send TERM at counter
10 and KILL at 25 if it remains (`app/bin/artifactory.sh` 264–281,
`artifactoryManage.sh` 143–158 and `artifactoryCommon.sh` 1400–1435) **[S]**.
The Helm chart's [Router pre-stop hook][stop-hook] waits while Artifactory
answers liveness. The [30 s chart setting][stop-value] becomes a
[40 s Pod termination grace period][stop-pod] **[S]**.

The exact client responses during shutdown and the equivalent 7.x drain
budget remain **[I]** for [#216](https://github.com/weaveplatform/artifactweave/issues/216).
Artifactweave deliberately withdraws readiness and ping immediately, keeps
liveness at 200 and continues ordinary service during its optional delay.
The [decision](decisions/0016-observability-and-health.md#decision) retains
the local 10 s drain and records the difference as
[DV-216](../implementation/deviations.md#operations).

[stop-balancer]: https://docs.jfrog.com/installation/docs/load-balancer
[stop-kb]: https://jfrog.com/help/r/artifactory-how-to-use-artifactory-health-check
[stop-src]: https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz
[stop-base]: https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-base.tar.gz
[stop-hook]: https://github.com/jfrog/charts/blob/f7bcaa191749b8986c252910681ff2f2161e0f94/stable/artifactory/values.yaml#L382-L385
[stop-value]: https://github.com/jfrog/charts/blob/f7bcaa191749b8986c252910681ff2f2161e0f94/stable/artifactory/values.yaml#L852
[stop-pod]: https://github.com/jfrog/charts/blob/f7bcaa191749b8986c252910681ff2f2161e0f94/stable/artifactory/templates/artifactory-statefulset.yaml#L126

[server-body-tomcat]: https://github.com/apache/tomcat/blob/11.0.25/webapps/docs/config/http.xml
[server-body-read]: https://github.com/apache/tomcat/blob/11.0.25/java/org/apache/tomcat/util/net/NioEndpoint.java#L1691-L1701
[server-body-source]: https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz
[server-body-helm]: https://github.com/jfrog/charts/blob/master/stable/artifactory/values.yaml
[server-body-proxy]: https://jfrog.com/help/r/how-do-i-solve-request-entity-too-large-response
[server-body-jira]: https://jfrog.atlassian.net/browse/RTFACT-27350
[server-dist]: https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-windows.zip
[server-jfrog-yaml]: https://docs.jfrog.com/installation/docs/artifactory-system-yaml
[server-jfrog-size]: https://jfrog.com/help/r/artifactory-how-to-resolve-large-request-header-errors-and-increase-limit
[server-jfrog-upload]: https://jfrog.com/help/r/artifactory-how-to-fix-s3-upload-acquire-timeouts-caused-by-stalled-client-uploads
[server-jfrog-upload-tuning]: https://jfrog.com/help/r/artifactory-failures-while-uploading-large-files-to-artifactory
[server-jira-search]: https://jfrog.atlassian.net/rest/api/3/search/jql
[server-jira-ui]: https://jfrog.atlassian.net/browse/RTFACT-19116
[server-jira-idle]: https://jfrog.atlassian.net/browse/RTFACT-25200
[server-tomcat]: https://github.com/apache/tomcat/blob/11.0.25/webapps/docs/config/http.xml#L433-L556
[server-tomcat-connection-timeout]: https://github.com/apache/tomcat/blob/11.0.25/java/org/apache/coyote/http11/Constants.java#L24-L28
[server-tomcat-read]: https://github.com/apache/tomcat/blob/11.0.25/java/org/apache/coyote/http11/Http11InputBuffer.java#L312-L325
[server-tomcat-keep-alive]: https://github.com/apache/tomcat/blob/11.0.25/java/org/apache/tomcat/util/net/AbstractEndpoint.java#L1242-L1258
[server-tomcat-request-cap]: https://github.com/apache/tomcat/blob/11.0.25/java/org/apache/tomcat/util/net/AbstractEndpoint.java#L1502-L1518
