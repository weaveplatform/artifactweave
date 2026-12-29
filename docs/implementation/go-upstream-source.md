# Go upstream source and P10 handoff

Issue #633 implements `golang.GoSource` below HTTP routing. Construct it with the
application's existing authority-fenced `source.Service`, then pass the resolved
remote repository, current subject/access, project and visited source incarnations.
The wrapper rebuilds a trusted resource from the requested Go path; callers cannot
supply an external target or broaden permissions through resource fields.

| GOPROXY endpoint | Source classification | Validation |
|---|---|---|
| `module/@v/list` | Authoritative versions; metadata TTL | Canonical versions, optional RFC3339 timestamps, 4 MiB bound |
| `module/@latest` | Authoritative metadata; metadata TTL | Canonical version and `.info` schema |
| `module/@v/version.info` | Authoritative metadata; metadata TTL | Matching version, time and bounded JSON |
| `module/@v/version.mod` | Immutable artifact | Parsed module identity, Go's go.mod size bound |
| `module/@v/version.zip` | Immutable artifact | Go module ZIP rules, identity, paths, collisions, size and entry CRCs |

Case-decoded module identities are used for permissions and cache paths; the upstream
request uses Go's case-escaped module/version syntax. `.info` extension fields and
all accepted upstream bytes are preserved. Lists are never generated from the subset
of downloaded modules. ZIP validation stages a bounded private copy outside SQL and
extracts no files. Rejected or interrupted bodies cannot populate the cache, including
when persistence is disabled. Private credentials, origin isolation, checksum policy,
TTL, negative caching, offline/no-store, publication fencing and maintenance use the
shared source/transport/cache implementation.

## Errors and delivery obligations

The [Go GOPROXY protocol](https://go.dev/ref/mod#goproxy-protocol) treats upstream
404 and 410 as absence. The trusted `Resource.GoneIsMissing` opt-in maps both to
`kernel.ErrNotFound` and the ordinary negative-cache clock. It changes no other
protocol's 410 behavior. Authorization refusal, 401/403, throttling, transport faults,
invalid bodies and 5xx remain typed failures; they cannot become a missing member.

A P10 consumer must retain `Result.Revalidate` and run it immediately before delivery.
It calls `Result.Used` only after successful content delivery, closes every returned
stream, and preserves the original project and visited incarnation chain. A cache-only
read never enables upstream traffic. Any future virtual fallback policy must explicitly
distinguish absence from failures and cannot silently contact a VCS or public proxy.

## Evidence and remaining work

`internal/artifacts/ecosystem/golang/remote*_test.go` fetches every endpoint
through the real source and cache policy against controlled HTTP upstreams. It covers
escaped identities, exact bytes/digests, pseudo-versions, mutable metadata, immutable
files, negative TTL, 404/410 versus failure, private credentials, repository
isolation, permission and credential fencing, cancellation, interrupted/invalid
content and warm/offline reads. The existing
`internal/artifacts/ecosystem/golang/http` class gate retains 501 for direct remote
reads. GOV-02 now maps virtual PUT to the default deployment repository.
GOV-01 registers the remote source only for virtual member
reads and unions local/federated lists with authoritative upstream lists. Duplicate
versions keep the first member's line; list ordering and cross-member latest selection
are inferred cases for #216/P19. Member faults that the shared package walk passes over
are logged with their type and produce the virtual's 404 when no member serves it.

`test/acceptance/features/go.feature` now proves native `go mod download` and
`go build` through a virtual with an empty client cache, mixed local and private remote
dependencies, case escaping and a pseudo-version. After stopping the upstream and
clearing the client's module cache, the build succeeds from the remote cache. GOPROXY
names only artifactweave; no direct/public proxy or VCS fallback is configured.
`test/server/artifacts/golang/virtual_test.go` covers merged versions, latest, duplicate
precedence, missing modules/versions and the direct-remote and no-DDR guards.
GOV-02 also proves `jf go-config` using one virtual for resolve and deploy,
`jf gp` with build properties, `jf rt bp`, and a cold consumer build that resolves
the newly published module beside a private remote dependency. Identical immutable
files are accepted again; changed content is refused with 409. Permissions apply
to the default deployment member path. No default target answers R6's 405 with
`Allow: GET` and the virtual-specific message [I], tracked on #216.

VCS-backed Go remotes remain a P28 capability, with VCS machinery shared with P33. The
virtual-client evidence above disables checksum verification and qualifies GOV-01 reads
only.

## Checksum database

`SumDB.Resource` makes the trusted resource of `sumdb/sum.golang.org/latest`, `lookup/` and
`tile/8/` paths, read directly through a remote or through a virtual's first usable remote
(decision [0035](../research/decisions/0035-go-modules.md#the-checksum-database)). It goes to
the database's own host: `Resource.SeparateHost` keeps the read out of the repository's
assumed-offline state and of Smart Remote, so neither host's outage stops the other's reads.
`test/server/artifacts/golang/sumdb_test.go` proves the bytes, cache lifetimes, credentials
and outages, and `test/acceptance/features/go_sumdb.feature` a verified build with the
database reachable only through artifactweave, again with it stopped, and the refusal of a
module whose hash differs.

These tests prove artifactweave source behavior. Exact Artifactory response envelopes,
`.info` freshness and cache/permission behavior remain inferred comparison cases for
#216/P19; ADR0035 retains its existing status.

## GOV-01 before/after evidence

The checksum database rows here and under GOV-02 predate its proxy (above).

The same router probes ran on main `dcd46bf91` and the GOV-01 branch against
controlled members (no Artifactory instance). Native commands used the isolated
scenario's `GONOSUMDB=*`, `GOTOOLCHAIN=local`, `GOFLAGS=-modcacherw` and fresh caches.

| Request through the Go API | Main | GOV-01 |
|---|---|---|
| Virtual list, latest, version info/mod/zip | 501 | 200 |
| Virtual missing module / missing version | 501 | 404 with module/version text |
| Direct remote read | 501 | 501, same body |
| Virtual PUT | 501 | 501, same body |
| Virtual sumdb probe | 404 | 404 |

`@go_virtual` passes `go mod download`, `go build -mod=mod .`, then
`go clean -modcache` and another build with the private upstream stopped. Its ZIP
request count remains one across both builds. This establishes native virtual read
resolution; exact 7.x comparisons remain the inferred cases above.

## GOV-02 publish-through-virtual evidence

The native `@go_virtual_publish` scenario uses JFrog CLI 2.131.0 for both
`--repo-resolve go-virtual` and `--repo-deploy go-virtual`, publishes all three files
and build info, verifies the files in `go-local`, clears the Go module cache and
builds a consumer with the published dependency plus a private remote pseudo-version.
A repeat of the same publication succeeds; changed module content fails with 409.
Local/federated DDR server cases verify target-scoped permissions, properties,
deploy response and checksum headers, immediate virtual reads and no virtual-owned
upload. The no-DDR response is exercised for each version-file extension.

The same router probes on merged main `3232ff6a9` and GOV-02 returned:

| Operation | Main | GOV-02 |
|---|---|---|
| Virtual PUT zip / mod / info with DDR | 501 | 201, target-member deploy body/checksums |
| Same immutable file again | 501 | 201 |
| Changed immutable content | 501 | 409 |
| Caller without Deploy on DDR path | 501 | 403 |
| Virtual PUT without DDR (each extension) | 501 | 405, `Allow: GET`, R6 message |
| Read new version through virtual | 404 before publish | 200 immediately |
| Direct remote read / sumdb probe | 501 / 404 | 501 / 404 |
