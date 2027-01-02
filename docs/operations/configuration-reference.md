# Configuration reference

Status: current through P18. The strict app YAML schema in `internal/app/config` is the source
of truth and `artifactweave config validate` rejects unknown keys. A setting a later phase
plans is not accepted until that phase adds it.

SQLite and PostgreSQL are the current database choices. MySQL/database portability is
P34, multi-node availability is P35, and external KMS/Vault key sources are P38. Existing
cloud blob stores and mirrors do not establish HA or external master-key support. The
[capability roadmap](../implementation/capability-roadmap.md) assigns all planned settings
and integrations; a phase assignment does not make a key valid today.

artifactweave has three configuration layers (decision
[0009](../research/decisions/0009-configuration-as-code.md)):

1. **Application configuration** (`artifactweave.yaml`): how the process runs. Precedence
   is flag, then environment variable, then file.
2. **Platform configuration as code**: the Artifactory YAML descriptor format, applied
   with `artifactweave config apply <file>`, with `--bootstrap <file>` at start, or with
   `PATCH /artifactory/api/system/configuration`. This is where repositories, proxies,
   property sets, layouts, download redirect, base URL, garbage collection, trash can,
   storage quota, mail, backup, system message and baseline security and LDAP settings
   live. The sections it applies are listed below; others belong to their product phases.
3. **The REST APIs**, including the JFrog Terraform providers.

## Application configuration keys

| Key | Flag | Env | Default | Meaning |
|---|---|---|---|---|
| `api.enabled` | | `ARTIFACTWEAVE_API_ENABLED` | `true` | Enable incoming request budgets; restrictions and health recovery remain available. |
| `api.authentication_per_minute` | | `ARTIFACTWEAVE_API_AUTHENTICATION_PER_MINUTE` | `120000` | Shared pre-authentication request allowance. |
| `api.global_per_minute` | | `ARTIFACTWEAVE_API_GLOBAL_PER_MINUTE` | `60000` | Shared authenticated/anonymous request allowance. |
| `api.principal_per_minute` | | `ARTIFACTWEAVE_API_PRINCIPAL_PER_MINUTE` | `6000` | Allowance per verified principal; unbound capabilities use the anonymous bucket. |
| `api.project_per_minute` | | `ARTIFACTWEAVE_API_PROJECT_PER_MINUTE` | `12000` | Allowance per resolved project. |
| `api.repository_per_minute` | | `ARTIFACTWEAVE_API_REPOSITORY_PER_MINUTE` | `12000` | Allowance per existing visible repository. |
| `api.expensive_per_minute` | | `ARTIFACTWEAVE_API_EXPENSIVE_PER_MINUTE` | `6000` | Shared expensive-operation allowance. |
| `api.expensive_principal_per_minute` | | `ARTIFACTWEAVE_API_EXPENSIVE_PRINCIPAL_PER_MINUTE` | `1500` | Expensive-operation allowance per principal. |
| `api.max_concurrent` | | `ARTIFACTWEAVE_API_MAX_CONCURRENT` | `128` | Maximum simultaneous HTTP requests per process, including authentication; no waiting queue. |
| `api.expensive_concurrent` | | `ARTIFACTWEAVE_API_EXPENSIVE_CONCURRENT` | `32` | Maximum simultaneous expensive HTTP operations per process. |
| `api.expensive_principal_concurrent` | | `ARTIFACTWEAVE_API_EXPENSIVE_PRINCIPAL_CONCURRENT` | `16` | Maximum simultaneous expensive HTTP operations per principal per process. |
| `api.max_keys` | | `ARTIFACTWEAVE_API_MAX_KEYS` | `16384` | Maximum retained shared rate counters; 16–65536. Exhaustion returns 503 after bounded cleanup. |
| `api.budget_timeout` | | `ARTIFACTWEAVE_API_BUDGET_TIMEOUT` | `500ms` | Metadata admission deadline; 1ms–5s. Failure returns 503 without bypassing enforcement. |
| `api.expensive_timeout` | | `ARTIFACTWEAVE_API_EXPENSIVE_TIMEOUT` | `2m` | Expensive request context deadline; 1s–1h. Permits are retained until work returns. |
| `listen` | `--listen` | `ARTIFACTWEAVE_LISTEN` | `:8081` | HTTP listen address |
| `base_url` | `--base-url` | `ARTIFACTWEAVE_BASE_URL` | derived from the request | Public base URL used in embedded links when no override header is present |
| `data_dir` | `--data-dir` | `ARTIFACTWEAVE_DATA_DIR` | `./data` | Default root for the SQLite database, filesystem blobs and generated first-start admin password |
| `server.body_timeout` | | `ARTIFACTWEAVE_SERVER_BODY_TIMEOUT` | `5m` | Time from the first read to receive a bounded request body, `1s`–`1h`. Management JSON requests that time out receive 408 and the connection closes. Individual protocols can return their own read errors. Artifact content uploads and downloads have no such deadline. This protective default replaces the unlimited wait in earlier releases. Set `0s` to disable it. [Research](../research/06-system-configuration-and-descriptor.md#server-limits-and-lifecycle) |
| `server.read_header_timeout` | | `ARTIFACTWEAVE_SERVER_READ_HEADER_TIMEOUT` | `10s` | Time allowed to read HTTP request headers, `1s`–`5m`. [Client behavior](monitoring.md#limits-an-operator-will-see) · [7.x research](../research/06-system-configuration-and-descriptor.md#server-limits-and-lifecycle) |
| `server.idle_timeout` | | `ARTIFACTWEAVE_SERVER_IDLE_TIMEOUT` | `0s` | Idle keep-alive deadline. Accepts `0s` to disable the deadline, or `1s`–`24h`. [Client behavior](monitoring.md#limits-an-operator-will-see) · [7.x research](../research/06-system-configuration-and-descriptor.md#server-limits-and-lifecycle) |
| `server.max_header_bytes` | | `ARTIFACTWEAVE_SERVER_MAX_HEADER_BYTES` | `1MiB` | Maximum request header bytes including the request line, `8KiB`–`16MiB`. [Client behavior](monitoring.md#limits-an-operator-will-see) · [7.x research](../research/06-system-configuration-and-descriptor.md#server-limits-and-lifecycle) |
| `server.management_body_limit` | | `ARTIFACTWEAVE_SERVER_MANAGEMENT_BODY_LIMIT` | `64MiB` | Cap for management request bodies, `1MiB`–`1GiB`. [Client behavior](monitoring.md#limits-an-operator-will-see) · [7.x research](../research/06-system-configuration-and-descriptor.md#server-limits-and-lifecycle) |
| `server.drain_timeout` | | `ARTIFACTWEAVE_SERVER_DRAIN_TIMEOUT` | `10s` | Time for in-flight requests after closing the listener, `1s`–`1h`. The same budget applies again during runtime cleanup. [Shutdown and draining](monitoring.md#shutdown-and-draining) |
| `server.shutdown_delay` | | `ARTIFACTWEAVE_SERVER_SHUTDOWN_DELAY` | `0s` | Time for the load balancer to observe readiness withdrawal before the listener closes, `0s`–`5m`. [Shutdown and draining](monitoring.md#shutdown-and-draining) · [JFrog chart research](../research/06-system-configuration-and-descriptor.md#server-limits-and-lifecycle) |
| `compat.artifactory_version` | | `ARTIFACTWEAVE_COMPAT_ARTIFACTORY_VERSION` | `7.155.0` | Version string reported to clients (decision 0005) |
| `database.driver` | | `ARTIFACTWEAVE_DATABASE_DRIVER` | `sqlite` | `sqlite` or `postgres` |
| `database.dsn` | | `ARTIFACTWEAVE_DATABASE_DSN` | `<data_dir>/artifactweave.db` | SQLite file path (an optional `file:` prefix is ignored) or PostgreSQL connection URL |
| `database.max_open_conns` | | `ARTIFACTWEAVE_DATABASE_MAX_OPEN_CONNS` | `25` | Most PostgreSQL connections one process opens; at least 1. Past it a statement waits for a connection within its request's deadline instead of opening one the server refuses. See [Sizing the PostgreSQL pool](#sizing-the-postgresql-pool). SQLite ignores it |
| `database.max_idle_conns` | | `ARTIFACTWEAVE_DATABASE_MAX_IDLE_CONNS` | `25` | PostgreSQL connections the server keeps open, so that a request does not wait for a sign-in; at least 1. It opens them in the background once the first one works, and replaces those that break or expire. A value above `max_open_conns` is lowered to it. Commands such as `migrate` open connections only as they need them. SQLite ignores it |
| `database.conn_max_lifetime` | | `ARTIFACTWEAVE_DATABASE_CONN_MAX_LIFETIME` | `0s` (keep) | Closes a PostgreSQL connection this old, for example behind a pooler or a failover DNS name; not negative. One in use closes when it is returned. Connections opened together also expire together, and the server opens their replacements in the background, two at a time. SQLite ignores it |
| `database.conn_max_idle_time` | | `ARTIFACTWEAVE_DATABASE_CONN_MAX_IDLE_TIME` | `5m` | Closes a PostgreSQL connection idle this long while more than `max_idle_conns` are open, so a quiet replica hands back what a burst added. It can close some below that number too, which are opened again at once in the background; no effect at the defaults, where the two limits are equal; `0s` keeps them; not negative. SQLite ignores it |
| `blob.backend` | | `ARTIFACTWEAVE_BLOB_BACKEND` | `fs` | `fs`, `s3`, `gcs`, `azure` or `mirror` (decisions [0027](../research/decisions/0027-cloud-blob-backends.md) and [0028](../research/decisions/0028-blob-mirroring.md)) |
| `blob.fs.root` | | `ARTIFACTWEAVE_BLOB_FS_ROOT` | `<data_dir>/blobs` | Local blob directory |
| `blob.s3.bucket`, `prefix`, `endpoint`, `region`, `path_style` | | `ARTIFACTWEAVE_BLOB_S3_*`; credentials `AWS_*` | | S3-compatible store; `bucket` required |
| `blob.gcs.bucket`, `prefix`, `endpoint` | | `ARTIFACTWEAVE_BLOB_GCS_*` | | Google Cloud Storage; `bucket` required; `endpoint` only for emulators |
| `blob.gcs.credentials_file` | | `ARTIFACTWEAVE_BLOB_GCS_CREDENTIALS_FILE` | Application Default Credentials | Service-account key file; empty uses ADC, which covers GKE Workload Identity |
| `blob.gcs.google_access_id` | | | from the credentials | Service account that signs download URLs when the credentials do not name one |
| `blob.gcs.part_size` | | | `16MiB` | Upload part size; a multiple of `256KiB`, at least `1MiB` |
| `blob.gcs.cdn.cloud_cdn.domain`, `key_name`, `key_file` | | `ARTIFACTWEAVE_BLOB_GCS_CDN_CLOUD_CDN_*` | unset | A Cloud CDN backend bucket in front of the bucket (decision [0029](../research/decisions/0029-cdn-delivery-and-download-redirect.md)). A repository with `cdnRedirect` or `downloadRedirect` then answers downloads with a 302 to a signed URL on `domain`, unless the client sends `X-JFrog-Download-Redirect-To: S3` or `None`. `domain` is the load balancer's host, or an `http://` URL for a test edge; `key_name` is the key's name on the backend bucket (1 to 63 lowercase letters, digits or hyphens, starting with a letter); `key_file` holds the 128-bit key, base64url, as `gcloud compute backend-buckets add-signed-url-key` reads it, read and checked at start. All three are required together. The server refuses to start when `domain` is the `base_url` host or a subdomain of it: use a sibling host. Cloud CDN does not refuse unsigned requests itself, so the bucket must be private, readable only by the `cloud-cdn-fill` service account. Allowed under `blob` and `blob.stores.<name>`, refused under `cold_blob` |
| `blob.gcs.cdn.cloud_cdn.path_prefix` | | | empty | The path inside the bucket that the load balancer serves at its root, when that is not the bucket root. It must contain `blob.gcs.prefix`, or the store refuses to start |
| `blob.azure.account`, `endpoint`, `container`, `prefix` | | `ARTIFACTWEAVE_BLOB_AZURE_*` | endpoint `https://<account>.blob.core.windows.net/` | Azure Blob Storage; `container` and an account or endpoint required |
| `blob.azure.credential` | | `ARTIFACTWEAVE_BLOB_AZURE_CREDENTIAL` | from the secrets set | `shared_key`, `sas`, `connection_string`, `default` (the Azure SDK chain), `managed_identity` or `workload_identity`; empty picks the kind of the secret that is set, else `default` |
| `blob.azure.account_key`, `sas_token`, `connection_string` | | `ARTIFACTWEAVE_BLOB_AZURE_ACCOUNT_KEY` and so on | | Secrets: set them in the environment rather than the file; redacted from every summary |
| `blob.azure.managed_identity_client_id` | | | | User-assigned managed identity |
| `blob.azure.part_size`, `copy_range_size`, `concurrency` | | | `8MiB`, `4000MiB`, `8` | Block size (at most `4000MiB`), the range of each server-side copy call, and how many copy calls run at once |
| `master_key` | | `ARTIFACTWEAVE_MASTER_KEY` | required | Key for sealed columns and encrypted Terraform backend state blobs (decisions 0017 and 0041): 32 bytes or more, base64 or raw, optionally prefixed with its version as `vN:` (no prefix means version 1) |
| `master_key_previous` | | `ARTIFACTWEAVE_MASTER_KEY_PREVIOUS` | unset | The key being rotated away from, kept until `artifactweave keys rotate` has re-sealed every value (see below) |
| `bootstrap.admin_password` | | `ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD` | generated | The seeded `admin` password, read on first start only. When unset, a random password is written to `<data_dir>/initial-admin-password` (mode 0600 on Unix) and the log names the file, never the password |
| `bootstrap.descriptor` | `--bootstrap` (on `serve`) | `ARTIFACTWEAVE_BOOTSTRAP_DESCRIPTOR` | | Descriptor YAML applied once, after the first start's principals; see [Configuration as code](#configuration-as-code) |
| `docker.subdomain_match` | | `ARTIFACTWEAVE_DOCKER_SUBDOMAIN_MATCH` | off | Adds the Docker subdomain access method to repository-path routing: a request whose host is `<repo>.<base_url host>`, where `<repo>` is a Docker, OCI or Helm OCI repository, addresses that repository ([reverse proxy](reverse-proxy.md#docker)). Needs `base_url`; the server refuses to start without it |
| `huggingface.xet_enabled` | | `ARTIFACTWEAVE_HUGGINGFACE_XET_ENABLED` | `false` | Enables native Hugging Face Xet CAS uploads, reconstruction and chunk downloads. Existing Hub and Git LFS operations remain available. Remote Xet derivation requires a persistent verified P9 artifact; no-store sources use ordinary Hub HTTP downloads ([client guide](../testing/huggingface.md)) |
| `remote.allowed_private_origins` | | `ARTIFACTWEAVE_REMOTE_ALLOWED_PRIVATE_ORIGINS` | empty | Exact `http(s)://host[:port]` origins, comma-separated in the environment or a YAML list, that this node's shared outbound transport may contact on private addresses for remote sources and single replication. Each origin is an operator-granted network permit; repository source URL patterns and per-format checks still apply, and replication stays on its configured target origin. Used by CocoaPods HTTP archive redirects to a distinct private host ([client guide](../testing/cocoapods.md)) |
| `log.level`, `log.format` | `--log-level`, `--log-format` | `ARTIFACTWEAVE_LOG_LEVEL`, `ARTIFACTWEAVE_LOG_FORMAT` | `info`, `json` | slog settings |
| `gc.grace_period` | | `ARTIFACTWEAVE_GC_GRACE_PERIOD` | `1h` | For indexed hot blobs with no references, age is measured from creation. For unindexed hot bytes, age is measured from the collector's first observation. It must outlast the slowest upload, because content is written before the reference that keeps it. The descriptor's `gcConfig.cronExp` schedules passes every four hours by default. `POST /api/system/storage/gc` runs a pass at any time (decision [0010](../research/decisions/0010-retention-trash-and-gc.md)). See [the backup procedure and garbage-collection window](backup-restore.md#the-garbage-collection-window). |
| `work.workers` | | `ARTIFACTWEAVE_WORK_WORKERS` | `4` | How many items of the persistent work queue run at once on this node (decision [0033](../research/decisions/0033-persistent-work-queue.md)). The queue runs derived work, such as package metadata, after the change that needs it |
| `work.lease` | | `ARTIFACTWEAVE_WORK_LEASE` | `2m` | How long a run holds its work item before another node may take it over; a running item's lease is renewed every half lease. At least `1s` |
| `work.max_attempts` | | `ARTIFACTWEAVE_WORK_MAX_ATTEMPTS` | `10` | How many runs a work item gets before it is parked. Retries wait from one second, doubling, up to ten minutes; a parked item runs again when its work is next asked for |
| `federation.outbox_retention` | | `ARTIFACTWEAVE_FEDERATION_OUTBOX_RETENTION` | `168h` | How long this instance keeps an outbox entry for a paired peer that has not acknowledged it (decision [0021](../research/decisions/0021-peer-trust-and-sync-protocol.md#decision)). Entries every peer has acknowledged go sooner; a peer whose position the window passes is flagged for a full sync, and its next pull answers 410. At least `1m` ([#1928](https://github.com/weaveplatform/artifactweave/issues/1928)) |
| `federation.future_event_allowance` | | `ARTIFACTWEAVE_FEDERATION_FUTURE_EVENT_ALLOWANCE` | `5m` | Maximum time a remote event or snapshot stamp may lead this receiver's wall clock. Use a Go duration such as `30s`, from `1ms` through `2562047h47m16.854775807s` inclusive. The signature freshness window stays fixed. See [Recovering from a future event](#recovering-from-a-future-event). |
| `distribution.edge_role` | | `ARTIFACTWEAVE_DISTRIBUTION_EDGE_ROLE` | `false` | Whether this instance is an edge for release bundle distribution. This setting is the authority: the instance reports it, with the three keys below, to every instance it is paired with for `distribution` (peer protocol 1.2), at pairing and in each signed status read, and the source records the report; no operation on a source sets a peer's role or location ([decision 0023](../research/decisions/0023-release-bundles-and-distribution.md#decision), [#2084](https://github.com/weaveplatform/artifactweave/issues/2084)). A source lists as edges only the peers paired for `distribution` whose last report has it on. On, the instance follows JFrog Edge's restrictions ([#2094](https://github.com/weaveplatform/artifactweave/issues/2094)): it creates `artifactory-edge-uploads` at start and with each configuration patch that saves repositories, and refuses its delete with 403; a client's write into any other local or federated repository answers 403, while a release bundle's content is placed in any repository; creating a remote that is not a Smart Remote (`contentSynchronisation.enabled`), or updating one, answers 400, and so do creating a federated repository, converting one, and creating or updating a replication. Turning the role on never stops the instance from starting: a remote that is not smart, a replication and a federated repository it already holds stay stored, are logged at start and are blocked at use (a request through the remote answers 403, the replication does not run, the federated repository neither sends nor applies changes) |
| `distribution.site_name` | | `ARTIFACTWEAVE_DISTRIBUTION_SITE_NAME` | the instance id | The site name this instance reports at `distribution` pairing and in its status reads; distribution rules match it with `site_name`. The Grid JPD and topology views name the instance by it, its own views as well as its peers' ([#2111](https://github.com/weaveplatform/artifactweave/issues/2111)). At most 255 bytes (decision 0023) |
| `distribution.city_name` | | `ARTIFACTWEAVE_DISTRIBUTION_CITY_NAME` | unset | The city this instance reports alongside `distribution.site_name`; distribution rules match it with `city_name`, and the Grid views show it as the instance's `location.city_name`. At most 255 bytes (decision 0023) |
| `distribution.country_code` | | `ARTIFACTWEAVE_DISTRIBUTION_COUNTRY_CODE` | unset | The officially assigned ISO 3166-1 alpha-2 country code this instance reports alongside `distribution.site_name`, kept in upper case whatever case it is given in; distribution rules match it with `country_codes`, and the Grid views show it as the instance's `location.country_code`. Any other value, `UK` or `EU` among them, refuses start naming the key (decision 0023) |
| `distribution.import_dir` | | `ARTIFACTWEAVE_DISTRIBUTION_IMPORT_DIR` | `<data_dir>/import` | The release bundle import directory. `POST /distribution/api/release/import?file_name=` and `POST /artifactory/api/release/import?file_name=` read an archive by its plain file name from here and never from outside it: a name with a path separator, `..`, an absolute path, a NUL byte, or a link leading out of the directory answers 400. An archive sent as the body of the Artifactory import is spooled here and removed when the import ends, and an archive the Artifactory import completes from is removed. Start creates the directory and refuses, naming the key, when it cannot be created or listed. Release bundle exports are written to `<data_dir>/export/release_bundles` as `<name>-<version>.zip` **[I]**, a directory start also creates ([decision 0023](../research/decisions/0023-release-bundles-and-distribution.md#decision), [#2098](https://github.com/weaveplatform/artifactweave/issues/2098), [P15 qualification](../implementation/plan.md#p15-qualification-record)) |
| `federation.peer_probe_interval` | | `ARTIFACTWEAVE_FEDERATION_PEER_PROBE_INTERVAL` | `5m0s` | How often this instance reads every paired peer's signed status (decision [0021](../research/decisions/0021-peer-trust-and-sync-protocol.md#decision)). A verified answer records the peer as seen and includes clock skew. A peer unseen for two intervals is `OFFLINE`. A peer whose answers no longer verify, or that refuses this instance's signature, is `UNAUTHORIZED`. One node of a cluster reads each peer per interval. At least `1s` ([#1949](https://github.com/weaveplatform/artifactweave/issues/1949)) |
| `xz.dictionary_budget` | | `ARTIFACTWEAVE_XZ_DICTIONARY_BUDGET` | `1GiB` | Most memory that the LZMA2 dictionaries of this node's xz decodes hold at once. It covers Nix NARs and channel tarballs, Debian packages and indexes, CRAN `.tar.xz` source packages, p2 `.xml.xz` metadata and Terraform `.tar.xz` and `.xz` remote modules, read on a deploy, on a remote's fetch or by the work queue. Each dictionary is what its block header names, at most 1.5 GiB, lowered to what the format reads, and is allocated and counted as it fills, from 64 KiB, so a short file holds 64 KiB whatever its header names ([#1413](https://github.com/weaveplatform/artifactweave/issues/1413)). A decode whose dictionary does not fit, as it starts or as it grows, waits until other decodes give theirs back, and is never refused, so no answer changes: Artifactory decodes xz with no such limit. A dictionary larger than the budget decodes alone, once no other decode holds any, and when every decode that holds part of the budget waits to grow, the one that has waited longest grows alone past it. `0` turns the budget off ([#1354](https://github.com/weaveplatform/artifactweave/issues/1354)) |
| `virtual.metadata_cache.max_entries` | | `ARTIFACTWEAVE_VIRTUAL_METADATA_CACHE_MAX_ENTRIES` | `10000` | Most merged virtual repository metadata documents this node keeps in memory, each for its virtual repository's `virtualRetrievalCachePeriodSecs` (decision [0008](../research/decisions/0008-virtual-repositories.md), R8). When the cache is full the least recently used document is dropped and is merged again on its next request. Artifactory keeps this metadata in each virtual repository's storage with no such bound. At least `1` ([#1543](https://github.com/weaveplatform/artifactweave/issues/1543)) |
| `virtual.metadata_cache.max_size` | | `ARTIFACTWEAVE_VIRTUAL_METADATA_CACHE_MAX_SIZE` | `256MiB` | Most bytes those documents hold, headers included. A document larger than this is merged on every request rather than kept. More than zero |
| `metrics.enabled` | | `ARTIFACTWEAVE_METRICS_ENABLED` | `true` | Enable metric collection. [Authorization and disabled responses](monitoring.md#metrics-endpoints). |
| `metrics.collect_interval` | | `ARTIFACTWEAVE_METRICS_COLLECT_INTERVAL` | `1m0s` | Refresh interval for background metric samplers, including storage and Worker definitions. Minimum `1s`. [Metric families](monitoring.md#metric-families). |
| `outbound_tls.crl_files` | `--outbound_tls.crl_files` | `ARTIFACTWEAVE_OUTBOUND_TLS_CRL_FILES` | `[]` | Local PEM or DER files containing complete, direct CRLs. Empty disables revocation checking. Environment and flag values are comma-separated paths. [Certificate revocation lists](#certificate-revocation-lists). |
| `outbound_tls.crl_issuer_files` | `--outbound_tls.crl_issuer_files` | `ARTIFACTWEAVE_OUTBOUND_TLS_CRL_ISSUER_FILES` | `[]` | Local PEM or DER CA certificates that sign the configured lists. Each issuer must have a list. Environment and flag values are comma-separated paths. [Certificate revocation lists](#certificate-revocation-lists). |
| `http_sso.trusted_proxies` | `--http_sso.trusted_proxies` | `ARTIFACTWEAVE_HTTP_SSO_TRUSTED_PROXIES` | `[]` | CIDR prefixes (or bare addresses) of the reverse proxies trusted to assert the HTTP SSO user; an artifactweave choice, as 7.x has no such setting. **Empty means no peer is trusted.** Environment and flag values are comma-separated. A bare address is a /32 or /128, an IPv4-mapped IPv6 prefix such as `::ffff:10.0.0.0/104` is read as its IPv4 form, and host bits are masked. Refused at load: `/0`, zones, duplicates after normalisation, an IPv4-mapped prefix shorter than `/96`, and anything that is not an address or prefix. Only a request whose TCP peer is in the list may sign in the user its `remote_user_request_variable` header names, never from `X-Forwarded-For`; enabling HTTP SSO (`/access/api/v1/httpsso`) answers 400 while it is empty. Read at start-up. [Reverse proxy](reverse-proxy.md#http-sso). |
| `workers.timeout` | | `ARTIFACTWEAVE_WORKERS_TIMEOUT` | `20s` | Wall-clock limit of one worker execution, the calls it awaits included, counted from its start on a helper: time queued for one is not counted **[I]** ([decision 0026](../research/decisions/0026-workers-runtime.md#decision), Limits and defaults). More than zero |
| `workers.call_timeout` | | `ARTIFACTWEAVE_WORKERS_CALL_TIMEOUT` | `5s` | Wall-clock limit of one call a worker makes (7.x `callTimeMillis`). More than zero |
| `workers.memory_limit` | | `ARTIFACTWEAVE_WORKERS_MEMORY_LIMIT` | `64MiB` | Heap one execution may grow by; the helper is interrupted above it and killed at twice it (7.x `memoryMB`). At least `8MiB` |
| `workers.cpu_limit` | | `ARTIFACTWEAVE_WORKERS_CPU_LIMIT` | `1s` | CPU time one execution may use (7.x `cpuTimeMillis`). More than zero |
| `workers.max_call_depth` | | `ARTIFACTWEAVE_WORKERS_MAX_CALL_DEPTH` | `5` | How many worker executions one chain may nest, a worker that runs another counting one level; a deeper one is not run. 7.x's `maxCallDepth`, "maximum call depth allowed for a single worker", defaults to 5; applying it to nested executions is **[I]** ([#2253](https://github.com/weaveplatform/artifactweave/issues/2253)). A run past it, or of a worker already on the chain, returns proceed with a WARN naming the chain, so the outer execution goes on. More than zero |
| `workers.payload_limit` | | `ARTIFACTWEAVE_WORKERS_PAYLOAD_LIMIT` | `100KiB` | Size of the JSON an execution takes in and of the result it gives back (7.x `jsonPayloadLimitKB`). More than zero |
| `workers.source_limit` | | `ARTIFACTWEAVE_WORKERS_SOURCE_LIMIT` | `100000` | Characters of worker source accepted when a worker is saved (7.x `maxCodeChars`); `GET /worker/api/v1/options` reports it as `edition.maxCodeChars`. More than zero |
| `workers.hosts` | | `ARTIFACTWEAVE_WORKERS_HOSTS` | `min(4, GOMAXPROCS)` | Helper processes that run executions, each one at a time. More than zero |
| `workers.queue_timeout` | | `ARTIFACTWEAVE_WORKERS_QUEUE_TIMEOUT` | `30s` | How long an execution may wait for a free helper before it fails with `WORKER_QUEUE_TIMEOUT`. More than zero |
| `workers.host_recycle_after` | | `ARTIFACTWEAVE_WORKERS_HOST_RECYCLE_AFTER` | `1000` | Executions after which a helper is replaced. More than zero |
| `workers.http_allow_list` | | `ARTIFACTWEAVE_WORKERS_HTTP_ALLOW_LIST` | empty | Hosts a worker's `clients.axios` may reach, comma-separated in the environment; empty reaches none. Each entry is `host` (any port), `host:port`, `*.domain` (its subdomains, not the domain itself) or an exact origin `scheme://host[:port]`, the only form that may resolve to a private (RFC 1918) address. Names match case-insensitively. A path, a query, a user or any other wildcard refuses start naming the key. Loopback, link-local and cloud-metadata addresses, and this instance's `base_url`, are always refused ([decision 0026](../research/decisions/0026-workers-runtime.md#decision), [workers](workers.md#the-context-object)) |
| `workers.history_enabled` | | `ARTIFACTWEAVE_WORKERS_HISTORY_ENABLED` | off | Records worker executions in the execution history, as `worker.execution.history.enabled` does in 7.x, which is also off by default. Set it to `true` (or the variable to `true`) to record every failed execution, every execution of a worker with `debug` and the test runs that ask for it; off, nothing is recorded ([decision 0026](../research/decisions/0026-workers-runtime.md#decision), [#2253](https://github.com/weaveplatform/artifactweave/issues/2253)) |
| `workers.history_max_age` | | `ARTIFACTWEAVE_WORKERS_HISTORY_MAX_AGE` | `360h` | How long a recorded execution is kept (7.x `ttl`, 15 days); older ones are pruned every minute. More than zero |
| `workers.history_max_entries` | | `ARTIFACTWEAVE_WORKERS_HISTORY_MAX_ENTRIES` | `100` | Recorded executions each worker keeps, the newest (7.x `maxTrimLength`). More than zero |
| `workers.history_max_entry_size` | | `ARTIFACTWEAVE_WORKERS_HISTORY_MAX_ENTRY_SIZE` | `130KiB` | Largest recorded execution: a larger one is cut, its logs first, then its result, then its payload, and marked truncated (7.x `maxEntrySizeKb`). More than zero |
| `webhooks.retry_count` | | `ARTIFACTWEAVE_WEBHOOKS_RETRY_COUNT` | `5` | Tries a webhook event gets, the first included, as 7.x `event.webhooks.retryCount`. Only a request that could not be sent or a 5xx answer is tried again ([decision 0011](../research/decisions/0011-webhooks.md#decision)). At least `1` |
| `webhooks.retry_wait` | | `ARTIFACTWEAVE_WEBHOOKS_RETRY_WAIT` | `10s` | Fixed wait between two tries of one event (7.x `retryWaitMillis`). A subscription sends its events in order, so a failing receiver delays only its own subscription. More than zero |
| `webhooks.timeout` | | `ARTIFACTWEAVE_WEBHOOKS_TIMEOUT` | `30s` | Limit of one try: connecting, sending and reading the answer (7.x `timeoutMillis`). Redirects are never followed ([DV-219](../implementation/deviations.md#api-behaviour)). More than zero |
| `webhooks.allow_private_targets` | | `ARTIFACTWEAVE_WEBHOOKS_ALLOW_PRIVATE_TARGETS` | off | Lets webhooks reach loopback, private (RFC 1918), link-local and IPv6 unique local addresses, which are refused by default as 7.x `event.security.blacklist.enabled: true` refuses them. A refused target is not tried again |
| `webhooks.troubleshooting_enabled` | | `ARTIFACTWEAVE_WEBHOOKS_TROUBLESHOOTING_ENABLED` | off | Keeps a record of each failed webhook event, and of every event of a subscription with `debug`, for `GET /event/api/v1/troubleshooting`. Off by default, as a self-managed 7.x ships `event.webhooks.troubleshooting.enabled: false` ([system YAML](https://docs.jfrog.com/installation/docs/artifactory-system-yaml.md)). Off, no record is kept and every troubleshooting read answers 200 with no record and ends **[I]**; turning it off does not show records kept before |
| `maven.snapshot_cleanup_interval` | | `ARTIFACTWEAVE_MAVEN_SNAPSHOT_CLEANUP_INTERVAL` | `5m` | How often each node deletes the unique snapshot builds over a Maven, Gradle, Ivy or SBT repository's `maxUniqueSnapshots`, for the packages local deploys or remote cache admissions have marked in the work queue; Artifactory 7.x's interval. npm repositories ignore `maxUniqueSnapshots` (decision [0034](../research/decisions/0034-npm.md#maxuniquesnapshots)). At least `1s` (decision [0036](../research/decisions/0036-maven.md#decision)) |
| `maven.metadata_version3_enabled` | | `ARTIFACTWEAVE_MAVEN_METADATA_VERSION3_ENABLED` | `true` | Include snapshotVersions in merged virtual snapshot metadata for Maven 3 capable clients. Ivy and Java user agents receive legacy metadata. Matches `mvn.metadata.version3.enabled` (decision [0036](../research/decisions/0036-maven.md)). |
| `npm.merge_dist_tags_by_version` | | `ARTIFACTWEAVE_NPM_MERGE_DIST_TAGS_BY_VERSION` | off | Merge virtual npm custom dist-tags by highest SemVer across members; the default takes the first member's tag. Independent of `npm.tag_latest_by_publish`. Mirrors 7.75.3's global `artifactory.npm.merge.latest.dist.tag.base.strategy.enabled` (decision [0034](../research/decisions/0034-npm.md#virtual-reads)) |
| `npm.external_dependencies_versioning` | | `ARTIFACTWEAVE_NPM_EXTERNAL_DEPENDENCIES_VERSIONING` | `false` | Use the URL's version hint when naming cached external dependencies for virtual npm repositories. A versionless URL keeps its filename. [Virtual npm repositories](npm-remote.md#virtual-repositories). |
| `npm.enforce_path` | | `ARTIFACTWEAVE_NPM_ENFORCE_PATH` | off | Refuses, in every npm local repository, the upload of a package tarball (`.tgz` with a readable `package.json`) whose file name is not the `<name>-<version>.tgz` its `package.json` gives, scope included for a scoped package, with 400. It checks REST deploys, checksum deploys, archive entries and `npm publish`, which always passes; files stored before it was turned on stay, and a copy or move is not checked. Artifactory's global `artifactory.npm.enforce.path`, off by default there too (decision [0034](../research/decisions/0034-npm.md#strict-layout-conversion-and-reindex)) |
| `native_login.enabled` | | `ARTIFACTWEAVE_NATIVE_LOGIN_ENABLED` | off | Enables the no-JavaScript shared npm/Terraform approval page. Requires a canonical origin; default-off preserves legacy npm and Terraform pasted-token login. Restart cancels pending approvals ([decision 0019](../research/decisions/0019-human-authentication-tiers.md#native-approval-contract-262)). |
| `native_login.origin` | | `ARTIFACTWEAVE_NATIVE_LOGIN_ORIGIN` | empty | Explicit canonical HTTPS origin for browser/token URLs; HTTP only on loopback. Lower-case ASCII DNS/punycode or canonical IP; no path, userinfo, query, fragment, default or zero-padded port. Host/Forwarded/override headers never choose it. Required when enabled. |
| `native_login.session_idle` | | `ARTIFACTWEAVE_NATIVE_LOGIN_SESSION_IDLE` | `30m` | How long a browser SSO session (`aw_sso_session`) may go unused before the approval page asks for sign-in at the identity provider again; more than zero and no more than `native_login.session_lifetime`. An artifactweave choice: 7.x documents none ([research 44, XR-11](../research/44-external-identity-sessions-mfa.md#browser-sso-sessions-and-logout)). |
| `native_login.session_lifetime` | | `ARTIFACTWEAVE_NATIVE_LOGIN_SESSION_LIFETIME` | `8h` | Absolute lifetime of a browser SSO session from its sign-in, however often it is used; more than zero. Restart ends every session; issued tokens are unaffected. |
| `scim.sign_in_provider` | | `ARTIFACTWEAVE_SCIM_SIGN_IN_PROVIDER` | empty | The one provider that may sign a user created through SCIM in for the first time: `ldap`, `saml:<name>`, `oauth:<name>`, `crowd:default` or `httpsso:default`. Empty designates none, so no such user can sign in until it is set; every refusal logs the warning `provisioned user refused before first sign-in`. Any other value refuses the start. Read at start: a change needs a restart. The provider is not checked to exist or be enabled. Users created any other way are unaffected ([research 45](../research/45-scim-provisioning.md#first-sign-in-of-a-provisioned-user), DV-221). |
| `evidence.trusted_root_file` | `--evidence.trusted_root_file` | `ARTIFACTWEAVE_EVIDENCE_TRUSTED_ROOT_FILE` | empty | Path of the file of Sigstore trusted roots that certificate-signed evidence bundles are verified against: one trusted root JSON document, or several with one on each line, as `gh attestation trusted-root` prints them. Empty configures no root, and then no certificate-signed bundle verifies. A root alone verifies none either: `evidence.trusted_signers` names the signers that are trusted. The file is read once, at start: to change or refresh a root, replace the file and restart. The server never fetches a root and makes no outbound call to check a signature. A file that is missing, empty or invalid refuses the start with an error naming this key and the line of the faulty root; so does a root that names no certificate authority, or neither a transparency log nor a timestamp authority. `config validate` does not open the file. Each root is applied alone: one that lists transparency logs demands a log entry, one that lists certificate transparency logs demands a certificate timestamp, and every root demands proof of the signing time ([research 46](../research/46-evidence.md#sigstore-bundles)). |
| `evidence.trusted_signers` | `--evidence.trusted_signers` | `ARTIFACTWEAVE_EVIDENCE_TRUSTED_SIGNERS` | empty | The signers whose certificate-signed evidence bundles are verified: a list of rules, each with a `name`, the `issuer` of the signer's OIDC token and either `subject`, compared exactly with the subject alternative name of the signing certificate, or `subject_regexp`, an RE2 expression that must match the whole of it. A YAML list in the file; the flag and the environment variable take the same rules as one JSON array, such as `[{"name":"release","issuer":"https://oidc.ci.example","subject":"https://git.example/acme/app/.github/workflows/release.yml@refs/heads/main"}]`. A later source replaces the whole list, and `[]` empties it. A bundle that `evidence.trusted_root_file` verifies is stored with `verified: true` when a rule matches its signer, and the first rule that matches is recorded with it; with no matching rule it is stored with `verified: false`. Empty trusts no signer. Refused at start, with an error that names the rule or its position: a member other than these four, a missing or repeated `name`, a missing `issuer`, both or neither of `subject` and `subject_regexp`, an expression RE2 does not accept, and any rule while `evidence.trusted_root_file` is empty. Read at start: a change needs a restart, and changes no evidence already stored. Bundles signed with a key are judged by the trusted key their hint names, not by these rules ([research 46](../research/46-evidence.md#sigstore-bundles), DV-225). |
| `npm.login_token_expiry` | | `ARTIFACTWEAVE_NPM_LOGIN_TOKEN_EXPIRY` | `720h` | Lifetime of legacy npm and shared browser-approved npm/Terraform access tokens; more than zero. Artifactory gives it a month and changes that only with its global `artifactory.artifactory.tokens.expiration.timeSecs`. The token is always revocable, so `npm logout` ends it at once (decision [0034](../research/decisions/0034-npm.md#login-and-tokens)) |
| `npm.max_publish_size` | | `ARTIFACTWEAVE_NPM_MAX_PUBLISH_SIZE` | `1GiB` | Largest `npm publish` request an npm repository accepts; a larger one answers 413 before the tarball is stored. The request carries the tarball in base64, so the largest tarball is about three quarters of this. A REST deploy of a tarball, as `jf npm publish` sends by default, is not limited by it (decision [0034](../research/decisions/0034-npm.md#publishing)) |
| `npm.tag_latest_by_publish` | | `ARTIFACTWEAVE_NPM_TAG_LATEST_BY_PUBLISH` | off | Gives an npm package's `latest` dist-tag to the version deployed last, pre-releases included, rather than to the highest version, in every npm repository: a publish or deploy without a dist-tag takes it, and when `latest` loses its version it goes to the version deployed most recently. A publish with `--tag` still leaves it where it is. Artifactory's global `artifactory.npm.tag.tagLatestByPublish`, off by default there too (decision [0034](../research/decisions/0034-npm.md#dist-tags-and-latest)) |
| `go.sumdb.enabled` | | `ARTIFACTWEAVE_GO_SUMDB_ENABLED` | `true` | Relays the Go checksum database `sum.golang.org` through remote Go repositories, and virtual ones over them, so the go command verifies modules without reaching the database itself. Off, every `sumdb/` path answers 404 and the go command goes to the database directly. Artifactory's `artifactory.go.sumdb.enabled`, on by default there too (decision [0035](../research/decisions/0035-go-modules.md#the-checksum-database)) |
| `go.sumdb.url` | | `ARTIFACTWEAVE_GO_SUMDB_URL` | `https://sum.golang.org` | Where that database is asked: an `http` or `https` URL without credentials, a query or a fragment; any other value refuses the start. A mirror must serve the database signed as `sum.golang.org`. A URL on a private address also needs its origin in `remote.allowed_private_origins`; without it `supported` still answers 200 and every lookup is then a source error, which fails builds. The remote's credentials are sent only if the URL is on the remote's own origin. Artifactory's `artifactory.go.sumdb.url.override` |
| `cran.archive_mover_enabled` | | `ARTIFACTWEAVE_CRAN_ARCHIVE_MOVER_ENABLED` | off | Enables administrator-only legacy source archive migration for local and one-node federated CRAN repositories; restart required ([migration guide](../testing/cran.md#migrate-legacy-source-archives)) |
| `conda.shards_enabled` | | `ARTIFACTWEAVE_CONDA_SHARDS_ENABLED` | off | Enables CEP-16 MessagePack/Zstandard shard indexes and content-addressed package shards for Conda L/R/V/F. Classic metadata remains available; reindex existing hosted repositories after enabling ([guide](conda.md#cep-16-sharded-repodata)). |
| `debian.metadata_validation` | | `ARTIFACTWEAVE_DEBIAN_METADATA_VALIDATION` | `true` | Checks that a Debian binary package's control data has no field with an empty value and names its `Maintainer` and `Description` before the package is indexed, in every Debian local and federated repository. A package that fails is stored, marked with `deb.index.status`, and left out of the index. Off, such a package is indexed, and its empty fields are left out of its stanza; the archive's structure and its `Package`, `Version` and `Architecture` are still checked. Applies to deploys after the change; reindex a repository to apply it to the packages it holds. Artifactory's `debian.metadata.validation`, on by default there too ([guide](../testing/debian.md#metadata-validation)) |
| `helm.relative_urls` | | `ARTIFACTWEAVE_HELM_RELATIVE_URLS` | `true` | Serve chart URLs relative to the Helm repository URL. When false, local URLs use `/artifactory/<repo>/<path>` and remote URLs use `/artifactory/api/helm/<repo>/<path>` through the request's public base. Local stored indexes stay relative; remote raw upstream indexes stay unchanged ([local decision](../research/decisions/0039-helm.md#urls-in-indexyaml), [remote guide](helm-remote.md)) |
| `nuget.snapshot_cleanup_interval` | | `ARTIFACTWEAVE_NUGET_SNAPSHOT_CLEANUP_INTERVAL` | `5m` | How often each node deletes the pre-release versions over a NuGet local repository's `maxUniqueSnapshots`, counted per release, for the packages pre-release pushes have marked in the work queue; Artifactory 7.x's interval. At least `1s` (decision [0038](../research/decisions/0038-nuget.md#maxuniquesnapshots)) |
| `pypi.core_metadata` | | `ARTIFACTWEAVE_PYPI_CORE_METADATA` | off | Serves the core metadata of wheels (PEP 658) in every PyPI repository: the simple index advertises a wheel's `METADATA` with `data-dist-info-metadata` and `data-core-metadata`, or the JSON keys, and `GET` of the wheel's path plus `.metadata` answers it. The package index always keeps the copy, so turning it on needs no reindex. Artifactory's PEP 658 system property ("Fast Dependency Resolution"), off by default there too (decision [0037](../research/decisions/0037-pypi.md#core-metadata-files-pep-658)) |
| `pypi.enforce_layout` | | `ARTIFACTWEAVE_PYPI_ENFORCE_LAYOUT` | off | Refuses with 403, in every PyPI local and federated repository, the upload of a distribution (`.whl`, `.egg`, `.tar.gz`, `.tgz`, `.tar.bz2`, `.tar` or `.zip`) whose file name does not begin with its metadata's `Name` and `Version` exactly as written, followed by `-` for a wheel or an egg and by the extension for an sdist: `Action prevented due to Enforce Layout policy - package file name/version <file> does not match the package internal name/version <Name>/<Version> in the metadata file`, or `Action prevented due to Enforce Layout policy - could not find metadata file to compare` when the content has no metadata. It checks REST deploys, checksum deploys, archive entries and uploads through the upload API; files stored before it was turned on stay, and a copy or move is not checked. Artifactory's global `artifactory.pypi.enforce.layout`, off by default there too (decision [0037](../research/decisions/0037-pypi.md#enforce-layout-and-naming-normalisation)) |
| `pypi.enforce_naming_normalization` | | `ARTIFACTWEAVE_PYPI_ENFORCE_NAMING_NORMALIZATION` | off | Refuses with 403, in the same uploads, a distribution whose file name's name segment, what precedes `-<Version>`, holds a `-`: `Action prevented due to artifact file name normalization requirements - artifact name <file> does not conform to normalized requirements`. With `pypi.enforce_layout` on too, it is checked first. Artifactory's global `artifactory.pypi.enforce.naming.normalization`, off by default there too (decision [0037](../research/decisions/0037-pypi.md#enforce-layout-and-naming-normalisation)) |
| `pypi.simple_json` | | `ARTIFACTWEAVE_PYPI_SIMPLE_JSON` | off | Answers the simple index in PEP 691 JSON (`application/vnd.pypi.simple.v1+json`) to a client whose `Accept` prefers it, as pip and uv do, in every PyPI repository, and HTML otherwise. Off, every request gets HTML. Artifactory's global "Enable simple json format" (from 7.146.7), off by default there too (decision [0037](../research/decisions/0037-pypi.md#the-simple-index)) |
| `download.redirect.min_size` | | `ARTIFACTWEAVE_DOWNLOAD_REDIRECT_MIN_SIZE` | `1MiB` | Smallest file a repository with `downloadRedirect` or `cdnRedirect` answers with a 302 to a signed URL; smaller files stream. `0` redirects every file (decision [0029](../research/decisions/0029-cdn-delivery-and-download-redirect.md)). It is the default only: once a descriptor applies `downloadRedirectConfig.fileMinimumSize` (see [Configuration as code](#configuration-as-code)), that value, in MB of 1 MiB, takes precedence on every instance sharing the store, whatever this key, its variable or a restart says. A store with a CloudFront distribution sends no file over 50 GB to it: such a file goes to the object store under `downloadRedirect`, and streams under `cdnRedirect` alone |
| `download.redirect.ttl` | | `ARTIFACTWEAVE_DOWNLOAD_REDIRECT_TTL` | `5m` | How long a signed download URL stays valid once handed out; more than zero and at most `168h`, the S3 and GCS limit. CDN URLs, and storage URLs from a GCS store that signs through IAM `signBlob`, are issued on windows this long and reused within a window, so they stay valid for between this and twice this; a GCS store caches up to 4096 such URLs, and a TTL over `84h` is not windowed. Keep it below the session lifetime of temporary storage credentials, which end a URL's validity early. At start the log says which routes the blob store signs (`storage`, `cdn`) and warns about every repository whose flags ask for one it cannot sign; those downloads stream |
| `download.folder.max_concurrent_requests` | | `ARTIFACTWEAVE_DOWNLOAD_FOLDER_MAX_CONCURRENT_REQUESTS` | `10` | How many folder archive downloads (`GET /artifactory/api/archive/download/...`) run at once on this node; one more answers 400 `There are too many folder download requests currently running. Try again later.` until one finishes. At least `1`. Artifactory's "Max Parallel Folder Downloads" (`folderDownloadConfig.maxConcurrentRequests`). Whether folder downloads are on, and their size and file limits, are the folder download setting, not application configuration |
| `search.aql.max_results` | | `ARTIFACTWEAVE_SEARCH_AQL_MAX_RESULTS` | `500000` | Most rows `POST /api/search/aql` returns for one query, its own `.limit()` included; a trimmed result carries `range.notification`. It also caps every GET search's results. `0` removes the cap, as self-managed Artifactory has none (decision [0012](../research/decisions/0012-search-and-aql.md), [DV-030](../implementation/deviations.md#api-behaviour)) |
| `search.aql.non_admin_scan_factor` | | `ARTIFACTWEAVE_SEARCH_AQL_NON_ADMIN_SCAN_FACTOR` | `1` | For a non-admin query with `.limit(N)`, read N times this many rows before dropping those the caller may not read, so up to N readable rows come back. At least `1`; a `scan-factor` request header above 1 overrides it for that request, as Artifactory's `artifactory.aql.query.non.admin.scan.factor` does |
| `aql_timeout.query` | | `ARTIFACTWEAVE_AQL_TIMEOUT_QUERY` | `15m` | How long `POST /api/search/aql` may read the database for one query before it is cancelled and answered with 408. `0` sets no timeout. Artifactory's `artifactory.aql.query.timeout.seconds`, 900 by default (decision [0012](../research/decisions/0012-search-and-aql.md)) |
| `aql_timeout.streamed` | | `ARTIFACTWEAVE_AQL_TIMEOUT_STREAMED` | `2h` | The same for a query sent with a `stream: true` header, as Artifactory's `artifactory.aql.streamed.query.timeout`, 7,200 seconds by default |
| `search.user_query_limit` | | `ARTIFACTWEAVE_SEARCH_USER_QUERY_LIMIT` | `1000` | Most results a GET search (quick, property, checksum, usage, dates, creation and GAVC) returns to an anonymous caller, and to every non-admin when `search.limit_anonymous_users_only` is `false`; extra results are dropped silently. `0` removes the limit. Artifactory's `artifactory.search.userQueryLimit` (decision [0012](../research/decisions/0012-search-and-aql.md)) |
| `search.limit_anonymous_users_only` | | `ARTIFACTWEAVE_SEARCH_LIMIT_ANONYMOUS_USERS_ONLY` | `true` | Whether `search.user_query_limit` spares signed-in users; administrators are never limited. Artifactory's `artifactory.search.limitAnonymousUsersOnly` |
| `token.allow_basic_auth` | | `ARTIFACTWEAVE_TOKEN_ALLOW_BASIC_AUTH` | `false` | Lets Basic credentials, a password or a token in its place, create tokens through `POST /access/api/v1/tokens`. Off, that route takes a token as `Authorization: Bearer` alone, as every other `/access` route does whatever this setting says, and answers a password 401 `Unsupported authentication method Basic`. The legacy `POST /artifactory/api/security/token`, where `jf c add` with a password swaps it for a token, takes a password either way. Artifactory's `token.allow-basic-auth`, "Enable Token Generation via API" (decision [0005](../research/decisions/0005-authentication-and-tokens.md)) |
| `mfa.enabled` | | `ARTIFACTWEAVE_MFA_ENABLED` | `false` | Requires a TOTP code (RFC 6238: SHA-1, six digits, 30 seconds) at every browser sign-in on the native-login approval page by an internal, LDAP or Crowd user, who enrols an authenticator app at `/ui/mfa` first. While on, those users' passwords are refused with 403 `When multi-factor authentication is enabled only bearer token is accepted` on Basic, as an encrypted password and for token creation; tokens are unaffected. SAML, OAuth and HTTP SSO sign-ins rely on their identity provider's MFA. An administrator resets a user with `DELETE /access/api/v1/auth/mfa/{username}/status`. Turning it off deletes every enrolment at the next start. Instance-local. Artifactory's `security.multi-factor-authentication` (research [44](../research/44-external-identity-sessions-mfa.md), XR-17 to XR-24) |
| `environments.global_limit` | | `ARTIFACTWEAVE_ENVIRONMENTS_GLOBAL_LIMIT` | `30` | Most global environments that may exist, the built-in `DEV` and `PROD` among them; `POST /access/api/v1/environments` answers 400 once that many exist. At least `1`. Access's `environments.global-limit`, whose default is 30 on JFrog 7.184.0 (decision [0013](../research/decisions/0013-projects-and-environments.md)) |
| `build.block_duplicate_entries` | | `ARTIFACTWEAVE_BUILD_BLOCK_DUPLICATE_ENTRIES` | `false` | When `true`, refuses, with 400, a build-info publish or append whose module lists one file twice: two artifacts with the same name, path and checksums, or two dependencies with the same id and checksums. `false` accepts them and returns every copy. Artifactory's `artifactory.build.block.duplicate.entries` (decision [0014](../research/decisions/0014-build-info.md)) |
| `deploy.enforce_permission_check_on_identical_checksum_deploy` | | `ARTIFACTWEAVE_DEPLOY_ENFORCE_PERMISSION_CHECK_ON_IDENTICAL_CHECKSUM_DEPLOY` | `false` | Makes every deploy that declares checksums, over a file with the same content, need Delete/Overwrite permission, answering 403 without it: a checksum deploy (`X-Checksum-Deploy: true`), and an upload with `X-Checksum-Sha1` or `X-Checksum-Sha256`, which the JFrog CLI sends. Off, replacing a file with its own content needs Deploy alone when the deploy declares the file's SHA-1 or SHA-256, so a CI job that runs `jf rt u` again with a user who may not delete succeeds. An upload that declares no checksum needs Delete/Overwrite either way, as does replacing a file with other content. Artifactory's `enforce.permission.check.on.identical.checksum.deploy` ([known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues), 7.26.3, RTDEV-24969; decision [0004](../research/decisions/0004-storage-sql-metadata-and-blobs.md#artifactory-7x-check)) |
| `blob.s3.profile` | | `ARTIFACTWEAVE_BLOB_S3_PROFILE` | default profile | Named profile of the shared AWS configuration, so stores can use different accounts |
| `blob.s3.cdn.cloudfront.domain`, `key_pair_id`, `private_key_file` | | `ARTIFACTWEAVE_BLOB_S3_CDN_CLOUDFRONT_*` | unset | A CloudFront distribution in front of the bucket (decision [0029](../research/decisions/0029-cdn-delivery-and-download-redirect.md)). A repository with `cdnRedirect` or `downloadRedirect` then answers downloads with a 302 to a canned-policy signed URL on `domain`, unless the client sends `X-JFrog-Download-Redirect-To: S3` or `None`. `domain` is the distribution host (`d111.cloudfront.net` or a custom name), or an `http://` URL for a test edge; `key_pair_id` is the public key's ID in one of the distribution's trusted key groups; `private_key_file` is its PEM key, RSA (PKCS#1 or PKCS#8) or ECDSA (SEC 1 or PKCS#8), read and parsed at start. All three are required together. The server refuses to start when `domain` is the `base_url` host or a subdomain of it, because Go clients would send it their credentials: use a sibling host. The distribution's cache policy must key on the path plus `response-content-disposition` and `response-content-type` only. Allowed under `blob` and `blob.stores.<name>`, refused under `cold_blob` |
| `blob.s3.cdn.cloudfront.hash` | | | `sha1` | The signature hash, `sha1` or `sha256` |
| `blob.s3.cdn.cloudfront.path_prefix` | | | empty | The distribution origin's path inside the bucket, when the origin is not the bucket root. It must contain `blob.s3.prefix`, or the store refuses to start |
| `blob.azure.cdn.front_door.endpoint` | | `ARTIFACTWEAVE_BLOB_AZURE_CDN_FRONT_DOOR_ENDPOINT` | unset | An Azure Front Door endpoint whose origin is the storage account (decision [0029](../research/decisions/0029-cdn-delivery-and-download-redirect.md)). A repository with `cdnRedirect` or `downloadRedirect` then answers downloads with a 302 to the endpoint carrying a read SAS, unless the client sends `X-JFrog-Download-Redirect-To: S3` or `None`. Front Door checks no signature: it passes the SAS to storage, which checks it, so the store's credential must sign one (`shared_key`, a connection string with a key, or Entra ID); the server refuses to start on `sas`. The SAS is fixed to `download.redirect.ttl`-long windows, so every client in a window gets the same URL and the edge's cache serves it; it expires at the window's end plus the TTL, and sets the response's `Cache-Control` to `public, max-age=<TTL>`. The route must set `query_string_caching_behavior` to `UseQueryString`, or a cached private blob is served to anyone who asks for its path, and must cap cache expiry at the TTL: Front Door keeps serving a cached copy after its SAS expires, so a URL can reach a blob for up to twice the TTL plus that cap. With Entra ID a SAS cannot outlive its user delegation key, so the TTL must leave twice it under 7 days less an hour. `endpoint` is the endpoint host, or an `http://` URL for a test edge; the same sibling-host rule as CloudFront applies. Allowed under `blob` and `blob.stores.<name>`, refused under `cold_blob` |
| `blob.azure.cdn.front_door.path_prefix` | | `ARTIFACTWEAVE_BLOB_AZURE_CDN_FRONT_DOOR_PATH_PREFIX` | empty | The route's origin path, starting with the container, when the endpoint path leaves part of `<container>/<blob name>` out. It must contain `<container>/<blob.azure.prefix>`, or the store refuses to start |
| `blob.stores.<name>.*` | | `ARTIFACTWEAVE_BLOB_STORES_<NAME>_*` for stores the file declares | | A named store: `backend` (`fs`, `s3`, `gcs` or `azure`) and that backend's keys as above, `zone` (a region or site label) and `write_enabled` (default `true`; `false` drains the store: no new copies, reads continue, and repair copies blobs whose only copies are on it elsewhere). Remove a member from `blob.mirror.members` only once its `soleCopies` in `GET /api/storageinfo` is 0: the mirror never reads from a member that is not configured (decision 0028). Names are 1 to 32 of `a-z`, `0-9` and `_`. An `fs` store without `fs.root` uses `<data_dir>/blob-stores/<name>`, so no two stores share a directory |
| `blob.backend: mirror` | | | | Keep every blob in several named stores (decision [0028](../research/decisions/0028-blob-mirroring.md)) |
| `blob.mirror.members` | | `ARTIFACTWEAVE_BLOB_MIRROR_MEMBERS` (comma-separated) | | The stores that hold copies. Each mirrored upload holds one chunk in memory: the smallest multiple of every member's `part_size` that is at least 8 MiB, which is 16 MiB with the default part sizes. Part sizes that need more than 256 MiB stop the mirror from starting |
| `blob.mirror.redundancy` | | `ARTIFACTWEAVE_BLOB_MIRROR_REDUNDANCY` | every member | Copies of each blob; fewer than the members places copies zone first, then round robin |
| `blob.mirror.write_quorum` | | `ARTIFACTWEAVE_BLOB_MIRROR_WRITE_QUORUM` | redundancy minus 1, at least 1 | Copies stored before an upload succeeds (Artifactory's `lenientLimit`); missing copies are repaired in the background. The server refuses to start unless 1 ≤ quorum ≤ redundancy ≤ members and at least quorum members are write-enabled |
| `blob.mirror.zone` | | `ARTIFACTWEAVE_BLOB_MIRROR_ZONE` | | This instance's zone: reads and writes prefer stores in it |
| `blob.mirror.member_timeout` | | `ARTIFACTWEAVE_BLOB_MIRROR_MEMBER_TIMEOUT` | `30s` | How long a store may finish after the quorum before its copy is left to repair |
| `cold_blob.*` | | `ARTIFACTWEAVE_COLD_BLOB_*` | unset | Storage for the archive tier (decision [0024](../research/decisions/0024-cold-storage-tier.md)). Uses the same backends and keys as `blob`, except CDN settings. Omit `cold_blob.backend` to leave the tier unset. An `fs` cold tier without `fs.root` uses `<data_dir>/cold-blobs`, and its named `fs` stores use `<data_dir>/cold-blob-stores/<name>`. See the [cold storage operator guide](cold-storage.md) for policy runs, search, restore and expiry |

Use separate storage namespaces for the hot and cold tiers. For filesystem
stores, use separate content directories, such as the default hot and cold
roots. Alternate paths or symlinks to the same directory still share its
contents. For cloud stores, use separate buckets or containers, or configure
disjoint object prefixes such as `hot/` and `cold/`. An empty prefix covers
the whole bucket or container, and a prefix such as `archive/` overlaps
`archive/cold/`. These requirements apply to every configured mirror member,
including members with writes disabled.

If two bucket stores use the same bucket name and overlapping prefixes, set an
explicit S3 endpoint for each S3 store involved so validation can identify the
service. AWS credentials, profiles, or regions alone do not establish a separate
bucket. Validation recognizes equivalent endpoint spellings and known service
aliases. It cannot determine whether distinct private endpoints route to the
same storage. When using private gateways or DNS aliases, verify that the
destinations are isolated.

A mirror across two AWS regions and an Azure account, where the instance runs in
`eu-west-1`; the Azure store is draining:

```yaml
blob:
  backend: mirror
  stores:
    aws_use1: {backend: s3, zone: us-east-1, s3: {bucket: aw-use1, region: us-east-1}}
    aws_euw1: {backend: s3, zone: eu-west-1, s3: {bucket: aw-euw1, region: eu-west-1}}
    azure_weu:
      backend: azure
      zone: westeurope
      write_enabled: false
      azure: {account: awstore, container: blobs, credential: managed_identity}
  mirror:
    members: [aws_use1, aws_euw1, azure_weu]
    zone: eu-west-1
```

Sizes (`part_size`, `copy_range_size`) are a number of bytes or a number with a binary
suffix: `512KiB`, `16MiB`, `1GiB`.

Secrets inside descriptor files may be written as `${ENV_NAME}` references.

Incoming rates use shared metadata and fixed UTC minute windows; concurrency is
per process. The exact scope rules, failure behavior, response headers and reserved
administrator recovery allowance are described in [decision 0043](../research/decisions/0043-api-reliability.md).
Use the same policy and synchronized clocks on replicas sharing the database.

SQLite's `database.dsn` is a literal filesystem path, with an optional `file:`
prefix removed before opening it. Characters such as `#`, `%`, spaces and, where
valid on the host OS, `?` belong to that filename; they do not supply URI query
options. The driver quotes the path separately from its fixed connection settings.
`:memory:` (also `file::memory:` in configuration) retains the private in-memory
database contract. Relative paths stay relative to the process working directory.

One server process can use a local SQLite file at a time. A second server using
the same file, including through a symbolic or hard link, exits at startup with
`another artifactweave server owns this SQLite database. Stop that server or configure a different database.dsn`.
A successor can start after the owner shuts down. Separate database files and
private in-memory databases can serve concurrently.

Existing deployments affected by URI aliasing may have data at the old decoded
or truncated filename. The corrected driver selects the literal configured file.
Check and back up the existing database before deciding how to recover that data;
no automatic move or copy is performed, because multiple configured names may
have shared one file. Normal schema migrations are unchanged.

### Sizing the PostgreSQL pool

Every process (each replica, and each `artifactweave migrate` or `keys rotate` run)
opens its own pool of at most `database.max_open_conns` connections. PostgreSQL
refuses connections past its `max_connections` (default 100, of which
`superuser_reserved_connections`, default 3, are kept for superusers), so keep

`replicas × database.max_open_conns + headroom ≤ max_connections − superuser_reserved_connections`

where the headroom covers CLI runs, monitoring and interactive sessions. The default
of 25 lets three replicas share a default server (75 of 97) with 22 to spare; with
more replicas, lower `max_open_conns` or raise the server's `max_connections`. Count
in full the extra replicas that a rolling update runs beside the old ones: a fourth
replica needs 100 connections and does not fit those 97. A
process needs fewer connections than its `api.max_concurrent` request permits: most
requests hold a connection for one statement or one short transaction, a running
`work.workers` item can hold two (its transaction and its lease heartbeat), and a
request that finds the pool busy waits for a connection rather than failing. Keep
`max_open_conns` above twice `work.workers`.

A server keeps `max_idle_conns` connections open, quiet or not. Admission must
decide within `api.budget_timeout` (500 ms), and a PostgreSQL sign-in on a loaded
host can take longer than that
([#2902](https://github.com/weaveplatform/artifactweave/issues/2902)). The default is
the same 25 as `max_open_conns`, so no request waits for a sign-in once the pool is
full. Before you upgrade from a version that handed idle connections back, check
that `max_connections` has room for every replica, or lower `max_idle_conns`. Behind
a pooler in session mode each of these connections also holds one of the pooler's
server connections all the time.

A start needs one free connection. The others follow in the background, two at a
time. While the server cannot open them all, it runs with those it has, logs
`cannot keep the configured number of PostgreSQL connections open` at most once a
minute, and tries again after one second to thirty.

To let quiet replicas hold fewer, lower `max_idle_conns`: the pool still grows to
`max_open_conns` under load, a request that finds no free connection then waits for a
sign-in, and `conn_max_idle_time` hands the extra connections back after five
minutes. That timeout closes every connection that has been used and then lay idle
that long, also below `max_idle_conns`. The server opens those again in the
background, so for a moment fewer than `max_idle_conns` are open, and a request in
that moment may wait for a sign-in.

The sign-in at the start has no time limit of its own. A host that does not answer
fails the start when the operating system gives up on the connection, about two
minutes on Linux, and a host that accepts the connection and then stays silent does
not fail it at all. Set `connect_timeout` in the DSN, or `PGCONNECT_TIMEOUT`, to bound
every sign-in; the limit applies to each address in turn. A sign-in that no request
waits for ends after ten seconds in any case, all addresses together. So when the DSN
or its host name gives several addresses, set `connect_timeout` well below ten seconds
divided by their number, for example 3 for two. Otherwise one silent address uses up
the ten seconds, and the background never reaches the next.

Commands that do one task, such as `migrate` and `keys rotate`, open connections as
they need them ([#2061](https://github.com/weaveplatform/artifactweave/issues/2061)).

### Recovering from a future event

The receiver logs `peer event time exceeds the future allowance` at WARN under
`artifactweave.federation` with the peer, stream and recovery action. On a refused
repository push, the sender reports `OUT_OF_SYNC` at
`GET /artifactory/api/federation/status/repo/{repoKey}` and `ERROR_GENERIC` at
`GET /artifactory/api/v2/federation/status/repo/{repoKey}`. A full sync records
the reason on its run. The receiver retains its last accepted position.

1. Pause source writes, verify both clocks and correct the source clock. Preserve
   a consistent backup and the intended changes, including files, properties and
   deletes. A restart clears the in-memory logical clock. Queued events and item
   stamps keep their saved times, which a later write to the same item can inherit.
   Once those times are within the allowance, let delivery retry or request
   `POST /artifactory/api/federation/recovery?repoKey={repoKey}` on the sender
   to retry a failed repository push from the existing position.
2. If a saved time is still too far ahead, stop the source and restore a known-good
   backup from before the clock error, including its matching metadata, content,
   identity and trust. Keep the receiver intact. Never edit timestamps, receipts
   or cursors. Without a clean checkpoint, keep the saved state until its times
   are admissible.
3. For two full repository members, first run
   `POST /artifactory/api/federation/fullSync/{repoKey}?mirror={restoredMemberURL}`
   as an administrator on the healthy member. Wait for the restored member to
   regain all accepted changes since the backup. Then run the same operation on
   the restored source targeting the receiver. A foreign checkpoint requires
   this fresh authorization to adopt the renewed stream. A matching checkpoint
   uses ordinary full sync. Repeat for each affected member. Avoid `forceFullSync`,
   which can discard receiver-only items.
4. Verify the run completed and both full members report `SYNC` in v1 and
   `HEALTHY` in v2. Redeploy any missing legitimate changes in their original
   order from the preserved data. Verify each checksum and subsequent update on
   both members before resuming normal writes.

A receiver-mode member cannot initiate sync. Save its later files and reinstate
them on the clean source before the source requests its authoritative snapshot.
For Access Federation, restore valid entities first and request `full_broadcast`
on the source for each target. Distribution has no snapshot reset. Wait for the
saved timestamp to enter the allowance before retrying that delivery. See
[decision 0021](../research/decisions/0021-peer-trust-and-sync-protocol.md#decision)
for reset authority and data-loss limits.

## Request cancellation diagnostics

An HTTP request failure caused by cancellation of that same request aborts without
sending a replacement error response. Its structured access record has
`aborted: true` and preserves the cancellation cause. When no response had started,
`status: 0` and `bytes: 0` mean nothing was published; zero is not a wire status.
For an interrupted response that had already started, the record retains the
status and bytes actually written.

This boundary also covers Docker handler lookups and v1/v2 config lookup, package
protocol error responses, Terraform backend error responses and Chef/Puppet reindex.
Each retains its own error envelope for responses that are published.

An independent backend cancellation while the request remains live still follows
normal error handling. Unrelated database failures retain their 500 responses;
server deadlines and typed refusals retain their existing status and envelope,
including the configured AQL timeout's 408. The cancellation rule adds no setting
and does not relax authentication or authorization. See
[decision 0016](../research/decisions/0016-observability-and-health.md#decision).

## First start and authentication

The first start against an empty store creates the principals Artifactory ships, once
(decision 0005):

| Principal | What it is |
|---|---|
| `admin` | Administrator, with `bootstrap.admin_password` or the generated password |
| `anonymous` | What a request without credentials acts as when anonymous access is on; it has no password |
| `readers` | Group that new users join automatically |
| `Anything` | Permission: `readers` may read every repository |
| `Any Remote` | Permission on every remote repository that grants no one, as Artifactory ships it since 7.84.3 ([permissions](https://docs.jfrog.com/administration/docs/permissions)). Add users or groups to it, or write a permission of its own, to let them read remote repositories |
| `artifactory-build-info` | Local repository for build-info |
| `artifactory-edge-uploads` | On an edge only (`distribution.edge_role`), created at every start when it is absent: the generic local repository that alone takes a client's direct upload. It cannot be deleted while the role is on ([decision 0023](../research/decisions/0023-release-bundles-and-distribution.md#decision)) |
| `release-bundles` | Local `releasebundles` repository where release bundle signing stores a bundle's artifacts. Only signing and distribution write to it: a client's deploy, copy or move into it, folder create, property change or delete answers 403, and it cannot be deleted ([decision 0023](../research/decisions/0023-release-bundles-and-distribution.md#decision)) |

Later starts recreate none of them, so a principal an administrator removed stays removed.
Changing `bootstrap.admin_password` after the first start has no effect.

Neither permission grants `anonymous`. With anonymous access on, a request without
credentials reads only what a permission naming `anonymous` grants, so give `anonymous` a
permission of its own on the repositories it should read.

Requests authenticate with HTTP Basic, using a password or an access or reference token as
the password; with `Authorization: Bearer` and an access or reference token; or with
`X-JFrog-Art-Api` and a reference token (API keys are retired). The `/access` API takes no
HTTP Basic, as JFrog's takes none: a correct password answers `401`
"Unsupported authentication method Basic" there, and so does a token sent as the password, with
another message. Send a token as Bearer. NuGet routes additionally
accept `X-NuGet-ApiKey` as `<user>:<password or token>`. Wrong credentials answer
`401` wherever the shared authentication middleware runs, including public probe routes.
Where shared authentication runs, a correct password that has expired answers `403`
"Password has expired", except on the user's own password change through the legacy
`POST /artifactory/api/security/users/authorization/changePassword`. From the second wrong password in a row for one user name, Basic
logins with that name answer `403` for a second, the right password included, and the
delay doubles with each further failure up to a minute; tokens are not affected. Each node
keeps this state in memory. The Access user lock policy
(`/access/api/v1/config/security/user_lock_policy`) tunes it with
`clientLoginSuspensionEnabled`, `maxLoginDelayIncorrectAttempts`, `baseLoginDelayMillis`
and `maxLoginDelayMillis`. The legacy `POST /artifactory/api/security/token` takes a password,
so the admin's first token comes from there; `token.allow_basic_auth` lets
`POST /access/api/v1/tokens` take one too.
Without credentials, probes (`system/ping`, readiness, liveness, router health), the Access
version and usage sinks answer even with anonymous access off. Protocol-specific entry
points also exist: Terraform discovery and backend ping are public, OIDC exchange accepts
a provider ID token, and Terraform signed downloads/uploads authorize through the URL's
capability. These do not enable anonymous repository reads. The Artifactory version
(`/artifactory/api/system/version`) is not a public-route exception; the JFrog CLI and the
Terraform providers send their credentials with it.

## Configuration as code

Repositories, proxies, property sets and layouts are declared in Artifactory's YAML
descriptor format (decision 0009). The same code applies it in three places:

- `PATCH /artifactory/api/system/configuration` with an admin's credentials, for pipelines
  and the `artifactory_*` configuration resources.
- `artifactweave config apply <file>`, which writes to the store the application
  configuration names, as `migrate` does. It needs the master key (descriptors carry
  passwords, which are sealed) but no admin credentials, and it can prepare a store before
  the first start. `--dry-run` checks the whole file against the current state and prints
  what would change without writing anything. It exits 1 on any error, naming the entry.
- `bootstrap.descriptor`, applied once after the first start's principals are seeded. A
  marker records the file and its SHA-256, so a later start never re-applies it, even if
  the file changed. A descriptor that cannot be applied stops the start.

The descriptor is a patch:

- Named entries that do not exist are created; existing ones are updated field by field,
  omitted keys are untouched, and `key: null` deletes the entry. Inside a repository entry,
  `null` clears a string field; on `type`, on a block such as `xray` and on a field that is
  not a string it is refused (`400`), as Artifactory documents.
- An empty document is refused (`400`); Artifactory reads it as "delete every repository".
- Repository entries use the YAML spellings of JFrog's samples (`type`, with `terraformbe`
  for `terraformbackend`; `repoLayout`; `remoteRepoLayout`; `primaryKeyPairDescriptor`; and
  the `xray`, `downloadRedirect`, `helm`, `nuget`, `vcs`, `externalDependencies`, `bower`,
  `cocoaPods`, `composer`, `pypi`, `p2` and `virtualCacheConfig` blocks) or the JSON API's
  field names, and are checked with the same rules as the repositories API. An unknown
  field is refused, including `federatedMembers` from JFrog's federated sample: list the
  members as the JSON API's `members`. `cocoaPods.specRepoProvider` is accepted and not
  stored.
- Values written as `${NAME}` are read from the environment of the process applying the
  descriptor; an unset variable is an error, not an empty value.
- The whole patch is checked first and written in one transaction, so a descriptor with
  one bad entry changes nothing. An entry that would not change is not written, so applying
  the same descriptor again reports everything as unchanged.

| Section | Applied as |
|---|---|
| `localRepositories`, `remoteRepositories`, `virtualRepositories`, `federatedRepositories` | Repositories. A virtual repository may list no members, or members created by the same patch; each must have the virtual repository's package type unless it is `generic`, with `maven`, `gradle`, `ivy`, `sbt` and `p2` counted as one. Deleting a repository removes it from the virtual repositories that list it. Every package type but `terraformbackend` is admitted on federated repositories, as in Artifactory 7.x; P13 owns peer convergence |
| `proxies` | Proxy settings; `password` is sealed and never stored in the document |
| `propertySets` | Property sets |
| `repoLayouts` | Repository layouts, checked by compiling `artifactPathPattern` and the descriptor pattern. An entry may repeat its key as `name`, as the `artifactory_repository_layout` resource sends it; a different `name` is refused, so delete a layout and create it under the new key to rename it |
| `downloadRedirectConfig` | One mapping, not entries by name: `fileMinimumSize`, the smallest file in whole MB that a repository with `downloadRedirect` or `cdnRedirect` redirects, Artifactory's "Minimum Direct Cloud Storage Download Size". It takes precedence over `download.redirect.min_size` from the next download on. It cannot be set to null; set it to the size wanted instead |
| `gcConfig` | One mapping: `cronExp`, the Quartz expression (six or seven fields, evaluated in UTC) on which every node's shared scheduler runs garbage collection. Unset, it is Artifactory's `0 0 /4 * * ?`. An expression that does not parse or never fires again is refused. Fires missed while no node ran are coalesced into one pass |
| `trashcanConfig` | One mapping: `enabled` (a delete with it off is final) and `retentionPeriodDays` (how long a trashed item waits before a collection pass purges it; `0` purges at the next pass). Unset, the trash can is on for 14 days. A negative period, or one reaching back before February 2003, is refused; `allowPermDeletes` is refused as unknown |
| `quotaConfig` | One mapping, the global storage quota: `enabled`, `diskSpaceLimitPercentage` and `diskSpaceWarningPercentage`, whole percentages from 0 to 100 of the volume holding the hot blob store (the one `GET /api/storageinfo` reports). While enabled, a write that grows storage when the volume is at or above the limit answers `413` "Datastore disk usage is too high…"; reads, deletions and shrinking writes still pass, and project quotas apply as well. Crossing the warning or the limit mails every enabled administrator with an email address once, through `mailServer`, until usage falls back below it. Unset, the quota is off; a field left out keeps its value. Enabling it is refused where the volume cannot be measured (object storage), and an enabled quota whose measurement fails answers `503` to growing writes |
| `mailServer` | One mapping: `enabled`, `host`, `port`, `username`, `password`, `from`, `subjectPrefix`, `artifactoryUrl`, `tls` (STARTTLS) and `ssl` (implicit TLS), used for every mail the server sends. Omitted fields are kept and `null` clears a string; `password` is sealed and never returned. `enabled: false` stops mail and keeps the settings; `mailServer: null` deletes them and the password |
| `backups` | Backup definitions by key: `cronExp` (Quartz, required), `enabled`, `retentionPeriodHours`, `createArchive`, `excludedRepositories` (repositories that exist once the document is applied; deleting a repository, also through the REST API, removes it from every backup), `excludeNewRepositories`, `sendMailOnError`, `precalculate` and `exportMissionControl`. The definitions are stored and exported; running, retaining and restoring backups belongs to P36, so no backup is written yet. `dir` is refused |
| `systemMessageConfig` | One mapping: `enabled`, `message`, `title`, `titleColor`; `null` clears a string. It is not part of the XML descriptor, as in Artifactory's XSD |
| `urlBase` | The public base URL, a string: an absolute `http` or `https` URL without user information, a query or a fragment, whose host is not a CDN domain of the hot blob tier or a parent of one. While set it takes precedence over `base_url` for every link; blank or `null` clears it. `PUT /artifactory/api/system/configuration/baseUrl` writes the same value |
| `federatedRepoUrlBase` | The base URL this instance's federated repository members and federated pairing tokens carry, with the same rules as `urlBase`. Unset, `urlBase` serves, then `base_url`; a federated repository with members on an instance with none of the three is refused. Each federated repository lists the instance as a member at it, so changing it renames the instance's own member everywhere it is read; blank or `null` clears it |
| `security` | `anonAccessEnabled`, `hideUnauthorizedResources` (a file download refused with 401 or 403, in any repository, answers 404 instead; research 06 lists the surfaces it covers), `userLockPolicy`, `passwordSettings` (`encryptionPolicy` and `expirationPolicy`), the `ldapSettings` connections, the `ldapGroupSettings` group settings, `crowdSettings`, the `oauthSettings` OAuth SSO providers and `httpSsoSettings` (enabling it answers 400 while `http_sso.trusted_proxies` is empty; the trusted proxies are `http_sso.trusted_proxies`, never a descriptor field; read them at `GET /access/api/v1/httpsso`) (stored with client secrets sealed and never returned, read back at `GET /artifactory/api/oauth`; enabled providers sign in through native-login approval while `native_login.enabled`, and the first such write turns a never-written internal password switch off; every provider type, Google included, registers the redirect URI `native_login.origin` + `/artifactory/api/oauth2/loginResponse` at its identity provider, and the `/artifactory/api/auth/oauth2/loginResponse` of JFrog's self-hosted Google example is not served (research 44, XR-15)). Crowd settings sign Crowd users in once `enableIntegration` is on (with their Crowd password, and through the Crowd SSO cookie on the approval page unless `directAuthentication` is on; research 05, "Crowd login"); the first enabling write turns internal passwords off when `basic_authentication_enabled` has never been written, and an administrator token, or that switch written back on, keeps the local administrator working while Crowd is down; the application `password` is sealed and never returned, and `noAutoUserCreation` is the inverse of Access's `auto_user_creation`. The XML export carries only `hideUnauthorizedResources` and `passwordSettings.expirationPolicy`, as Artifactory 7.x's descriptor does; read the rest through `GET /artifactory/api/securityconfig`, the Access LDAP API and, for Crowd, `GET /access/api/v1/crowd` (the XML export carries no `crowdSettings`, and the descriptor has no read of its own for it, as for `ldapSettings`) |

`gcConfig`, `trashcanConfig` and their fields cannot be null, and the XML export
(`GET /artifactory/api/system/configuration`) always carries both with the effective values.
`quotaConfig` and its fields cannot be null either; the export carries it once it has been set.
Any other section, such as `offlineMode`, is refused (`400`), naming it, and nothing in the
descriptor is applied. P13 owns federated peer convergence. Settings that activate other products
follow their owning phases, including P21/P22 identity, P24 Lifecycle and P26/P27 security.
Acceptance must apply a setting's actual behavior rather than merely store it.
Artifactory's own bootstrap file, `artifactory.config.import.yml`, is a different format
and is refused the same way; P36 owns its migration contract alongside Access bootstrap,
full XML replacement and import/export. P36 also owns complete scheduled backup behavior.

The PATCH answers Artifactory's `<n> changes to config merged successfully`, where `<n>`
counts the values in the document (each scalar, null and list element), changed or not.
`config apply` prints a summary naming the entries created, updated, deleted and unchanged.

`artifactweave mail test <address>` sends a test message through the stored mail
settings, Artifactory's "Send Test Email". Like `config apply`, it opens the store with
the server's configuration and master key and needs no running server. It prints
`A test message has been sent successfully to '<address>'`, or fails with
`Mail server configuration must be enabled with a defined host and port.` when mail is
not configured, or with the SMTP stage that failed (connect, TLS, STARTTLS,
authentication, sender, recipient or data). The password is never printed.

## Schema migrations

Each module owns one migration stream, which starts at its own `0001_baseline.sql`. The
streams run in this order: `platform`, `artifacts`, `access`, `notifications`,
`retention`, `federation`, `releases` and `workers`. The `schema_migrations` table
records every applied migration under its module and version, because each stream
numbers its versions on its own.

The server applies pending migrations when it opens the store. The `migrate` commands
manage the schema by hand and need no master key. `--module` limits any of them to one
module's stream:

| Command | Effect |
|---|---|
| `artifactweave migrate version` | Prints one line per stream: its applied and its latest version |
| `artifactweave migrate up` | Applies every pending migration, the streams in order and each migration in its own transaction |
| `artifactweave migrate down` | Reverts the newest migration of the last stream that has one applied |
| `artifactweave migrate down --to 0` | Reverts every stream, the last one first |
| `artifactweave migrate --module <module> up` | Applies that stream's pending migrations alone |
| `artifactweave migrate --module <module> down [--to N]` | Reverts that stream's newest migration, or every migration of it newer than `N` |
| `artifactweave migrate --module <module> version` | Prints that stream's line alone |

`down --to N` with any `N` other than 0 needs `--module`, because a version number names
a migration only within its stream.

A database whose migration history predates the per-module streams is refused: opening
it and every `migrate` command fail with `database history predates per-module
migrations; not upgraded`, and nothing is written to it. Such a database has no upgrade
path and must be recreated. For PostgreSQL, recreate the database or the schema the
store uses (`DROP SCHEMA public CASCADE; CREATE SCHEMA public;` for the default
schema); for SQLite, remove the database file.

Sensitive repository HTTP header values live in sealed rows apart from the repository
documents. When the store opens, the artifacts module converts any repository whose
document may still hold such values with the configured keyring, before the server
serves requests; schema migration alone does not encrypt header values. See the
[header sealing upgrade notes](../implementation/repository-header-sealing.md#upgrade-behavior)
for restart, rollback and historical-copy limitations.

## Rotating the master key

Sealed values record the key version that sealed them, so versions must stay stable
across restarts:

1. Move the current key to `master_key_previous` unchanged, and set `master_key` to the
   new key with the next version prefix, for example `v2:<new key>` (then `v3:` at the
   following rotation).
2. Run `artifactweave keys rotate`, which re-seals database columns and encrypted Terraform
   backend state blobs under the new version, including sensitive repository headers. Check its output for states that no configured
   key could open.
3. Remove `master_key_previous`.

The server opens values sealed under either key while both are configured. Configure any
running instance with the new active key before the rotation, so concurrent writes do not
continue using the old one. Keep retired key versions with backups that still need them
([backup and restore](backup-restore.md#master-key-versions)).

## Certificate revocation lists

Artifactweave leaves local revocation checking off until
`outbound_tls.crl_files` lists one or more complete, direct CRLs in PEM or DER.
Set `outbound_tls.crl_issuer_files` to the corresponding CA certificates so
the process can verify each list's issuer and signature. The lists are global.
They apply only to chain certificates issued by a configured authority. Each
client retains its usual trust anchors and hostname verification. The configured
signers for CRLs do not add trust anchors.

The policy covers HTTPS remote repository sources and their HTTPS proxies,
LDAP over TLS, TLS and STARTTLS for mail, HTTPS federation and single-replication
peers and proxies, OIDC discovery and key fetches, and Workers' outbound HTTPS
calls. It does not apply to inbound connections or direct cloud blob SDK
clients. This extends the observed Artifactory behavior with local revocation
checking. [Outbound revocation evidence](https://github.com/weaveplatform/artifactweave/issues/2370).

The process checks configured issuers' leaf and intermediate certificates.
A TLS connection requires at least one normally verified chain that also
passes the configured CRLs. A revoked certificate can cause `certificate revoked`.
The WARN event `outbound TLS connection refused` records the family, reason,
certificate's position, serial and issuer. A certificate whose issuer is
unconfigured is outside the local check, and a trust anchor is never checked
for revocation. The process makes no OCSP requests and downloads no CRLs.

Replace files before `NextUpdate`. A stale list allows the process to start
but refuses affected TLS chains with `issuer revocation list stale`. Invalid
or unreadable files prevent startup. While running, Artifactweave rereads the
configured paths once a minute. A successful update applies without a restart
and retires old connection pools. An invalid or unreadable replacement, or one
that would roll back a list or remove an active issuer, leaves the previous
complete set in force and publishes `outbound TLS CRL reload refused`. The
previous list can still become stale. Keep the newest lists on disk when
restarting, since the remembered CRL sequence is process-local.


For generic remote HTTP retrieval, cache aliases, Read-only access and upstream error
behavior, see [generic remote repositories](remote-repositories.md). The native remote
adapter guides cover [Maven-family](maven-remote-repositories.md),
[Docker/OCI/Helm OCI](registry-remote.md), [npm](npm-remote.md),
[Python](pypi-remote.md), [NuGet](nuget-remote.md), [classic Helm](helm-remote.md),
[Terraform modules](terraform-remote-modules.md) and
[providers](terraform-remote-providers.md). P9 qualification is recorded in
the [sign-off ledger](../testing/phase9-signoff.md).
