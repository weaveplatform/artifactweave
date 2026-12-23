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
//     identity; Source.Caller, the caller's current authority for a remote
//     source check; and Source.Handler, the router the module root holds
//     for the application, nil until it is bound.
//
// # Outputs
//
//   - Shares: Current, the share a remote reads through and the repository
//     it shares; Check, the share part of a read's revalidation; and
//     Narrow, the decider of an in-process request's caller narrowed to
//     what the share allows.
//   - Source: Read, which admits one read and fixes what the shared
//     repository may do for its caller; and Transport, the in-process
//     http.RoundTripper with the revision of what cached bytes depend on
//     beyond the remote's configuration.
//   - Store, what both read of the metadata store.
//
// # Invariants
//
//   - A remote whose project lost the share, or whose shared repository is
//     gone or no longer connectable, is refused with source.ErrDenied; a
//     share made again since a read was admitted supersedes it.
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
// built.
package projectsource
