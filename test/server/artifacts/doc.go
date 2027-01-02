// Package artifacts runs the artifacts management API on the assembled
// server: deploying, reading and deleting items with their checksums,
// properties and sidecars; the storage views and summary; the trash can;
// copy and move; build-info and promotion; the GET searches and AQL;
// reindex; repository configuration; remote sources and upstream searches;
// download redirects; multipart uploads; and idempotent build appends.
//
// # Role
//
// Test support: server-assembly suites for the artifacts management API,
// which drive the production router through HTTP requests. The package's
// owner in tools/citestselection/test_ownership.json is shared, so a change
// to it selects full CI. Its directory also holds the ecosystem suites, one
// package per format under test/server/artifacts/<type>.
//
// # Inputs
//
//   - The production router from test/server/support/harness, over in-memory
//     stores seeded by test/server/support: the admin user, whose password is
//     "pw", and the users, permissions and repositories each world adds.
//   - The worlds of fixture_test.go, which keep the names of the router
//     guards' fixtures in internal/app: the harness's item world
//     (newItemWorld); the guards' status fixture's users, repositories and
//     fixture files, with a token service and the multipart upload service
//     (statusFixture), without what only the guards' format, build, search,
//     overwrite, key pair, permission and token rows need; the repository
//     world over a store whose repository index can be made to fail
//     (newRepoWorld); and the identity world (newIdentityWorld). The router's
//     paths, media types, limits and messages that the tests name are
//     constants there, spelled as the router and its handlers spell them.
//   - The worlds that some files build for themselves: builds and their
//     promotion (aql_builds_test.go), searches (searches_test.go), Maven
//     layouts (searches_layout_test.go), a Maven upstream behind a fake
//     server (searches_upstream_test.go), reindex with a recording format
//     (reindex_test.go) and remote sources over stub backends
//     (source_test.go).
//   - PostgreSQL through internal/app/storetest for the cases that run on
//     it too (idempotency_sql_test.go, keyed_operations_test.go,
//     properties_long_test.go, streamed_lists_test.go); they skip without
//     Docker. SQLite in a file for the streamed lists and their memory
//     (streamed_lists_test.go, streamed_memory_test.go) and for reads
//     beside a held writer (busy_store_test.go).
//
// # Outputs
//
// Assertions only, one file or group of files per area:
//   - items_test.go: deploy and download, matrix parameters, checksum
//     policies and checksum deploys, folders, repository classes, deletes and
//     item permissions, and AQL find; aql_actions_test.go and
//     aql_builds_test.go: AQL delete, property updates and builds.
//   - storage_test.go, storage_list_test.go and storageinfo_test.go: file and
//     folder info, listings, properties, statistics, permissions and the
//     storage summary; mirrors_test.go: the blob mirrors in the summary and
//     their repair; metadata_stats_test.go and properties_long_test.go:
//     statistics writes and long property values.
//   - trash_test.go, trash_handlers_test.go and trash_views_test.go: the
//     trash can on and off, restore, empty and its storage views;
//     transfer_test.go: copy and move, archive explode, archive entries,
//     those of lost, unreadable and corrupt archives included, and folder
//     archive downloads.
//   - builds_test.go, builds_diff_test.go, builds_promote_test.go and
//     builds_routes_test.go: build-info publish, read, rename, diff,
//     promotion and retention; idempotency_test.go and
//     idempotency_sql_test.go: idempotent build appends and their replay;
//     keyed_operations_test.go: every operation that declares
//     Idempotency-Key, replayed once on SQLite and PostgreSQL.
//   - searches_test.go, searches_builds_test.go, searches_layout_test.go and
//     searches_versions_test.go: the GET searches; searches_upstream*_test.go:
//     searches that reach a remote repository's upstream.
//   - lead_file_test.go: the lead file of a package version, over the
//     in-memory store, SQLite and PostgreSQL: the captured answers, a stable
//     one of several candidates, and one 404 for a package that is missing
//     or not readable.
//   - reindex_test.go and reindex_remote_test.go: the reindex operations.
//   - repositories_test.go, repositories_format_class_test.go,
//     repo_environments_test.go and virtual_members_test.go: the repository
//     configuration API; repository_keypairs_test.go: a repository's
//     primary and secondary key pairs, on SQLite and PostgreSQL (#2769).
//   - virtual_order_test.go: the order a virtual repository's members
//     answer in, on downloads, the storage API, transitive AQL and the
//     remote=1 searches (decision 0008, R1 and R2).
//   - streamed_lists_test.go: Get Repositories without limit and the
//     dependency search, written from store pages (#1409), against the
//     bytes they collected, on the in-memory store, SQLite and PostgreSQL,
//     and their store faults before and after the first byte;
//     streamed_memory_test.go: the heap while a deep file list of 50,000
//     files, and the folder information of the folder holding them,
//     stream.
//   - busy_store_test.go: reads while another transaction holds SQLite's
//     writer (#2913): an item's properties answer at once, and a download,
//     which records itself, answers 503 with Retry-After once the store has
//     been busy for its timeout.
//   - source_test.go, source_listing_test.go, cache_maintenance_test.go and
//     smart_status_test.go: remote sources, browsing, cache maintenance and
//     the smart remote diagnostic.
//   - redirect_test.go, download_policy_test.go, folder_limit_test.go,
//     checksum_files_test.go, sidecar_rights_test.go, overwrite_test.go,
//     format_test.go and trace_test.go: download redirects and policies,
//     folder downloads, checksum and sidecar files, overwrite refusals, what
//     the format sees, and the trace endpoint.
//   - protocol_download_policy_test.go: native protocol downloads and
//     metadata under the download policy (issues 1237 and 1251).
//   - folder_archive_policy_test.go: the folder archive download's policy
//     (issue 1253).
//   - multipart_test.go: the JFrog CLI's multipart upload.
//   - repositories_paging_test.go and repositories_walk_test.go: Get
//     Repositories' limit and offset (#1367), and its next link, followed
//     from the first window to the last as an administrator, a partial
//     reader and anonymous (#1408).
//
// # References
//
//   - Decision 0004: docs/research/decisions/0004-storage-sql-metadata-and-blobs.md.
//   - Decision 0012: docs/research/decisions/0012-search-and-aql.md.
//   - Decision 0014: docs/research/decisions/0014-build-info.md.
//   - Decision 0029:
//     docs/research/decisions/0029-cdn-delivery-and-download-redirect.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     (test/server/<module> holds each module's server-assembly suites).
//   - Plan: docs/implementation/plan.md#p9d-modular-monolith-migration, epic
//     TST (https://github.com/weaveplatform/artifactweave/issues/945).
//   - docs/testing/server-test-ownership.md: how CI selection gives the
//     package an owner.
//   - https://github.com/weaveplatform/artifactweave/issues/1067
//
// # Status
//
// RUN-02 proves the storage property routes ignore request bodies.
//
// Implemented P3 (repositories, items, storage, copy and move, the trash can,
// the CLI's AQL and, with issue 91, multipart uploads), the mirror
// administration of P2b, P4b (download redirects), P5 (full AQL, searches and
// build-info), P8 (reindex) and P9 (remote sources, browsing, cache
// maintenance and upstream searches), with the idempotent build appends of
// decision 0043 in P9c. P9d moved the router-level tests out of the server
// root (TST-05); the tests that call unexported router code stay beside the
// router in internal/app as <name>_internal_test.go.
//
// P23 FND-03 (#2763) adds evidence_folder_test.go, over the in-memory store,
// SQLite and PostgreSQL: the .evidence folder of a repository read as any
// other path, every client write to it refused with 7.x's 403 and nothing
// stored, the operations on a whole repository passing it over, and no
// search or build operation finding it. Its files are stored through the
// artifacts module's evidence files port, as the evidence module does.
// P23 LIFE-01 (#2780) changes two of its statements: a copy that names a
// path below the folder as its source is refused as a move is, and an
// operation on a whole repository takes the evidence of the files it
// touches with them and leaves the rest of the folder.
package artifacts
