// Package conanhttp serves the Conan revision protocol at
// /artifactory/api/conan/{repoKey}, for Conan 2 and for Conan 1 with
// revisions enabled: ping, the credential exchange and check, recipe
// search, recipe and package revision lists and latest revisions, file
// lists, file download and upload, package search, and revision deletion.
// A revision becomes visible once its conanmanifest.txt is uploaded, which
// is accepted only when its MD5 entries match the uploaded files or the
// unpacked archive. Revision paths and the write policy are the format
// package's (artifacts/ecosystem/conan); this package answers HTTP with
// them.
//
// # Role
//
// artifacts module, ecosystem layer: the native Conan revision protocol of
// the Conan slice. It is named conanhttp so that it does not shadow
// net/http. Outside tests, only its own http subtree, the module's http
// adapters and app may import it (decision 0044, dependency rule 9).
//
// # Inputs
//
//   - Driving: the server, which mounts Protocol through the router kit
//     (pkgroute) for repositories of package type conan, local, federated,
//     virtual or remote. A repository with forceConanAuthentication
//     challenges an anonymous caller first, and the repository's reindex
//     ({repoKey}/reindex) is a JFrog operation beside the protocol, which
//     the protocol reserves.
//   - Driven: the router kit (pkgroute.Kit), whose store (pkgroute.Store)
//     the handlers also reach through DB(), and which resolves the
//     repository and the caller, checks permissions, reads, stores and
//     deletes items and writes errors; the token contract in Options
//     (access/api), which issues the token a password login is exchanged
//     for; the remote source service (Options.RemoteSources), which fetches
//     upstream metadata and files into the remote cache; and the format
//     package.
//
// # Outputs
//
//   - Protocol and Options: the routes, the source of each repository
//     class, the reserved reindex path, the authentication challenge and
//     the Artifactory error profile.
//   - Answers: the JSON documents Conan reads (revision lists, latest
//     revisions, file lists, search results and package search maps), the
//     files, the token or user name as plain text, 201 for an upload and
//     200 for a deletion, which the client insists on.
//
// # Invariants
//
//   - A revision's files stay hidden until its manifest is stored, and a
//     package revision's until its recipe revision's manifest is stored
//     too. A manifest must list conanfile.py (a recipe) or conaninfo.txt
//     (a package), each entry must match an uploaded file or the unpacked
//     archive, and the archive may hold nothing the manifest does not
//     list.
//   - A revision file outside metadata/ is written once: different
//     content at the same path is refused with 409.
//   - A remote's metadata must be a complete, bounded JSON object before it
//     is cached, and every file it serves is pinned to the digest its
//     manifest gives; names and bytes reach a caller only through the
//     caller's permissions.
//   - A virtual repository reads its members in order, and uploads only to
//     its default deployment repository, which must be one of its members,
//     local or federated, and writable by the caller.
//   - The download policy (#1251), after read permission: a blacked-out
//     repository refuses the revision lists, latest revisions and file
//     lists before they are built, with the blackout's 404 naming the
//     request's path; the patterns do not refuse them, and they list a
//     revision or file the patterns reject. Every file, the manifest and
//     conaninfo.txt included, is checked at its own path, whether its
//     revision exists or not; a remote's lookups of a manifest for a
//     download or a list check its blackout alone. Searches keep their
//     answers, but a virtual repository's search passes over a blacked-out
//     remote member. A virtual repository leaves a blacked-out member out
//     of its revisions, passes over a member that refuses a file, and its
//     own patterns refuse a file with "No repository found to serve the
//     request".
//   - A password login gets a revocable token that lasts at most an hour;
//     a token login gets its own token back. The login's Basic user name
//     must name the authenticated user in any case
//     (accessapi.SameUsername, #1432), since the Conan client sends it as
//     typed. The login reads Basic as the authentication does
//     (accessapi.BasicCredentials, #1451), so a value 7.x reads no
//     credential from is never exchanged.
//   - Statuses and error texts stay byte-identical.
//
// # References
//
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (the router kit and format handlers); decision 0005:
//     docs/research/decisions/0005-authentication-and-tokens.md (the login
//     token's form and lifetime); decision 0007:
//     docs/research/decisions/0007-remote-repositories.md (remote
//     repositories).
//   - docs/testing/conan.md (connecting Conan 2 and Conan 1, the commit
//     marker, remote and virtual repositories, and the qualification).
//   - JFrog Conan repositories:
//     https://docs.jfrog.com/artifactory/docs/conan-repositories, and the
//     repository client support matrix:
//     https://docs.jfrog.com/artifactory/docs/repository-support-for-package-clients.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (ecosystem/conan) and "Package mapping" (the mapping
//     row).
//   - Plan: docs/implementation/plan.md#p31-native-build-and-plugin-repositories
//     and #p9d-modular-monolith-migration, epic ECO
//     (https://github.com/weaveplatform/artifactweave/issues/943).
//   - https://github.com/weaveplatform/artifactweave/issues/770,
//     https://github.com/weaveplatform/artifactweave/issues/1038,
//     https://github.com/weaveplatform/artifactweave/issues/1089 and
//     https://github.com/weaveplatform/artifactweave/issues/1432
//   - The Conan client's login: conan-io/conan, conan/internal/rest/
//     rest_client_v2.py, authenticate, which sends HTTPBasicAuth(user,
//     password) with the name as typed.
//
// # Status
//
// RUN-05 (#2365) Conan file uploads bypass the bounded-body deadline.
//
// Implemented P9c, which delivered the plan's P31 group (issues #770 to
// #775). Moved here in P9d.
//
// P10 (#1554): virtual walks use the shared engine, including nesting, cycles,
// duplicates, member permissions and pass-over warnings. Revision and search
// mergers use the shared visibility-aware cache; uploads check the default
// deployment target. A BEFORE_CREATE_TOKEN worker's refusal of a login
// answers 403 with its message (HOOK-08, #2263).
//
// # Testing
//
//   - validation_test.go: the credential exchange's boundaries (a Basic
//     user name in another case among them), manifest
//     parsing, permission errors, remote metadata checks and archive
//     safety.
//
// The routes are also tested end to end from test/server/artifacts/conan:
// conan_test.go; conan_client_test.go and conan_client_remote_test.go with
// the pinned Conan 2 and Conan 1 clients, which make conan-accept runs;
// conan_remote_test.go; and username_case_test.go, the login under any
// spelling of the user name.
package conanhttp
