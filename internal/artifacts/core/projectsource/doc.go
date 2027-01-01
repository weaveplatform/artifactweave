// Package projectsource admits a project-scoped remote's reads of the
// repository shared with its project and serves them in process.
//
// # Role
//
// artifacts module, core layer: the share rules of a project-scoped remote
// and the transport that runs its upstream requests through this server's
// own routes. It is a sibling of artifacts/core/remote, which it imports
// for the source URL and the origin headers; remote reaches its share
// checks through functions the module root binds, never by import.
//
// # Inputs
//
//   - Driving: the source service (artifacts/core/remote/source), whose
//     Project hook is Source.Read; the credential resolver
//     (artifacts/adapters/upstream), whose ProjectSource is
//     Source.Transport; and artifacts/core/remote's Authority, whose Narrow
//     and CheckShare are Shares.Narrow and Shares.Check.
//   - Driven: the access module's projects contract (the share, its
//     revision and the projects' incarnations), nil on a server without
//     projects; Store, the shared repository and its remote source
//     identity; GateStore, which adds the remote's cache and the work queue
//     for Repositories; Source.Caller, the caller's current authority for a remote
//     source check; and Source.Handler, the router the module root holds
//     for the application, nil until it is bound.
//
// # Outputs
//
//   - Shares: Current, the share a remote reads through and the repository
//     it shares; Origin, one name for everything on the way there, for the
//     cache a read fills; Check, the share part of a read's revalidation; and
//     Narrow, the decider of an in-process request's caller narrowed to
//     what the share allows.
//   - Source: Read, which admits one read and fixes what the shared
//     repository may do for its caller; and Transport, the in-process
//     http.RoundTripper with the revision of what cached bytes depend on
//     beyond the remote's configuration.
//   - Store, what both read of the metadata store.
//   - Repositories, over a GateStore: the repository store for what answers
//     a caller from stored items, whose configurations say in Withheld that
//     a remote's share is gone or its cache is of a former source;
//     WithDecisions, one request's memory of those answers; and CacheOf,
//     which names a remote's source for the key of what is built from it.
//
// # Invariants
//
//   - A remote whose project lost the share, or whose shared repository is
//     gone or no longer connectable, is refused with source.ErrDenied; a
//     share made again since a read was admitted supersedes it.
//   - What a remote has cached is as unreadable as its source once the share
//     is gone, on every route and for administrators: the one place is the
//     permission decision, which Withheld reaches through port.Target. Only
//     reading is taken away, so the cache can be deleted and the remote
//     repaired. A remote that reads another project-scoped remote is
//     withheld with it.
//   - A cache holds files of one origin. A shared repository or a project
//     deleted and created again is another origin, at any step of a chain,
//     so sharing it does not give back what was cached from the one before:
//     the files stay withheld until the work they queue has removed them
//     (item.KindCacheRenewal). Repositories.Get waits for that, up to one
//     limit for a request and the in-process requests it makes, for a caller
//     who may read in the remote, and not once the work has failed. A cache with no recorded origin, as every one from before it was
//     recorded, is treated so too. A share taken away and given back is the
//     same origin and keeps the cache. A remote that was given a URL drops
//     what it read through its share the same way, by work the update queued
//     (item.KindCacheLeaving). A recorded origin that is lost withholds a
//     project-scoped remote's cache and never opens it. A remote with a URL
//     is asked about only while it says that it was project-scoped.
//   - A list leaves out a remote deleted while it is decided.
//   - Withheld is never stored, costs nothing for a repository that is not a
//     project-scoped remote and never was one, and is decided once per
//     request for one that is, without a read per item; a transaction
//     decides again. A revocation is seen by the next request, and by the
//     remote's own route at once (Shares.Check).
//   - The transport sends GET and HEAD, and the one read-only POST of a
//     Git LFS or AI editor extensions remote, to the shared repository's
//     host only. Nothing else leaves it, so a project-scoped remote never
//     deploys into the repository it reads.
//   - The inner request carries the caller and the narrowed decider, no
//     credential and no origin marker, and opens no socket: every route,
//     authorization and download check of the shared repository applies.
//   - A read that returns to a remote it came through answers as a file
//     that is not there.
//
// # References
//
//   - docs/implementation/project-remote-sources.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules" and "Placements accepted after the migration".
//   - docs/implementation/repo-layout.md, "Where new code goes".
//   - https://github.com/weaveplatform/artifactweave/issues/487 (owner
//     decisions 1, 5, 9 and 12) and
//     https://github.com/weaveplatform/artifactweave/issues/2703.
//
// # Status
//
// Implemented P19a (#487) in the module root. The share rules and the
// in-process transport moved here from the module root (DRIFT-03d).
//
// # Testing
//
// projectsource_test.go: the transport over a stub router (the caller, the
// headers, streaming, the read-only queries, a panicking handler and a
// caller that leaves), the share checks and their revision fences, and the
// store and projects failures while a read is admitted or its revision is
// built. repositories_test.go: which changes withhold a remote, chains and
// loops, the one decision per request, that no answer is stored, and the
// failures. origin_test.go: what changes a remote's origin and its revision,
// at each step of a chain, a cache withheld until it is renewed, one of
// documents alone too, the wait for that, who waits and how long in all, a
// remote that was given a URL, one deleted under a list, and CacheOf.
package projectsource
