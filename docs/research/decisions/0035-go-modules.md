# 0035: Go modules

Status: Accepted (2026-12-14)

Implementation status (2026-12-14): **implemented in P7 (Done 2026-10-19)** ([Build status](../../implementation/plan.md#build-status)).
Remote source reads were implemented in P9 (Done 2026-10-22, [P9 sign-off](../../testing/phase9-signoff.md)). For virtual behaviour delivered in P10, the Build status reads “Implementation delivered; qualification in progress” ([P10 sign-off](../../testing/phase10-signoff.md)).
P19 owns the outstanding Artifactory comparisons on [#216](https://github.com/weaveplatform/artifactweave/issues/216), and P28 owns VCS-backed resolution, with P33 sharing the VCS transport. The checksum database proxy was delivered in P23 ([#2776](https://github.com/weaveplatform/artifactweave/issues/2776)).

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 26 section 8](../26-go-modules.md#8-artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

## Context

The go command fetches modules through the GOPROXY protocol, and `jf go-publish` deploys
them to Artifactory's `/api/go/<repo>` with one PUT per file. JFrog documents no REST
operation for either, Artifactory's Go handler is closed source, and its documentation
covers only client set-up. Decision [0032](0032-package-format-handlers.md) fixes how a
format plugs in, decision [0003](0003-repository-model.md) what a remote or virtual
repository answers before P9 and P10, and decision [0018](0018-package-index.md) the
package index; this decision fixes what a local Go repository answers and stores.
[Research 26](../26-go-modules.md) holds the facts, and its section numbers are cited below
as R26.

## Decision

### Packages and routes

The HTTP layer is `internal/artifacts/ecosystem/golang/http`, mounted through the protocol router kit of
decision 0032 at `/artifactory/api/go/{repoKey}/`. Path decoding, validation, version
selection and the package-index hooks are `internal/artifacts/ecosystem/golang`, built on
`golang.org/x/mod/module` and `golang.org/x/mod/semver`.

After the repository key, a path is split at its last `/@v/` or `/@latest`. A module path
cannot contain `@` (R26 1.2), so the split is unambiguous:

| Method | Path | Answer |
|---|---|---|
| `GET`, `HEAD` | `<module>/@v/list` | The listed versions (below) |
| `GET`, `HEAD` | `<module>/@v/<version>.info` | The version's `.info`, stored or synthesised |
| `GET`, `HEAD` | `<module>/@v/<version>.mod`, `.zip` | The stored file |
| `GET`, `HEAD` | `<module>/@latest`, `<module>/@v/latest.info` | The latest version's `.info` |
| `PUT` | `<module>/@v/<version>.zip`, `.mod`, `.info` | A deploy (below) |
| `GET`, `HEAD` | `sumdb/sum.golang.org/supported`, `latest`, `lookup/<module>@<version>`, `tile/8/<L>/<K>[.p/<W>]` | The checksum database, through a remote or virtual repository (below) |

Any other path answers 404, and any other method on a listed path 405.

### Module paths, versions and storage

A module path or version in a URL is decoded with `module.UnescapePath` or
`module.UnescapeVersion` when it contains `!`, and taken as written otherwise. The go
command sends the case-encoded form and `jf` the plain one (R26 1.3, 3.1); both name the
same version. A path that fails to decode answers 404 on a read and 400 on a PUT.

A version is stored at `<module>/@v/<version>.<ext>` with the module path and version
**not** case-encoded, as `jf go-publish` sends them **[I]**. 7.x's Jira evidence is mixed
(RTFACT-17178, RTFACT-18624, RTFACT-18874, RTFACT-29358, RTFACT-29360; R26 section 6).

### Reads

**A version is visible** to Go reads once both its `.mod` and its `.zip` are stored. Until
then every Go read of it answers 404, and its files stay reachable through the item API.

- **`@v/list`** answers `text/plain; charset=utf-8`, one line per version, each ending in
  `\n`, in ascending semantic-version order. It holds every visible version of the module
  whose `.mod` the caller can read, pseudo-versions included. A line is
  `<version> <time>`: the `Time` the version's stored `.info` gives, or else the time a
  synthesised `.info` gives (below), in RFC 3339 and UTC. A module with no readable visible
  version answers 404.
- **`.info`** serves the stored `.info` as it is, through the item download path. When none
  is stored, the answer is synthesised as `{"Version":"<version>","Time":"<time>"}` with
  `Content-Type: application/json`, where the time is when the version was created in the
  package index, in RFC 3339 and UTC. A `.info` request for anything but a visible
  canonical version, such as a branch name, answers 404.
- **`.mod` and `.zip`** are served through the item download path, so decision
  [0029](0029-cdn-delivery-and-download-redirect.md)'s redirect, `Range` and the download
  counts apply. A `.mod` is never synthesised.
- **`@latest` and `@v/latest.info`** answer the `.info` of one visible version the caller
  can read, chosen as the go command prefers (R26 1.3): the highest release; when there is
  none, the highest pre-release that is not a pseudo-version; when there is none, the
  pseudo-version with the latest time it encodes (`module.PseudoVersionTime`). With no such
  version the answer is 404. `@v/latest.info` exists because `jf go` asks for it (R26 1.3).

### Deploys

`PUT .../<module>/@v/<version>.<ext>[;key=value...]` deploys one file.

- **Checks**, each answering 400 with the reason. The first three are the **path checks**:
  - `<ext>` is `zip`, `mod` or `info`;
  - `module.Check(module, version)` passes and the version equals
    `module.CanonicalVersion(version)`;
  - a `+incompatible` version is v2 or later. The go command refuses one below v2, which
    `module.Check` accepts, and on a module path without a `/vN` suffix `v1.0.0` and
    `v1.0.0+incompatible` would be two versions the package index orders as one;
  - a `.info` is a JSON object of at most 64 KiB whose `Version` equals the path's version,
    and whose `Time`, when present, is RFC 3339.

  The contents of a `.zip` and a `.mod` are not inspected.
- **Properties:** the matrix parameters become properties, decoded as on the item routes;
  `go.version` is stored like any other. The server adds none of its own.
- **Checksums:** the `X-Checksum-Sha1`, `-Sha256`, `-Md5` and `X-Checksum` headers are
  checked as on the item routes.
- **Answer:** 201 with the item routes' deploy JSON and the `X-Checksum-Sha256`, `-Sha1`
  and `-Md5` headers of the stored content (decision 0032's deploy helper).

**Republishing.** A version's `.zip` and `.mod` cannot change once stored:
- Different content (by SHA-256) over an existing `.zip` or `.mod` answers **409**, naming
  the module, version and file and saying that the version must be deleted to replace it.
  This holds on every write path into a Go repository: the `/api/go/` PUT, the item
  routes' PUT, and the target of a copy or a move, through the format hooks of decision
  0032.
- On the `/api/go/` PUT, the same content answers 201 and changes nothing but the
  properties, which are merged into the stored file's as a deploy over an existing file
  merges them.
- A `.info` may be replaced.

**Writes through the item routes** are stored whatever their path, as on any repository.
A file at `<module>/@v/<version>.<ext>` whose path passes the path checks is indexed; any
other file is stored and not indexed.

### Package index

This sets the Go part of decision 0018:
- **Package:** the module path, as stored, keyed by its repository.
- **Version:** the version string, created when its first file is stored.
- **Files:** the version's `.zip`, `.mod` and `.info`.
- **Order:** `CompareSemver` (`model.ComparatorFor(repo.Go)`). It drops build metadata, so
  `+incompatible` does not affect order; a module path admits either `vN.x.y` with its
  `/vN` suffix or `vN.x.y+incompatible` without one, never both, so no two versions
  compare equal. `@latest` selects with its own rule above.
- **Per-version metadata:** the `Time` the version's stored `.info` gives, read from its
  content when the `.info` is indexed. A `.info` that gives no RFC 3339 `Time` leaves none.
- **Derived work:** none. The version list and `@latest` are computed on read from the
  index (decision 0032).
- **Reindex:** rebuilds a repository's Go index from the files whose paths pass the path
  checks.

### The `go-default` layout

`go-default` is 7.x's `[orgPath]/[module]/@v/v[baseRev](-[fileItegRev]).[ext]`, with both
integration revisions `.*` (R26 4.2). It reads every stored version file: `v1.2.0-rc.1.mod`
as base revision `1.2.0` and file revision `rc.1`, a pseudo-version's timestamp and commit
as its file revision, and `v2.0.0+incompatible.zip` as base revision
`2.0.0+incompatible`. Go reads never use the layout; they read the package index.

### Errors

Every error under `/artifactory/api/go/` is plain text, `text/plain; charset=utf-8`, through
`apierror.ProfileText`: one English sentence naming the module and version where there is one.

| Status | When |
|---|---|
| 400 | a PUT fails its checks |
| 401 | authentication is needed, with the challenge of decision [0005](0005-authentication-and-tokens.md) |
| 403 | the caller lacks the permission |
| 404 | an unknown repository, a repository of another package type, an unknown or invisible module or version, a path that is no Go operation, and a `sumdb/` path nothing serves (below) |
| 405 | another method on a Go path |
| 409 | a `.zip` or `.mod` republished with different content |
| 501 | a direct remote Go request outside `sumdb/`, naming its class (decision 0003) |

### Permissions

- Reads of `.zip`, `.mod` and a stored `.info` need Read on that file, as on the item
  routes. A synthesised `.info` needs Read on the version's `.mod`.
- `@v/list` and `@latest` consider only versions whose `.mod` the caller can read.
- A PUT on `/api/go/` needs Deploy. Replacing a `.info` needs Delete as well, as an
  overwrite does on the item routes; repeating a `.zip` or `.mod` with the same content
  needs only Deploy. The item routes keep their own rule: an overwrite needs Delete,
  unless it declares the stored file's SHA-1 or SHA-256 and carries that content
  ([#400](https://github.com/weaveplatform/artifactweave/issues/400)).

### The checksum database

The first element of a module path must contain a dot, so `sumdb` never names a module. A
remote repository relays `sum.golang.org` under `<repo>/sumdb/sum.golang.org/`, as
Artifactory 7.x does (captured on 7.184.0, [research 46](../46-evidence.md)), and a virtual
one does so through its first usable remote in resolution order **[I]** (#216). No other
database is served.

- `supported` answers an empty 200 without asking the database, which has no such path.
  `latest`, `lookup/` and hash tiles of height 8 answer the database's bytes. Any other
  path, data tiles included, answers 404 without a request upstream.
- Requests are authenticated like module reads: 401 without credentials where anonymous
  access is off. They then need Read at `sumdb/sum.golang.org/...` on the remote, and
  Deploy/Cache to fill the cache, as for other remote content: without it, a path the cache
  does not hold answers 403 `Rejected artifact download request: User <user> is not
  permitted to deploy '<path>' into '<remote>-cache:<path>'.`, and one it holds answers 200
  (captured on JFrog 7.184.0). An anonymous caller gets 401 instead **[I]**.
- Every repository that cannot serve the database answers the 404 of a missing one, with the
  same body: a local or federated one, one of another package type, a blacked-out or
  project-scoped remote, a remote the caller may not read, and a virtual without a usable
  remote. The go command then tries its next `GOPROXY` entry or the database itself. A
  virtual passes over a blacked-out or project-scoped remote **[I]**; include and exclude
  patterns refuse no `sumdb/` path. Another method on a served path answers 405.
- The database is asked at its own host (`go.sumdb.url`), with the remote's proxy, timeout
  and offline settings but without its credentials, unless the host is the remote's own
  origin.
- Lookups and tiles are immutable and `latest` is metadata, each fresh for the `max-age` the
  database sends. If the database then cannot be reached, the kept copy is served, also on
  a remote with `hardFail`, as for any cached file. An offline remote serves what it has
  and answers 404 for the rest.
- An answer is checked for its shape and size before it is kept. Its signature is not
  checked: the go command does that with the key built into it.
- The database's 404 or 410 becomes artifactweave's own 404. An outage is a source error,
  never a 404, which the client would report as an unknown module. It leaves the remote's
  assumed-offline state alone, and that state never stops these reads.
- `go.sumdb.enabled=false` turns the proxy off: every `sumdb/` path then answers 404. The
  keys stand for 7.x's `artifactory.go.sumdb.enabled` and
  `artifactory.go.sumdb.url.override`; their names are **[I]**.

## Rationale

**Storage form.** `jf go-publish` deploys and records in its build-info the plain module
path and version (R26 3.1), so storing that form keeps the tree, the build's artifact paths
and AQL searches by path in agreement. Accepting both spellings on input costs nothing: `!`
is never part of a valid module path and upper case is never part of an encoded one.

**Visibility.** `jf` deploys `.zip`, then `.mod`, then `.info`. A version listed after the
first PUT would answer 404 for its `.mod` until the second; the go command takes 404 as
"not here", and with `|direct` would fetch the module from its source instead. Waiting for
both files closes that gap. `.info` comes last and is skipped against an Artifactory older
than 6.10 (R26 3.1), so it is synthesised when missing.

**No synthesised `.mod`.** The protocol's synthesised `.mod` is for code without a `go.mod`
fetched from its source, which only a remote meets (P9). `jf go-publish` refuses a project
without a `go.mod`, so a missing `.mod` means an incomplete deploy.

**`@v/list`.** A 7.x local repository dates each line from the version's `.info` and lists
the pseudo-versions `jf gp` pushed, since 7.8.1 ([J]
[RTFACT-21670](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-21670), R26 8). The
protocol's text asks a proxy to leave pseudo-versions out, but the go command does not need
it to (R26 1.3): it drops pseudo-versions from the list itself, so `go list -m -versions`
shows only tagged versions, and it reads the times only to choose among pseudo-versions
when `@latest` fails. Tested with go1.27.1, a list holding pseudo-versions with times
changes no version that `go list -m -versions`, `go list -m <module>@latest` or
`go get <module>@latest` picks.

**`@latest`.** The go command asks for it when the list holds no release or pre-release,
so the rule for pseudo-versions is what resolves a module published only at
pseudo-versions.

**Republishing.** `go.sum` and the checksum database pin a version's `.zip` and `.mod`
forever, so new content under an old version fails every client that has fetched it.
Refusing different content protects them. Accepting identical content lets a pipeline run
`jf go-publish` again after a later step failed: the `.zip` and `.mod` are the same and only
the `.info`'s time changes (R26 3.1). Refusing every republish would fail such a re-run at
its first PUT. Only a context string for AI agents in the JFrog CLI says Artifactory refuses
every republish (`GetAIDescription`, jfrog-cli #3503, R26 3.1). Neither the CLI's help nor
any JFrog source says so, so the claim is **[I]**. Departing from it is DV-039 in the
[deviations register](../../implementation/deviations.md).

**Plain-text errors.** The go command shows an error's body only when it is plain text
(R26 1.1).

**The checksum database.** The go command takes any answer other than 200, 404 or 410 to its
probe as the database being unavailable and fails (R26 2). A 403, or a 404 naming the reason,
would also tell a caller which keys are remotes, so all refusals share one 404. A 401 to a
request without credentials breaks no build that could read modules, since the go command
sends the `GOPROXY` URL's credentials with the probe. The database is not asked below the
remote's own URL, because a module proxy need not serve it: `proxy.golang.org` answers 404
there. A virtual does not go on to a second remote after a failure, since every remote asks
the same database.

**Layout.** A fresh 7.x instance defines `go-default` with `v[baseRev]`, as JFrog's own
7.38.8 export shows (R26 4.2). 6.20's `v[refs].zip`, which an instance upgraded from 6.x
keeps, contains a token its parser drops and matches no module file, so it is not bundled.

**Alternatives considered:**
- *Storing case-encoded paths*: `jf`'s PUT paths would need rewriting, and the build-info
  `jf` publishes would name paths that do not exist.
- *Listing a version once its `.zip` is stored*: opens the gap between PUTs described above.
- *Synthesising `.mod` as `module <path>`*: would serve a `go.mod` the publisher never wrote,
  whose hash then disagrees with any later real one.
- *Overwriting with Delete, as the item routes do*: a version's content could change under
  clients that have pinned its hash.
- *Validating `.zip` contents with `zip.CheckZip` on upload*: needs the stored zip read back
  in full. `jf` builds its zips with `zip.Create`, which enforces the same rules, and the go
  command checks every zip it extracts (R26 1.3).
- *The Artifactory JSON error envelope*: the go command would print only the status.
- *Leaving pseudo-versions out of `@v/list`, as the protocol's text asks*: 7.x lists them,
  and the go command picks the same versions either way.

## Artifactory 7.x check

The decision stands against 7.161.32. The 7.x Go notes concern remote repositories and VCS
providers (P9), and the current documentation confirms what the decision takes from it:
- publishing through `jf gp`;
- resolution from local and virtual repositories only;
- the checksum database properties
([research 26 section 8](../26-go-modules.md#8-artifactory-7x-check)).

Jira and the 7.x descriptors settle two points (research 26 section 8):
- A local repository's `@v/list` gives each version its `.info` time as a second field and
  lists pseudo-versions ([J] [RTFACT-21670](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-21670),
  fixed in 7.8.1), as `@v/list` above does.
- `go-default` is `[orgPath]/[module]/@v/v[baseRev](-[fileItegRev]).[ext]`, as bundled.

## P9 shared retrieval contract

Remote implementation follows the [shared retrieval contract](../../implementation/remote-retrieval-contract.md)
(#613): metadata-only zap, cache aliases with no upstream traffic, bounded synchronous
refresh, typed source errors and transient no-store responses. Retain raw upstream
metadata independently of local indexes, rewrite only the client representation and
preserve signed bytes. Its adapter/field matrix assigns this format's P9 tickets and
P10/later handoffs. #633 implements the [Go upstream source](../../implementation/go-upstream-source.md)
for every GOPROXY endpoint with shared policy and complete-body validation. Raw metadata
remains independent of the cached module index. Controlled source-contract tests pass;
P10 GOV-01 now serves virtual reads and proves a cold native build over local and
private remote modules, followed by an offline build from the remote cache. Local
behavior and direct remote class gates in this ADR are unchanged.

## Constraints

- Local deployment accepts a `.zip` of any size; the go command refuses one over 500 MiB
  when it downloads it. The remote source rejects archives beyond Go module ZIP bounds
  before cache publication.
- `go-default` does not match a module path with a single element, such as `example.com`
  (R26 4.2). Layout-based searches miss its versions; Go reads are unaffected.
- A synthesised `.info` gives the time of the deploy, not of the commit.
- `jf go-publish` writes `.info` times in local time followed by `Z` (R26 3.1), and they are
  served as written.
- A version whose deploy stopped between PUTs stays invisible until its missing file is
  deployed or the version is deleted.
- Direct remote Go routes retain 501 after the P9 source implementation; virtual Go
  reads are served by GOV-01 and GOV-02 maps PUT to the default deployment repository;
  VCS-backed remotes belong to P28, with P33 sharing VCS transport. Artifactory 7.x deploys through a virtual
  Go repository to its default deployment repository (JFrog's Go Modules page), so a
  `PUT` now follows that mapping, with the local publisher's immutable `.zip`/`.mod` rule and `.info` overwrite permission. Without a default deployment repository, the Go API answers R6's 405 and `Allow: GET` [I], recorded for #216.
- What Artifactory stores and answers in R26 section 6 is inferred and on the live-capture
  list (#216) for P19.

## Owned follow-up

P28 owns VCS-backed module resolution, including `go-import` policy and
private-provider/subgroup handling. It depends on P9/P10; VCS machinery is shared with P33.
It remains in [current Artifactory Go documentation](https://docs.jfrog.com/artifactory/docs/go-modules)
and is not superseded by the existing module implementation.

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).
This assignment describes planned work, not current runtime support.

## Verification

- `internal/artifacts/ecosystem/golang` unit tests: path decoding with encoded, plain and invalid
  spellings; each PUT check; visibility; `@v/list` and `@latest` over releases,
  pre-releases, pseudo-versions and `+incompatible`; the index after deploy, overwrite,
  delete, copy, move, restore and reindex, through the shared contract suite of decision
  0032 (#268).
- `internal/artifacts/ecosystem/golang/http` tests in the per-format status table and route × principal
  matrix of decision 0032: every status in the table above, `text/plain` error bodies, the
  201's `X-Checksum-*` headers, the identical republish and the 409, replacing a `.info`
  with and without Delete, and `sumdb/` answering a caller who may not read a remote as
  it answers a missing repository. `TestAccSumDBVirtual` and `TestAccSumDBRepositories`
  cover which repository answers, and `TestAccSumDBFillRefused` and
  `TestAccGoSumDBFillNeedsDeploy` who may fill the cache.
- `test/server/artifacts/golang` `TestAccGoSumDB*`: the checksum database's bytes, cache,
  credentials, outages and switch; `test/acceptance/features/go_sumdb.feature`: go builds
  verified through a virtual.
  `TestAccRepositoriesAndPaths` verifies that a version-list read answers 501 on a direct remote,
  200 on a virtual with a matching readable module, and 404 on a repository of another package type.
- Acceptance (decision [0015](0015-testing-and-acceptance.md)): the runner's Go toolchain
  with `GOPROXY` set to the repository and no `direct`, `GONOSUMDB` covering the test
  modules, `GOTOOLCHAIN=local` and `GOFLAGS=-modcacherw`. `jf go-config`, then
  `jf go-publish` with a build name and number and `jf rt build-publish`, then
  `go mod download` and `go get` of a module with an upper-case path element, a `/v2`
  module and a pseudo-version; a repeated identical `jf go-publish` succeeds, a changed one
  fails with 409; `jf go` resolves `@v/latest.info`.

## References

- [Research 26](../26-go-modules.md)
- Go Modules Reference, GOPROXY protocol: <https://go.dev/ref/mod#goproxy-protocol>
- Checksum database design: <https://go.googlesource.com/proposal/+/master/design/25530-sumdb.md>
- go1.27.1 `src/cmd/go/internal/modfetch/proxy.go`, `src/cmd/go/internal/web/http.go`
- `golang.org/x/mod` v0.42.0, `module/module.go`, `zip/zip.go`
- jfrog-client-go `0646d7b50f9a`, `artifactory/services/go/publish.go`
- jfrog-cli-artifactory `4a0f3827cfa0`, `artifactory/commands/golang/`
- <https://docs.jfrog.com/artifactory/docs/go-modules.md>
