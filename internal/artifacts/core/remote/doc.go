// Package remote decides how a remote repository read is served: from cache,
// by revalidation, by an upstream fetch or from a negative entry. It holds
// the shared retrieval and cache policy, upstream discovery and folder
// listings, and the vocabulary that the upstream transport, Smart Remote and
// the format slices' upstream rules share with it.
//
// # Role
//
// artifacts module, core layer: the remote retrieval decision, with no HTTP
// client code. The transport (artifacts/adapters/upstream) implements the
// Upstream and Registries ports declared here; Smart Remote
// (artifacts/core/remote/smart) reaches the policy through Interceptor and
// the WithSmart mark; the format slices plug their upstream rules into the
// policy's hooks. None of them is imported back (decision 0044).
//
// # Inputs
//
//   - Driving: the source service (artifacts/core/remote/source), which
//     reads a remote repository through Policy.Read once it has authorised
//     the request; the listing and discovery callers; Smart Remote; and the
//     format slices' upstream rules, which call the policy's exported
//     checks.
//   - Driven: the Upstream and Registries ports, for every upstream
//     exchange; source.Request and source.Permit, the authorised request
//     and its source identity; the store, through Store (transactions, the
//     remote cache, repositories, items, the work queue and leases), which
//     Policy.Store holds, CheckCurrent is handed and Smart's and the Maven
//     slice's companion queues are built on, while a Discovery keeps only
//     the remote cache's reader; the item service and its format registry,
//     which publish what a fetch admits; and the policy hooks the
//     application installs (Fetch, GitFetch, PrepareUpload,
//     ProjectResponse, Options, CheckCurrent and Smart).
//
// # Outputs
//
//   - One artifactweave_remote_cache_reads_total result per completed
//     policy read. The offline gauge reads in-memory deadlines only.
//     artifactweave_remote_offline_transitions_total counts committed
//     changes. Removing a repository drops its gauge. Counters remain
//     until restart.
//   - Store, the store Policy.Store holds. It names no access store.
//   - Policy, its Read and the exported checks the slices and Smart call
//     (Check, CacheKey, FlightKey, ReadEntry, Acquire, State, Cooldown,
//     RecordFailure, RecordResponse), with PolicyError, ResponseError,
//     TransportRequest, MetadataContext, MustNotStore and EagerKey.
//   - Discovery, NewDiscovery and DiscoveryScope; the folder listings
//     (FolderListing, MappedFolderListing, ListFolder, ListMappedFolder,
//     ListingEntry, ListingBudget); SmartPeer and ParseSmartPeer.
//   - The ports and hooks: Upstream, Connection, Options and Request;
//     Registries, RegistryClient and ErrRegistryDenied; Outbound,
//     WithOutbound and OutboundFrom; Interceptor, WithSmart and SmartActive.
//   - Authority, the caller authority and the fences of a remote read,
//     whose methods the module root binds: Guard, SourceCaller and
//     ContentCaller, and Identity, Revalidate and CheckCurrent, with
//     AuthorityStore. PolicyKey, the key the cache identities derive from,
//     with PolicyKeySetting and PolicyKeyStore.
//   - The shared vocabulary: the remote: sentinels (ErrURL, ErrRequest,
//     ErrRedirect, ErrConfiguration, ErrClosed, ErrConnection, ErrSecurity
//     and ErrBusy), BaseURL, CheckedURL, Origin, Port, RetryAfter, Admission
//     and FlightGroup.
//
// # Invariants
//
//   - Callers authorise the repository and path before consulting either
//     cache or upstream; the policy only rechecks that authority
//     (CheckCurrent) before it publishes.
//   - Core imports neither the transport (artifacts/adapters/upstream) nor
//     Smart Remote; both import it.
//   - Cache aliases and explicit offline mode make no upstream call, and
//     nor does a read while the upstream is assumed offline, which serves
//     the copy the cache holds, however old, or misses with
//     source.ErrAssumedOffline
//     (https://github.com/weaveplatform/artifactweave/issues/1601).
//   - Only a caller with Deploy/Cache on the cache path fills the cache
//     (source.AuthorizeFill); one with Read alone is answered from the
//     upstream's info, and nothing the upstream sends it is kept
//     (https://github.com/weaveplatform/artifactweave/issues/1587).
//   - A HEAD on a resource the cache keeps fills it as a GET does, in the
//     GET's flight, and is answered from the kept copy; only a read that
//     keeps nothing and a checksum request's HEAD send the upstream a
//     HEAD, and nothing is published from an upstream HEAD alone
//     (https://github.com/weaveplatform/artifactweave/issues/1391).
//   - The sentinel texts, cache key terms and remote. log names stay
//     byte-identical, and so does the persisted setting name
//     PolicyKeySetting: renamed, the next start would mint a new key and
//     change every remote cache identity.
//   - Authority never imports the share rules (artifacts/core/projectsource,
//     which imports this package) or the transport: the module root hands
//     it Narrow, CheckShare and StoreFault as functions.
//   - A failure of the server's own storage while the cache keeps a file
//     (item.StorageFault: a failed open or read of the copy under check,
//     the 304 re-admission's read of cached metadata included, or a failed
//     write of the copy or store call that publishes it) is no upstream
//     failure: PolicyError passes it on where the error it brought about
//     would answer a 502 that serves no stale copy and that the
//     assumed-offline circuit does not count, and otherwise maps that
//     error as before
//     (https://github.com/weaveplatform/artifactweave/issues/1269).
//   - A statement failure while publishing an existing copy's validation
//     clock is local storage work. It retains its cause and answers as a
//     server fault even when the driver wraps a timeout, while the request
//     is still live; store verdicts and ended requests keep their prior
//     mappings (https://github.com/weaveplatform/artifactweave/issues/1704).
//
// # References
//
//   - Decision 0007: docs/research/decisions/0007-remote-repositories.md.
//   - docs/implementation/remote-cache-policy.md and
//     docs/implementation/remote-retrieval-contract.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Remote is split fully" and "Names the migration introduces".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Remote and virtual repositories" (core/remote).
//   - Plan: docs/implementation/plan.md#p9-remote-repositories and
//     #p9d-modular-monolith-migration, epic RMT
//     (https://github.com/weaveplatform/artifactweave/issues/942).
//   - https://github.com/weaveplatform/artifactweave/issues/1026,
//     https://github.com/weaveplatform/artifactweave/issues/1027 and
//     https://github.com/weaveplatform/artifactweave/issues/1091
//
// # Status
//
// P18 measures remote cache reads and assumed-offline state.
//
// Implemented P9. Moved here in P9d, which narrowed Policy.Store to Store
// (https://github.com/weaveplatform/artifactweave/issues/1091). P15
// DIST-02 (#2094) refuses, on an edge, a read through a remote that is
// not a Smart Remote while its upstream is not assumed offline (edge.go).
// P17 HOOK-10 (#2265) runs the remote Workers (hooks.go): Policy.Hooks,
// an artifacts/api.RemoteHooks, runs BEFORE_REMOTE_INFO and
// BEFORE_REMOTE_DOWNLOAD through Request.Hooks just before each upstream
// exchange, refuses a STOP as a WorkerRefusal that leaves no cache or
// failure state, keeps a hooked read out of the flight, and hands each
// committed fill to AFTER_REMOTE_DOWNLOAD. P17 HOOK-11 (#2266) adds the
// alternative actions at the same seam: ALT_REMOTE_PATH in fetchResponse,
// once per read, whose checked path becomes every exchange's
// Request.Path while the cache key stays the requested path;
// ALT_ALL_RESPONSES and ALT_RESPONSE on each response fetch, directOnce
// and info receive (responded); and ALT_REMOTE_CONTENT before fetch or
// directOnce admits a 200's body (admitContent). Their STOPs record
// nothing either. They support no replacement response or content.
//
// The caller authority (authority.go) and the remote policy key
// (policy_key.go) moved here from the module root (DRIFT-03d).
//
// # Testing
//
//   - Most tests are an external test package (remote_test) over a fake
//     upstream (fakeupstream) and a pool from upstreamtest: policy_test.go
//     holds the policy fixture, with policy_fault_test.go,
//     policy_format_test.go, cache_maintenance_test.go,
//     metadata_response_test.go, module_location_test.go,
//     cold_head_test.go, a HEAD that fills the cache, fill_test.go, a
//     caller who may not fill the cache and an upstream assumed offline,
//     storage_fault_test.go, a failed read, write or publication of the
//     cache's own copy, a Hex tarball's Deployed hook among them,
//     state_fault_test.go, a failed read or write of the availability
//     state the circuit keeps; and
//     discovery_test.go, discovery_contract_test.go, listing_test.go and
//     listing_smart_test.go cover discovery and listings. helpers_test.go
//     holds their small helpers, and export_test.go opens the policy's
//     unexported parts to them. hooks_test.go runs the remote Workers'
//     hooks around the exchanges, their refusals, headers and warnings,
//     the flight separation, the after-download hand-off and no
//     allocation without workers; hooks_alt_test.go runs the alternative
//     actions: the order of all seven, the alternative path and the paths
//     it refuses, each STOP without a trace, ALT_RESPONSE's statuses and
//     ALT_REMOTE_CONTENT's.
//   - authority_test.go holds the guard, the permission path a
//     revalidation asks and the fence's storage fault, and
//     policy_key_test.go the key's first-start initialization under
//     concurrency; the content caller is exercised by artifacts/core/pull's
//     runtime_test.go and the bound fences by the module root's tests.
//   - flight_test.go, rules_test.go, rules_nostore_test.go,
//     listing_parse_test.go, protocol_test.go and smart_peer_test.go are
//     in-package unit tests of the flight group and the admission, the
//     cache rules and the upstream no-store the cache keeps, the listing
//     parsers, the protocol paths and the Smart peer parser.
package remote
