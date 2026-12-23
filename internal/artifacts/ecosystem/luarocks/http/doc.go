// Package luarockshttp serves local and federated LuaRocks repositories
// through the native flat rocks-server URL and the native upload API, and
// remote and virtual ones through the same URL, on Artifactory's
// /artifactory/api/luarocks/{repo} prefix: the manifest files and the
// rockspecs and rocks they name, and the upload client's tool version,
// rockspec check and rockspec and rock uploads. The file rules and the
// index are the format package's (artifacts/ecosystem/luarocks); this
// package answers HTTP with them.
//
// # Role
//
// artifacts module, ecosystem layer: the native LuaRocks protocol (local,
// remote, virtual and federated) of the LuaRocks slice. It is named
// luarockshttp so that it does not shadow net/http. Outside tests, only its
// own http subtree, the module's http adapters and app may import it
// (decision 0044, dependency rule 9).
//
// # Inputs
//
//   - Driving: the server, which mounts Protocol through the router kit
//     (pkgroute) for repositories of package type luarocks.
//   - Driven: the router kit (pkgroute.Kit), whose store (pkgroute.Store)
//     the handlers also reach through DB(), and which resolves the
//     repository and the caller, checks permissions, reads multipart
//     uploads, stores uploaded files and their signatures through the item
//     service, where the format's hooks admit them, reads the package
//     index, items and blobs, walks a virtual repository's members
//     (MergeMembers, Collect) and logs a member it passes over for a
//     fault, serves items and writes errors; the core virtual package
//     (artifacts/core/virtual), which names a virtual repository's
//     deployment repository; the remote source service,
//     which fetches a remote's upstream manifests and rocks into the remote
//     cache; and the format package, whose rules parse every file name,
//     check every upstream file and map upload version ids, and whose
//     Merger merges a virtual repository's members' manifests.
//
// # Outputs
//
//   - Protocol and Options: the routes, the source of each repository
//     class and the Artifactory error profile.
//   - Answers: a manifest file or a stored file (GET and HEAD of a path);
//     the tool version (api/tool_version); a rockspec check
//     (api/1/{key}/check_rockspec) naming the module and its version id
//     when they exist; a rockspec upload's JSON (api/1/{key}/upload), with
//     the version id and the module URL; and a rock upload's success
//     (api/1/{key}/upload_rock/{versionID}).
//   - RedactAPIKey: a path with the upload API's key replaced, which the
//     server's access and panic logs record instead of the path.
//
// # Invariants
//
//   - Reads take the read grant and uploads the write grant on the
//     repository; through a virtual repository, which no permission target
//     can name, the members' grants decide instead. An uploaded rockspec needs a valid root rockspec file
//     name (400); a rock's version id must name a stored version (404) whose
//     package and version its file name gives (400). A signature,
//     rockspec_sig or rock_sig, must be <file>.asc of at most 1 MiB (400)
//     and is kept as that file's sidecar.
//   - A remote reads the upstream manifest and manifest-5.1 to manifest-5.5
//     as bounded Lua tables (32 MiB, 200,000 fields and a depth of 24),
//     never running them, and answers each filtered by the caller's read
//     grant; historical entries without a revision are left out. It
//     fetches a rock only when the current upstream manifest lists its
//     exact file name, and caches it only when it passes the format's
//     checks.
//   - A virtual repository reads its members in the package handlers' walk
//     (decision 0008, R1, R2), read at each request: local and federated
//     members before remote ones, priorityResolution first, nested virtual
//     repositories flattened, and a member listed twice, a cycle and a
//     member of another type skipped. Their manifests merge in that order
//     (luarocks.Merger), each filtered by the caller's grant on that
//     member, and need the read grant on the root of some member
//     (RequireRoot); the first member that holds an exact rock supplies it.
//     A member without the file, one the caller may not read and one whose
//     upstream fails or cannot be reached are passed over (R3), the last
//     with a warning [I], so a rock no member serves is the virtual
//     repository's 404. An upload goes to the default deployment
//     repository, local or federated, which the caller must be able to
//     write to (403), and without one answers 405 with Allow: GET and
//     7.x's message (R6).
//   - Remote and virtual reads take no query (400).
//   - A local or federated repository resolves, and so may queue the
//     manifest work for, only the names the work writes: manifest and
//     manifest-5.1 to manifest-5.5. Any other manifest-5. name, such as the
//     manifest-5.4.zip, and manifest-5.4.json under LuaJIT, that the client
//     asks for first, is served if stored and otherwise answers 404 "Could
//     not find resource" [I], after the same permission and download policy
//     checks.
//   - An upload whose stored content fails a read while it is checked
//     answers 500, never the 400 of a bad rock. So does a remote rock or
//     manifest whose cached copy fails a read while it is checked, or that
//     the server's storage fails to write or publish, never the 502 of an
//     upstream's bad content [I]
//     (https://github.com/weaveplatform/artifactweave/issues/1269), and a
//     manifest whose served copy fails a read as the route reads it
//     (https://github.com/weaveplatform/artifactweave/issues/1462).
//   - The download policy (decision 0032) is checked after Read permission
//     at the path a client asks for. A local or federated manifest is a
//     stored document 7.x reads through the download path, so a blackout,
//     or patterns that reject the manifest's own path, refuse it, while a
//     rock the patterns reject stays listed and only its download is
//     refused. A remote applies its own policy at the manifest or rock
//     asked for; the manifest lookup behind a rock download takes the
//     blackout alone. A virtual repository's own patterns refuse the
//     manifest or a rock with "No repository found to serve the request";
//     its manifest leaves out a member that is blacked out or whose
//     patterns reject the manifest, and a rock request passes over a
//     member that refuses the rock.
//   - Statuses and error texts stay byte-identical.
//
// # References
//
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (the router kit and format handlers); decision 0007:
//     docs/research/decisions/0007-remote-repositories.md (remote
//     repositories); decision 0008:
//     docs/research/decisions/0008-virtual-repositories.md (virtual
//     repositories).
//   - docs/testing/luarocks.md (the native operations, the remote and
//     virtual rules and the evidence), and docs/client-recipes/luarocks.md
//     (the client recipe, whose evidence includes
//     test/acceptance/luarocks_steps_test.go).
//   - JFrog LuaRocks repositories:
//     https://docs.jfrog.com/artifactory/docs/luarocks-repositories, and the
//     LuaRocks upload client:
//     https://github.com/luarocks/luarocks/blob/main/src/luarocks/cmd/upload.lua.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (ecosystem/luarocks) and "Package mapping" (the
//     mapping row).
//   - Plan: docs/implementation/plan.md#p9b-newly-identified-artifactory-formats
//     and #p9d-modular-monolith-migration, epic ECO
//     (https://github.com/weaveplatform/artifactweave/issues/943).
//   - https://github.com/weaveplatform/artifactweave/issues/684,
//     https://github.com/weaveplatform/artifactweave/issues/685,
//     https://github.com/weaveplatform/artifactweave/issues/686,
//     https://github.com/weaveplatform/artifactweave/issues/1050 and
//     https://github.com/weaveplatform/artifactweave/issues/1089
//
// # Status
//
// Implemented P9b (newly identified Artifactory formats). Moved here in P9d.
//
// # Testing
//
//   - luarocks_test.go (external, luarockshttp_test): native upload and
//     install from the manifest, refusals that never echo the upload key,
//     bad rocks and denied reads, manifests that follow delete, restore,
//     copy and reindex, the Lua version manifests' constraints, upload
//     validation and store faults.
//   - remote_test.go (external): the remote manifest's filtering and cache,
//     refused requests before any rock is fetched, invalid manifests and
//     rocks, refresh and zap without eager rock fetches, and unlisted or
//     broken upstream answers.
//   - remote_fence_test.go: the manifest's and the file's authority
//     rechecked when a remote rock is delivered.
//   - remote_manifest_test.go: the manifest parser, which keeps allowed
//     metadata, accepts dotted names, skips legacy versions and refuses
//     executable, ambiguous or invalid input without running Lua.
//   - virtual_routes_test.go (external): virtual manifest and rock
//     resolution in R1's order, nested members, cycles and member-only
//     readers, uploads to a local or federated deployment target, members
//     of another type passed over, queries and denied members, the
//     target's checks and grants, empty manifests and failing members
//     passed over, member changes at request time and store faults.
//   - virtual_test.go: the virtual source's refusal of a single-item
//     lookup, and manifest merging in member order.
//   - ../virtual_test.go: the Merger.
//   - policy_test.go (external): the download policy on the local, remote
//     and virtual manifests and rocks: blackout, patterns on the manifest
//     and on one rock, members passed over or left out, and the virtual
//     repository's own patterns.
//   - manifest_names_test.go (external): the manifest names the work does
//     not write answer 404 with no work queued and no fault, and keep their
//     refusals; a deployed manifest-5.4.zip is served; and the names the
//     work writes answer as before on every class.
//   - rock_read_test.go (external): a rock upload or item deploy whose
//     stored content fails a read answers 500 and stores nothing, while bad
//     rocks are still refused 400.
//   - remote_storage_test.go (external): a remote rock, and a refreshed or
//     re-admitted remote manifest, whose cached copy fails a read answers
//     500 and caches nothing, and so does a rock whose copy, entry or
//     transaction the storage fails to keep, or whose spool file cannot be
//     made, while a bad upstream rock still answers 502.
//   - remote_hook_fault_test.go (external): a remote rock whose version
//     sync meets a statement the store failed to run answers 500, logs it
//     once, caches nothing and leaves the circuit alone.
//   - served_copy_fault_test.go (external): a cached remote manifest whose
//     copy fails a read, as the cache checks it or as the route reads it,
//     answers 500, logs the fault once and stays cached.
//
// The @luarocks acceptance scenarios drive the luarocks client against
// local, federated, remote and virtual repositories.
package luarockshttp
