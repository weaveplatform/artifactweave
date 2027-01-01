# 0038: NuGet repositories

Status: Accepted (2026-12-14)

Implementation status (2026-12-14): **virtual behaviour delivered in P10** ([P10 sign-off](../../testing/phase10-signoff.md)).
Local v2/v3 feeds and symbols are implemented in P8 (Done 2026-10-21), and remote feeds, symbols and cache maintenance in P9 (Done 2026-10-22) ([build status](../../implementation/plan.md#build-status), [P9 sign-off](../../testing/phase9-signoff.md)).
P10 reports “Implementation delivered; qualification in progress”. P19 owns the search limit (#1416), P28 owns the remaining queries, settings, layouts and symbol identities, P36 owns layout migration, and P28/P41 own the remaining native clients.

Checked against: **Artifactory 7.161.32** (SaaS 7.174.0) on 2026-10-19 ([research 29 section 18](../29-nuget.md#18-artifactory-7x-check), [#528](https://github.com/weaveplatform/artifactweave/issues/528)).

## Context

`dotnet`, `nuget.exe`, Chocolatey, PowerShell and the JFrog CLI publish and restore NuGet
packages through two protocols that Artifactory serves side by side: the v3 JSON API under
`/artifactory/api/nuget/v3/<repo>/` and the older v2 OData feed at
`/artifactory/api/nuget/<repo>/`, which also takes pushes and deletes. Artifactory 7.x added a
newer NuGet handler and, on top of it, Enforce Layout: a choice made when a repository is
created that normalises versions, refuses duplicates and opens the flat container
(`PackageBaseAddress`), which modern clients restore from. Decision
[0032](0032-package-format-handlers.md) fixes how a format plugs into the item service and the
router kit, decision [0018](0018-package-index.md) the package index, and decision
[0033](0033-persistent-work-queue.md) the work queue. This decision fixes what a NuGet local
repository stores, what both protocols answer and who may ask.
[Research 29](../29-nuget.md) holds the facts, cited below as R29 and a section number.

## Decision

### The normalised layout

Every NuGet local repository currently behaves as one created with Enforce Layout,
and there is no switch (DV-111, which #542 registers). P28 owns non-normalized mode
and its configuration contract, with migration support in P36. JFrog documents no
repository field for it: the REST schema, the configuration JSON and the Terraform
provider have none, and the UI sets it only at
creation (R29 10, 14). In practice:
- **Versions are normalised** by NuGet's rules, as JFrog's migration tool and Microsoft
  describe them (R29 10): leading zeros dropped, at least three numeric parts, a fourth part of
  0 dropped, build metadata dropped, the pre-release label kept with its case. `1.0` is
  `1.0.0`, `1.2.3.0` is `1.2.3`, `1.2.3.1` stays, and `1.0.0+abc` is `1.0.0`.
- **One file per version.** A package id, compared ignoring case, and a normalised version
  name at most one `.nupkg` in a repository. A second one is refused with 409, whichever
  route brings it (below).
- **The flat container** is always served (below).
- **Only valid packages are stored.** A `.nupkg` written to the repository must carry a
  readable `.nuspec` at the root of its zip, an id NuGet accepts (`^\w+([.-]\w+)*$`, at most
  100 characters) and a version NuGet can parse. "Packages that do not follow SemVer naming
  conventions cannot be published/uploaded to a normalized NuGet repository" (R29 10).

The read of the package is bounded as npm's is (decision [0034](0034-npm.md)): a zip of more than
2^20 entries, or a nuspec over 1 MiB, is not a valid package.

### Storage and the package index

- **The canonical path** of a package is `[<folder>/]<id>.<version>.nupkg`: the nuspec's id
  with its own case, then the normalised version. A push without a folder stores it at the
  repository root, which is where 7.x puts it and where `jf nuget push` looks for it to stamp
  its build properties (R29 1, 10). A push to `api/nuget/<repo>/<folder>` stores it in that
  folder.
- **Other routes.** A REST deploy, a checksum deploy, an archive's entry, a copy and a move
  that write a `.nupkg` into a NuGet local repository go through the same rules in `Admit`,
  inside the write's transaction:
  - a file that is not a valid package, or whose file name is not its canonical file name
    compared ignoring case, answers 409 with `The repository '<repo>' rejected '<path>':
    <reason>`. JFrog documents 409 for a name that breaks the conventions; the message is
    inferred **[I]**;
  - a version the repository already holds at another path answers 409, `The repository
    '<repo>' already contains <id> <version>`;
  - a write at the version's own path is an overwrite under the item routes' rules: it needs
    Delete, and the new content is read and indexed again. Its properties are cleared as for
    every overwrite (decision [0004](0004-storage-sql-metadata-and-blobs.md)) and set again
    from the new nuspec.
- **`.snupkg`** files follow the same rules, with `<id>.<version>.snupkg` as their canonical
  name, and are recorded as the symbols of their version (under "Symbols").
- **`.symbols.nupkg`** files, the legacy symbol packages, and every other file are stored as
  plain items, never indexed and never refused: 7.x stopped indexing legacy symbol packages
  in 7.90.5 (RTDEV-41067, R29 8).
- **The package index** (decision 0018): the package is the id lower-cased; its display id is
  the nuspec id of its newest version. The version is the normalised version, ordered by
  `model.CompareNuGet`. A version's files are its `.nupkg` and, when present, its `.snupkg`.
- **The per-version document** (`PackageVersion.Metadata`) caches the nuspec as stored, and
  what the feeds need from it: id, title, authors, owners, description, summary, release
  notes, copyright, language, tags, project, icon and licence URLs, licence expression,
  `requireLicenseAcceptance`, `minClientVersion`, dependency groups (target framework, id and
  range as written), package types and readme; the version as the nuspec wrote it; the
  package's SHA-512 and size; whether the version is SemVer 2 (under "Search and
  autocomplete"); and its deploy time. The feeds read the index and this document, never the
  properties.
- **Visibility.** A version appears in every feed once its deploy commits: the hooks keep
  the index current in the write's transaction. 7.x calculates NuGet metadata
  asynchronously today, so a client may not see a push at once (R29 12). JFrog intends a
  pushed package to be resolvable, and the delay is an artefact of its implementation, so
  this is not a deviation.

### Properties

On each indexed `.nupkg`, the format sets the `nuget.*` properties that Artifactory 6.20
defines, from the nuspec (R29 12). They need no Annotate.
- `nuget.id` (the nuspec id), `nuget.version` (the normalised version **[I]**), `nuget.title`,
  `nuget.authors`, `nuget.owners`, `nuget.summary`, `nuget.description`, `nuget.copyright`,
  `nuget.releaseNotes`, `nuget.projectUrl`, `nuget.licenseUrl`, `nuget.iconUrl` and
  `nuget.tags` (the nuspec's space-separated string), each one value;
- `nuget.requireLicenseAcceptance`, `true` or `false`;
- `nuget.digest`, the package's SHA-512 in base64, as the v2 feed's `PackageHash` gives it
  **[I]**;
- `nuget.dependency`, one value per dependency, `<id>:<range>:<target framework>`, with an
  empty framework outside a `<group>`, as RTFACT-31474 shows 7.x writing it.

An element the nuspec lacks leaves its property unset, and a reindex removes one that a
previous content set. Values are cut to 2400 UTF-16 code units, as for every property (#338).
Properties a user sets, the JFrog CLI's `build.*` among them, are left alone. Editing a
`nuget.*` property changes no feed, and a reindex writes it back from the nuspec.

### The v3 service index

`GET` or `HEAD` of `/api/nuget/v3/{repoKey}/index.json`, `/api/nuget/v3/{repoKey}` or
`/api/nuget/v3/{repoKey}/` answers `application/json`
`{"version":"3.0.0","resources":[...]}`, one entry per `@type`, each `{"@id","@type"}`. `<v3>`
below is `<base>/api/nuget/v3/<repo>` and `<v2>` is `<base>/api/nuget/<repo>`, both built from
the request's base URL (decision [0002](0002-spec-first-flat-crud-handwritten-item-paths.md)).

| `@id` | `@type` values |
|---|---|
| `<v3>/flatcontainer/` | `PackageBaseAddress/3.0.0` |
| `<v3>/registration/` | `RegistrationsBaseUrl`, `RegistrationsBaseUrl/3.0.0-beta`, `RegistrationsBaseUrl/3.0.0-rc`, `RegistrationsBaseUrl/3.4.0` |
| `<v3>/registration-semver2/` | `RegistrationsBaseUrl/3.6.0` |
| `<v3>/query` | `SearchQueryService`, `SearchQueryService/3.0.0-beta`, `SearchQueryService/3.0.0-rc`, `SearchQueryService/3.5.0` |
| `<v3>/autocomplete` | `SearchAutocompleteService`, `SearchAutocompleteService/3.0.0-beta`, `SearchAutocompleteService/3.0.0-rc`, `SearchAutocompleteService/3.5.0` |
| `<v2>` | `PackagePublish/2.0.0`, `LegacyGallery/2.0.0` |
| `<v3>/symbols` | `SymbolPackagePublish/4.9.0` |

- The registration hives and the search are at 7.x's paths, and `SymbolPackagePublish` is
  7.x's URL (R29 3). The flat container, autocomplete and publish URLs are not shown by any
  source and are chosen here **[I]**. The publish URL is the v2 root, where JFrog documents
  pushes and deletes (R29 2).
- **Absent from the local service index:** `Catalog/3.0.0` (nuget.org's own),
  `RepositorySignatures` (remote repositories can proxy upstream signatures), `VulnerabilityInfo` (no data to serve),
  the URI templates (`ReportAbuseUriTemplate`, `PackageDetailsUriTemplate`,
  `ReadmeUriTemplate`, `OwnerDetailsUriTemplate`, which point at web pages artifactweave does
  not have), `PackageStaging/1.0.0` and every `/Versioned` entry. The client needs none of
  them (R29 3).

### Flat container

- `GET {@id}{lower id}/index.json` answers `{"versions":[...]}`: the versions the caller may
  read, normalised and lower-cased, ascending. Every version is listed, since none is ever
  unlisted (under "Delete and relist"). A package with no such version answers 404, which the
  client reads as "no such package" (R29 4).
- `GET {@id}{lower id}/{lower version}/{lower id}.{lower version}.nupkg` serves the version's
  `.nupkg` through `ServeItem`, so the download policy and counts apply.
  `GET {@id}{lower id}/{lower version}/{lower id}.nuspec` answers the cached nuspec as
  `application/xml`.
- The id and version segments are matched ignoring case, and the version is normalised before
  the lookup: the .NET client sends a listed version in the case it was listed (R29 4).
- `HEAD` is served wherever `GET` is.

### Registration

- **Two hives.** `<v3>/registration/` leaves out SemVer 2 versions and `<v3>/registration-semver2/`
  includes them, as Microsoft defines `RegistrationsBaseUrl` and `/3.6.0` (R29 5). Both answer
  with `Content-Encoding: gzip` when the request accepts it, which covers the `/3.4.0` alias;
  the NuGet client accepts gzip on every request (R29 1).
- **The index**, `{hive}{lower id}/index.json`, answers `{"count","items":[...],"@id"}`. Its
  pages are never inlined, as on 7.x (RTFACT-30380, R29 5). Each page holds up to 128
  versions in NuGet order **[I]**, as `{"@id":"{hive}{lower id}/page/{lower}/{upper}.json",
  "count","lower","upper"}`. A package with no version the caller may read in that hive
  answers 404.
- **A page**, `{hive}{lower id}/page/{lower}/{upper}.json`, is answered for any bounds, as 7.x
  answers them (R29 5): every visible version from `lower` to `upper` inclusive, the bounds
  compared as NuGet versions ignoring case, as
  `{"@id","count","lower","upper","parent","items":[...]}`. Bounds that are not versions, or
  that hold no visible version, answer 404.
- **A leaf in a page** is `{"@id","catalogEntry","packageContent","registration"}`:
  - `@id` is `{hive}{lower id}/{lower version}.json`;
  - `packageContent` is `{hive}Download/{id}/{version}`, 7.x's form (R29 5), which serves the
    `.nupkg` through `ServeItem`;
  - `registration` is `{hive}{lower id}/index.json`. The hive is named once: the doubled
    `registration-semver2/registration-semver2/` that RTFACT-30380 shows is a 7.x bug, and
    nothing a client reads depends on it.
- **`catalogEntry`** has 7.x's fields (R29 5): `id`, `version`, `authors` (the nuspec's
  string), `description`, `listed` (always `true`), `requireLicenseAcceptance`,
  `packageContent` and `dependencyGroups`, each group `targetFramework` and `dependencies` of
  `id`, `range` (as the nuspec writes it) and `registration`. It adds `@id` (the leaf URL),
  which Microsoft requires, and, when the nuspec has them, `title`, `summary`, `tags`,
  `iconUrl`, `licenseUrl`, `licenseExpression`, `projectUrl`, `language` and
  `minClientVersion`. It also has `published`, the version's deploy time in ISO 8601 UTC.
  7.x leaves it out today, a gap JFrog tracks as an open request (RTFACT-27465,
  RTFACT-30380), and the field is in Microsoft's schema, so filling it is not a deviation.
- **The leaf document**, `GET {hive}{lower id}/{lower version}.json`, answers
  `{"@id","listed","packageContent","registration","published"}`, the fields 7.x's leaf has
  (RTFACT-27465) and `published`.
- **Computed on read** from the package index and the per-version documents, for the caller
  and the request's base URL. Nothing is stored and no work is queued, so the registration
  needs no `EnsureFresh`. Decisions 0032 and 0033 expected NuGet's registration pages to be
  queued derived work; this decision settles them as computed on read, as npm's packuments
  are.

### Search and autocomplete

- **Visible versions** in search, autocomplete, the registration and the v2 feed are those the
  caller may read, filtered further by the request:
  - search results include a pre-release only when `prerelease=true` (v3) or
    `includePrerelease=true` (v2 `Search()`); restore queries retain prereleases, as below;
  - a SemVer 2 version only when `semVerLevel` is 2.0.0 or more. A version is SemVer 2 when
    the version its nuspec wrote has a dot-separated pre-release label or build metadata, or
    when a dependency range has a bound that does, as Microsoft defines it (R29 6). The SemVer
    2 filter is not optional: 7.x's `artifactory.nuget.disableSemVer2SearchFilterForLocalRepos`
    currently has no equivalent; P28 owns the setting and its configuration surface.
- **`GET <v3>/query`** takes `q`, `skip`, `take`, `prerelease`, `semVerLevel` and
  `packageType`, and ignores `includeDelisted` and `supportedFramework`:
  - each whitespace-separated term of `q` must appear, ignoring case, in the id, title,
    description or tags of the package's newest visible version; an empty `q` matches every
    package **[I]**;
  - `packageType` keeps packages that declare a package type of that name, ignoring case; a
    package that declares none is `Dependency` **[I]**;
  - results are ordered by id ignoring case **[I]**; `skip` defaults to 0, `take` to 20 and is
    capped at 1000, nuget.org's cap **[I]**; a value that is no number takes its default;
  - the answer is `{"totalHits","data":[...]}`, each result with `id`, `version` (the newest
    visible), `description`, `summary`, `title`, `iconUrl`, `licenseUrl`, `projectUrl`,
    `tags` (the nuspec's split at spaces) and `authors` (split at commas) as arrays,
    `registration` (the index in the semver2 hive when
    `semVerLevel` is 2.0.0 or more, else in the other), `totalDownloads`, `packageTypes`
    (`[{"name"}]`) and `versions` (`version`, `downloads`, and `@id`, the leaf). Fields the
    nuspec lacks are left out; `owners` and `verified` are never sent.
- **`GET <v3>/autocomplete`** with `q` answers `{"totalHits","data":[ids]}`: the display ids,
  ordered, of packages with a visible version whose id starts with `q`, ignoring case
  **[I]**, which is how the client uses it (R29 6). With `id` it answers the visible versions
  of that id, ascending, in the same shape **[I]**. `skip` and `take` as for search.
- **No NuGet-specific rate limit** (owner decision, 2026-12-16,
  [#1416](https://github.com/weaveplatform/artifactweave/issues/1416)). 7.x added a rate limit for its
  NuGet search APIs in 7.125.4 (R29 6), and 7.161.26 has its two settings in `ConstantValues`:
  `artifactory.ph.nuget.search.rate.limit.calls.per.window` and
  `artifactory.ph.nuget.search.rate.limit.time.window.seconds`, both defaulting to 0 **[S]**. A limit of
  0 calls would refuse every search, so 0 means off: the limit is off by default. The NuGet package
  handler that applies them is closed code, so which endpoints it covers, how it counts and its
  refusal are not public **[I]**. artifactweave mirrors the default and offers no limiter; the shared
  request budgets apply. 7.161.26's separate `SearchRateLimiterServiceImpl`, a concurrency limit on
  `/api/search/...` that is off by default too, has no NuGet path.

### Push

- **Routes:** `PUT /api/nuget/{repoKey}` with or without a trailing slash stores at the
  repository root, and `PUT /api/nuget/{repoKey}/{folder...}/` in that folder, at any depth
  (R29 2).
- **Body:** `multipart/form-data`, read as a stream through the router kit's multipart helper
  (#532), chunked transfer included. The first file part is the package and later parts are
  ignored, as Microsoft specifies; a request with no such part answers 400. The size limit is
  the deploy path's.
- **Order of checks:**
  1. the caller, from `X-NuGet-ApiKey` or the request's credentials (under "Authentication");
  2. Deploy somewhere in the target folder, before the body is read, as npm's publish is
     checked first; a caller who may deploy nothing there is refused, 401 to an anonymous
     caller with the Basic challenge, 403 to another;
  3. a valid package (under "The normalised layout"), else 400, Microsoft's status for an
     invalid package; a symbols package (one whose nuspec declares the `SymbolsPackage` type)
     is refused with 400 here, since it belongs at `<v3>/symbols`;
  4. Deploy on the canonical path;
  5. a version the repository already holds answers 409 to every caller, administrators
     included, inside the write's transaction. It is what `--skip-duplicate` accepts and what
     Enforce Layout answers (R29 7);
  6. the item routes' own refusals (a blacked-out repository, the include and exclude
     patterns) with their statuses.
- **Success** answers 201 with no body, the status 7.x answers (R29 7); its body is inferred
  **[I]**.

### Delete and relist

- **`DELETE /api/nuget/{repoKey}/{id}/{version}`** removes the version: its `.nupkg` and its
  `.snupkg`, through the trash can. The id is matched ignoring case and the version is
  normalised. It is a hard delete, as on 7.x (RTFACT-16148, R29 7).
  - Delete is needed on each file, checked for all before any goes.
  - 204 with no body **[I]**, or 404 when there is no such version the caller may read, so a
    hidden version's existence is not revealed.
  - Any other number of path segments answers 404, as 7.x answers a delete through a folder
    (RTFACT-23310).
- **There is no unlisted state.** 7.x has none: unlisting and deprecation are open requests,
  and its registration always shows `listed: true` (R29 7). Every version is listed, no route
  unlists one, and no property does.
- **`POST /api/nuget/{repoKey}/{id}/{version}`**, the relist, answers 200 with no body to a
  caller with Annotate on the version, since the version is already listed and nothing changes
  **[I]**; 404 when there is no such version the caller may read.

### Symbols

- **`PUT /api/nuget/v3/{repoKey}/symbols`**, with or without a trailing slash, takes a symbols
  package in the push's multipart body. Anything else answers 400.
- It is stored at `<id>.<version>.snupkg` at the repository root, "flat and unrenamed" as 7.x
  stores it (R29 8), with the same checks as a push: Deploy on that path, and 201 with no body.
- Its package need not be present: JFrog documents pushing symbols alone (R29 8) **[I]**.
- A version that already has symbols answers 409 **[I]**. When `--skip-duplicate` skips a
  package, the client does not push its symbols (R29 7).
- **Symbol-server reads**: `GET` and `HEAD <v3>/<file>.pdb/<key>/<file>.pdb` serve
  extracted PDB bytes through `ServeItem`, including ranges, conditional requests and
  download policy. Unknown keys answer 404 in the NuGet envelope. Read is required on
  the derived path; Force Authentication applies before routing (R29 8).
- **Extraction**: deploying a local `.snupkg` through any item-service path queues extraction of each
  supported PDB at `.symbols/<file>.pdb/<key>/<file>.pdb`. Microsoft PDB v7 uses its
  information stream's GUID and unpadded hexadecimal age; Portable PDB v1.0 uses the
  GUID portion of its 20-byte `#Pdb` ID followed by `FFFFFFFF`, following Microsoft's
  SSQP conventions. Names and keys match ignoring case; stored names are lower-case and
  keys upper-case **[I]**. Legacy, malformed or unsupported PDB entries remain only in the
  original archive. Unsafe paths and non-regular entries are never extracted.
- **Ownership**: trusted package-version metadata records each source archive, its digest
  and its symbol keys/digests. Derived-item properties do not decide ownership. An upload
  reads its own archive and scans metadata; only changed winning content reopens a source.
  If several archives own one key, the lexically first source path wins; conflicting
  entries within an archive choose lexically first bytes **[I]**. Removing or overwriting
  that source selects a surviving owner, or removes the derived item when none remains.
  Copy and trash restore derive again, and reindex rebuilds manifests from source archives
  and removes orphan symbols. Derived symbols are excluded from replication.
- **Derived work**: the source transaction enqueues `nuget.symbols` keyed by repository.
  Existing persistent workers reconcile committed manifests through `Env.Derive` and
  `Env.Underive`; the symbol route requires Read, then waits for that work through
  `ResolveDownloadItem`/`EnsureFresh` before a missing-item lookup. A debugger therefore sees
  completed pushes and deletes even if a background worker has not run yet. Source
  mutations never hold locks on derived items, avoiding inversion during deletes and moves.
  Item transfers buffer format enqueue requests and flush them in `(kind, key)` order
  inside the same transaction, including nested transfers. This avoids opposite-direction
  moves acquiring destination/source work rows in opposite order on PostgreSQL. A failed
  hook or enqueue still rolls back both item mutations and queued work.
- **Bounds**: the existing 2^20 ZIP-entry cap applies. Actual extracted PDB bytes are capped
  at 64 MiB per entry and 256 MiB per symbol package; a new archive exceeding those bounds
  is refused with 409 by item admission **[I]**. These limits bound decompression and parser
  allocations, not the stored `.snupkg` size. The exact 7.x invalid-PDB, collision and
  limit behavior remains on #216.

### Authentication

- **`X-NuGet-ApiKey`** (#532) is read only on paths under `/artifactory/api/nuget/`, and only
  when the request carries no `Authorization` header. Its value is split at the first `:` into
  a user and a secret, which authenticate exactly as Basic credentials `user:secret` do: a
  password, an API key, or an access or reference token, with the same lock, suspension and
  expiry rules (decision [0005](0005-authentication-and-tokens.md)).
  - A value with no `:`, or with an empty user or secret, answers 401 with the Basic
    challenge. A NuGet client's refused password has the separate 403 described below. JFrog does not support a key alone
    (RTFACT-20340, R29 9). The client then retries with its stored credentials, if any.
  - The key is never logged. The access log records the user it named.
- **A NuGet client's refused password** answers 403 "Bad Credentials" with the Basic
  challenge, not 401 (#1465). 7.161.26's entry point answers 403 when the failure is a wrong
  password (`BadCredentialsException`), the `User-Agent` contains `nuget` in any case, and
  `Authorization` or `X-NuGet-ApiKey` is not blank: "Return 403 to nuget client if bad
  credentials error, if not the client keeps asking for credentials indefinitely on 401
  responses" (`ArtifactoryBasicAuthenticationEntryPoint.isAlreadyAuthedNuGetRequest`). The
  rule is the entry point's, so it holds on every route, not only the NuGet ones. A token that
  does not verify, a key without a password and a request without credentials keep their 401.
  `NuGet.Protocol`'s `HttpSourceAuthenticationHandler` asks its credential providers again on
  a 401, up to four times, and on a 403 only for a source configured with `PromptOn403`, so a
  403 ends the exchange. The 7.84.10 release note (RTDEV-37982) says a .NET client with wrong
  credentials got 500 "instead of a 401", which reads as 401 being the answer since; the open
  source entry point answers 403 to such a client, and artifactweave follows the source until
  P19 compares them **[I]**.
- **Bearer tokens** authenticate on the NuGet routes as everywhere else. RTFACT-29362 records
  7.50.3 refusing one there as anonymous, a bug closed without a fix (R29 9).
- **Force authentication.** On a repository with `forceNugetAuthentication: true`, an anonymous
  request to any route under `/api/nuget/{repoKey}/` or `/api/nuget/v3/{repoKey}/` answers 401
  with `WWW-Authenticate: Basic realm="Artifactory Realm"` before it is routed, whatever the
  anonymous user may read. That covers the symbols routes (RTFACT-29479). The item routes,
  `/artifactory/{repoKey}/...`, are not affected **[I]**.
- **Without it,** an anonymous request follows the permissions: feeds show what the anonymous
  user may read, and a download it may not read is refused with 401 and the challenge, as the
  item routes refuse it. With anonymous access on, a repository the anonymous user cannot read
  therefore needs force authentication before a NuGet client sends credentials, as JFrog
  documents (R29 9). 6.20's system property fallback, `artifactory.nuget.forceAuthentication`,
  and its anonymous root `GET`, `artifactory.nuget.allowRootGetWithAnon`, currently have
  no equivalent. 7.161.26 still declares both (`ConstantValues`), so P28 owns them,
  with their configuration surface (#1904).

### The v2 OData feed

The implemented subset is what `NuGet.Protocol` sends for restore and search (R29 11).
P28 owns the remaining Artifactory-supported grammar and aliases after contract
capture; this is not a promise to implement arbitrary OData:

- **The service document** at `GET /api/nuget/{repoKey}` and `.../` (`application/xml`), an
  AtomPub workspace with the `Packages` collection.
- **`$metadata`**, an EDMX document with the entity type `V2FeedPackage` and its properties
  (below), the entity set `Packages`, and the function imports `Search` and `FindPackagesById`.
- **`Packages(Id='<id>',Version='<version>')`**, one entry (`application/atom+xml;type=entry`).
  The id is matched ignoring case; the version is normalised, so build metadata after `+`,
  sent encoded or not, is dropped. A version the caller may not read, or none, answers 404,
  which the client treats as empty. Exact lookups include SemVer 2 versions without a
  `semVerLevel` parameter: the client sends none on this request.
- **`FindPackagesById()?id='<id>'`**, a feed (`application/atom+xml;type=feed`) of every
  visible version of the id, ascending. An id with no such version answers 200 with an empty
  feed, since the client fails on any other status here (R29 11) **[I]**. Prereleases are
  included unless `includePrerelease=false` is explicit: the client's restore query sends
  only `id` and `semVerLevel`, and must resolve prerelease ranges. `Packages()` likewise
  retains prereleases, while `Search()` defaults to stable versions.
- **`Search()?searchTerm=&targetFramework=&includePrerelease=`**, the visible versions of the
  packages the v3 search matches; `targetFramework` is ignored **[I]**.
- **`Packages()`** and `Packages`, every visible version.
- **Query options** on those three: `$filter` with `IsLatestVersion` or
  `IsAbsoluteLatestVersion`, and, on `Packages()`, the `substringof` clauses over `Id`,
  `Description` and `Tags` that the client builds; `$orderby=Id`; `$skip`; `$top`;
  `semVerLevel`. The substring expressions accept only the client's `tolower`,
  `ne null`, `and`, `or` and parentheses, with at most 16 KiB and 32 nesting levels. Any other `$filter`,
  `$select`, `$expand` or `$` option, unsupported ordering, repeated query parameter,
  or invalid/negative paging number answers 400 **[I]**.
- **Paging:** at most 100 entries a feed, with `<link rel="next">` carrying the next `$skip`
  and all query options. `$top` limits the whole result: a next link subtracts the entries
  already delivered from its remaining allowance. Without `$top`, links continue until
  no matching versions remain **[I]**.
- **`$count`** after `Packages()`, `FindPackagesById()` and `Search()` answers the count as
  `text/plain`, after visibility and query filters, before `$skip` and `$top` **[I]**.
- **`Download/{id}/{version}`** serves the `.nupkg` through `ServeItem`.
- **`GetUpdates()`** and `GetUpdates()/$count` answer 404: JFrog deprecated them in 7.49.3
  (R29 11).
- **An entry** carries `id` (its `Packages(...)` URL), `title` (the id), `summary`, `updated`,
  one `author/name` per author, `content` (`type="application/zip"`,
  `src="<v2>/Download/<id>/<version>"`), and under `m:properties` the `d:` elements `Id`,
  `Version` and `NormalizedVersion` (both normalised), `Authors`, `Title`, `Description`, `Summary`,
  `ReleaseNotes`, `Copyright`, `Language`, `Tags`, `ProjectUrl`, `IconUrl`, `LicenseUrl`,
  `RequireLicenseAcceptance`, `Dependencies` (`id:range:framework` joined by `|`),
  `MinClientVersion`, `IsPrerelease`, `IsLatestVersion`, `IsAbsoluteLatestVersion`, `Listed`
  (true), `Created`, `LastUpdated` and `Published` (the deploy time), `DownloadCount` (the
  package's) and `VersionDownloadCount`, `PackageHash` (SHA-512 in base64),
  `PackageHashAlgorithm` (`SHA512`) and `PackageSize`.
- **`IsLatestVersion`** is the highest visible release of the id, and `IsAbsoluteLatestVersion`
  the highest visible version, both in NuGet order after permissions, prerelease and
  SemVer filtering, before applying latest/substring predicates and pagination.
- `GET` and `HEAD` are served for the service document, metadata, entries, feeds, counts
  and downloads. Download access uses the item service's checks and statistics.
- Virtual V2 priority follows the NUG-02 decision below; the conflicting
  configuration prose remains an inferred P19 comparison.

The restore and fallback query grammar was rechecked against
[`V2FeedQueryBuilder.cs` at 8.1.0.12](https://github.com/NuGet/NuGet.Client/blob/350273adcd4c/src/NuGet.Core/NuGet.Protocol/LegacyFeed/V2FeedQueryBuilder.cs),
and the Atom/EDMX fields against `V2FeedParser.cs` and
`LegacyFeedCapabilityResourceV2Feed.cs` at that same revision. The native .NET 10 v2
acceptance scenario resolves a prerelease range through `FindPackagesById()` with
`semVerLevel=2.0.0`, then downloads and compares the selected package bytes.

**For #216:** compare the inferred query refusals and parser bounds, default prerelease
behavior on `Packages()`, total `$top` allowance across pages, and filtered pre-pagination
counts with a live 7.x feed. R29 section 17 already tracks the unknown-id empty feed,
page size, exact-key case matching and deprecated `GetUpdates()` status.

### `maxUniqueSnapshots`

NuGet repositories apply `maxUniqueSnapshots`: JFrog lists NuGet among the types it supports,
and the setting is on NuGet local repositories in the UI and the Terraform provider (R29 13).
- **A unique snapshot** is a pre-release version. The pre-release versions of one package that
  share their numeric parts, such as `1.0.0-alpha.1` and `1.0.0-ci.7`, are the snapshots of
  one release, as `nuget-default` reads a pre-release label as an integration revision.
  Releases are never counted.
- **The mark.** A deploy of a pre-release `.nupkg` in a local repository whose
  `format.UniqueSnapshots` is above 0 queues the package's cleanup, kind `nuget.snapshots`
  keyed by the lower-cased id, in the deploy's transaction.
- **The job** is the periodic job of #512 (`work.Queue.HandleEvery`), run every
  `nuget.snapshot_cleanup_interval`, five minutes by default and at least one second, a new
  key in `internal/app/config/nuget.go`, as 7.x runs its cleanup every five minutes (KB
  000005403).
- **The rule.** Per release, while more pre-release versions remain than
  `format.UniqueSnapshots(c)` (at least two), the one deployed first goes, a tie broken by
  NuGet order. Its `.nupkg` and `.snupkg` are deleted through the item service in one
  transaction, into the trash can, as `_system_`'s. The limit is read when the job runs.
- **Wherever the package is stored.** 6.20 applies the limit through the repository's layout,
  and `nuget-default` reads no package at the repository root, where pushes land. RTFACT-31210
  found nothing deleted there, and JFrog closed it as Done (R29 13). Applying it by version
  follows the documented intent, so it is not a deviation.

### Reindex

`POST /api/nuget/{repoKey}/reindex` requires Manage. For local and federated repositories the queued operation
rebuilds the index and the per-version documents from every `.nupkg` and `.snupkg` the
repository holds, and sets each version's `nuget.*` properties from its nuspec again, as 7.x
"re-annotate[s] the NuGet properties for each NuGet package according to its internal nuspec
file" (R29 12). For remotes it rebuilds from the source's cached packages. A virtual returns 200 without queuing work on it or its members. Legacy `.symbols.nupkg` files stay unindexed (RTDEV-54891).

### Permissions

| Operation | Needs |
|---|---|
| Service index, v2 service document, `$metadata` | Access to the repository: any authenticated caller, or anonymous when anonymous access is on and force authentication is off |
| Flat container version list, registration, search, autocomplete, v2 queries | Read on a version's `.nupkg`; versions the caller cannot read are left out |
| Downloads (flat container, registration `Download`, v2 `Download`), nuspec | Read on the version's `.nupkg` |
| Push | Deploy in the target folder, then on the canonical path |
| Symbols push | Deploy on the `.snupkg` path |
| Symbol-server GET and HEAD | Read on `.symbols/<file>.pdb/<key>/<file>.pdb` |
| Delete | Delete on the version's `.nupkg` and `.snupkg` |
| Relist | Annotate on the version's `.nupkg` |
| Reindex | Manage on the repository (#516) |

### Errors, other repositories and paths not served

- **The envelope.** Every NuGet route answers errors in the Artifactory envelope,
  `{"errors":[{"status":<int>,"message":"<string>"}]}`, as 7.x answers its NuGet routes
  (RTFACT-29362, RTFACT-6799); `NuGet.Protocol` reads only the status (R29 7, 11). The
  router kit's default for `/api/nuget/` is therefore right as it is, and research 10's row is
  corrected (R29 16). Every 401 carries the Basic challenge.
- **Other repositories.** Remote v3 discovery/retrieval is implemented by #628 as described
  below. Remote v2/symbol retrieval is implemented by #629. Virtual v2 and v3 reads aggregate members, including symbols. Package and symbol PUT use the deployment target.
  Virtual v2 DELETE deletes from the deployment target, and answers 400 without one, as
  captured on JFrog 7.184.0; POST relist returns 404. Other unsupported virtual v2 methods
  return 501.
- **A repository keyed `v3`** is reached through its v3 tree only: `/api/nuget/v3/...` always
  routes to the v3 tree.
- **Not served,** answering 404: the v2 queries under the v3 prefix
  that JFrog's support once suggested (R29 2), `GetUpdates()`, any other OData function, and a
  `package/{id}/{version}` download. A route's other methods answer 405 through the router kit.

## Rationale

**One normalised layout, always on.** `PackageBaseAddress` is one of Microsoft's four required
resources, the client restores from it when it is listed, and without it restores page through
the registration, which ran Artifactory out of memory on packages with many versions; a NuGet
engineer at Microsoft reports `dotnet tool install` from the .NET 9 SDK failing without it
(RTFACT-26507, R29 4). 7.x serves it only under Enforce Layout, which JFrog recommends for
every new repository, offering a migration tool to bring old ones across (R29 10). No source shows a repository field for it, so a switch would be
artifactweave's own invention, and every repository here is new. The non-normalised behaviours
are the ones customers file as bugs: a pre-release pushed over without Delete, versions that
normalise alike stored twice, and 403 where the protocol says 409 (R29 7). DV-111.

**The root path.** `[<folder>/]<id>.<version>.nupkg` is where 7.x stores a push and where the
JFrog CLI looks for it after `jf nuget push` (R29 1, 10). Any other path would break the CLI's
property stamping, and with it the build's link to its packages.

**409 for every duplicate.** It is Microsoft's status for an existing version, the only one
`--skip-duplicate` accepts, and what Enforce Layout answers (R29 7). Refusing administrators too
means a pushed version never changes under a client that has cached it; a REST overwrite at the
version's own path, which needs Delete, remains for repairs, as for npm.

**REST writes under the same rules.** Enforce Layout refuses names that break the conventions
(R29 10), and one canonical file per version is what lets the flat container, the registration
and the v2 `Download` find a version's file without guessing.

**The Artifactory envelope.** It is what 7.x answers on its NuGet routes, and the client never
reads an error body, so a NuGet-specific body would buy nothing (R29 7, 9, 11).

**The registration on read.** The index the deploy keeps current already holds everything a
page says, so a queued copy would add only lag. The answer depends on the caller, whose
unreadable versions are left out (7.x fixed private NuGet metadata reaching other users as
CVE-2026-66378, R29 6), and on the request's base URL, so a stored page would have to be
rebuilt per request anyway. Pages are linked rather than inlined, and served for any bounds,
because 7.x does both (R29 5).

**`published`.** nuget.org supplies the publish date, "which is visible in the Visual Studio
GUI, and useful for downstream tooling"; 7.x shows it in its own UI, and two open requests ask
for it in the API (RTFACT-27465, RTFACT-30380). The field is optional in Microsoft's schema,
so no client can fail on it. Filling a gap JFrog tracks as missing is not a deviation.

**Visible on commit.** The index is kept current in the write's transaction, as for npm, so a
second, delayed calculation would only add the delay that the JFrog CLI retries around (R29 1,
12). A pushed package is meant to be resolvable, so serving it at once follows JFrog's intent
and is not a deviation.

**`maxUniqueSnapshots` by version.** JFrog documents the setting for NuGet (KB 000005403, the
UI), and describes it as removing older versions. Applying it through `nuget-default` would
clean nothing that a client pushed, since every push lands at the root, which the layout cannot
read (R29 10, 13).

**Force authentication before routing.** The NuGet client sends credentials only after a 401
(R29 1). A route that answered an anonymous caller with an empty feed or a 404 would never
receive them, which is the behaviour force authentication exists to change.

**`Authorization` before `X-NuGet-ApiKey`.** A client sends its key on pushes and deletes and
its stored credentials only after a challenge (R29 1, 9). Reading the header first means a
malformed or stale key never hides credentials that would succeed.

**No unlisting.** 7.x has no unlisted state (R29 7), and a relist that changes nothing keeps
the client's command working.

**Symbols follow their source packages.** #571 adds the symbol-server reads already present
in 7.x. The original `.snupkg` remains authoritative; derived PDBs can be rebuilt, and
shared ownership prevents deleting another version's debugger symbols.

**One choice departs from Artifactory:** the normalised layout has no switch. #542 registers
it in the [deviations register](../../implementation/deviations.md) as DV-111.

**Alternatives considered:**
- *A repository field for Enforce Layout:* 7.161.26 names it, the package-type config key
  `enableNormalizedVersion`, default `false`, kept unchanged on an update
  (`LocalRepoDescriptor.setNugetSpecificConfig`, `PackageTypeConfigFields.ENABLE_NUGET_NORMALIZED_VERSION`,
  `PackageRepoConfigChangeInterceptor`) **[S]**, but only the UI model carries it
  (`NugetTypeSpecificConfigModel`): the REST repository schema, the configuration JSON and the
  Terraform provider have none, so a repository created through them could never set it.
- *The flat container's own path layout*, `<id>/<version>/<id>.<version>.nupkg`: no 7.x source
  shows it, and the JFrog CLI would not find pushed packages.
- *Storing an off-convention REST deploy unindexed*, as npm's strict layout does: Enforce Layout
  refuses such names, and a second file per version could not be told from the first.
- *Registration pages on the work queue*, as decision 0032 first expected: they depend on the
  caller and the base URL, and the index already holds them.
- *Ignoring `maxUniqueSnapshots`*, as npm does: JFrog intends npm to ignore it (decision 0034)
  but documents it for NuGet.
- *An unlisting property:* 7.x has none, so a repository relying on it could not move to 7.x.

## Artifactory 7.x check

The decision follows 7.161.32 and SaaS 7.174.0 ([research 29 section 18](../29-nuget.md#18-artifactory-7x-check)):
- **From the documentation and release notes:** Enforce Layout (7.146.7, SaaS 7.139.1) and its
  409, normalisation by the migration tool's rules (7.161.15, SaaS 7.152.1), strict version
  validation (7.125.4), the symbols URL, force authentication, SemVer 2 hidden from older
  clients, `GetUpdates()` deprecated (7.49.3), reindex re-annotating from the nuspec, and
  `.symbols.nupkg` not indexed (7.90.5, 7.104.14).
- **From Jira and KB:** the push's 201 and root path, the registration's shape and its paths,
  the search path, the hard delete, no unlisting, the `nuget.dependency` format, 401 for wrong
  credentials (7.84.10), and NuGet among the `maxUniqueSnapshots` types (KB 000005403).
- **From the clients:** the requests and statuses `NuGet.Protocol` 8.1.0.12 sends and needs, and
  the paths the JFrog CLI expects.
- **7.x bugs and gaps not reproduced, which are not deviations:** the doubled hive in
  registration links (RTFACT-30380), the bearer token refused on NuGet routes (RTFACT-29362),
  `maxUniqueSnapshots` deleting nothing at the root (RTFACT-31210), the delay before a pushed
  version appears (R29 12), and the registration's missing `published` (RTFACT-27465).
- Remote v3 feeds proxy upstream `repository-signatures` resources. The search rate limit (off by
  default in 7.x, above), the global normalization switch and the newer handler's system property
  remain absent. In 7.161.26 the switch is `repositoriesGeneralConfig.nuget.enableGlobalNormalization`,
  default `false`, a repository being normalised when it or the repository's `enableNormalizedVersion`
  is true, beside the system property `artifactory.nuget.enableNormalizedVersion`, default `false`;
  the handler's property, `artifactory.package.handler.nuget`, defaults to `true` **[S]**. P28 owns the
  settings and P36 owns migration from non-normalized repositories.

## P9 shared retrieval contract

Remote implementation follows the [shared retrieval contract](../../implementation/remote-retrieval-contract.md)
(#613): metadata-only zap, cache aliases with no upstream traffic, bounded synchronous
refresh, typed source errors and transient no-store responses. Retain raw upstream
metadata independently of local indexes, rewrite only the client representation and
preserve signed bytes. Its adapter/field matrix assigns this format's P9 tickets and
P10/later handoffs. #628 implements the v3 adapter through this boundary; local behavior
is unchanged. The [NuGet remote guide](../../operations/nuget-remote.md) records configuration,
canonical permission paths, protocol bounds and the cryptographic trust boundary.

The adapter validates raw service/registration/search metadata before publication,
including gzip registration documents, and builds filtered public URLs per request.
Opaque registration pages are followed from the discovered graph; neither page URLs
nor package download locations are guessed. Every disclosed version receives a current
artifact permission check at delivery. Selected package bytes pass ZIP/CRC/nuspec
identity and declared SHA-512 pin checks, including no-store responses. Repository
signature metadata and SHA-256-pinned DER certificates are proxied unchanged in meaning;
NuGet performs signature trust verification. No local signature or vulnerability result
is generated. Remote writes are refused. #629 implements bounded v2 feed contexts,
upstream symbol retrieval and durable remote snapshot retention, as described in the guide.

The native feature requires a real trusted author signature, verifies cold restoration
of a package and dependency, checks exact signed archive bytes, and repeats restore plus
`dotnet nuget verify` from a fresh client cache with the upstream stopped. Unit tests
cover repository-signature resources, malformed metadata, unsafe targets/redirects,
private credentials, per-version permission fences, TTL refresh and cache admission
failure. These are implementation proofs, not Artifactory observations. New comparisons
N9-1 through N9-7 in research 29 remain P19/#216 work.

## Constraints

- A package whose version NuGet cannot parse cannot be stored, by any route.
- Pushing a pre-release version again answers 409, where a non-normalised 7.x repository
  overwrites it for a user with Deploy alone (KB 000006062). A CI job that re-pushes one
  version needs `--skip-duplicate` or a new version.
- A legacy `.symbols.nupkg` pushed through the API cannot be told from its package: before
  the package it is stored as the package, after it the push answers 409.
- A repository keyed `v3` has no reachable v2 root.
- Symbol-server extraction covers local repositories. Remote symbols proxy explicit upstream
  SSQP identities with symbol-path grants; #1569 adds virtual member resolution.
- **Unconfirmed:** the items in R29 section 17 are inferred and on the live-comparison list
  ([#216](https://github.com/weaveplatform/artifactweave/issues/216)) for P19.

## Owned follow-up

P28 owns the remaining target-supported v2 query grammar and aliases, framework
filter semantics, non-normalized repositories, SemVer2/global authentication settings
and any still-supported PDB identities beyond MSF7/Portable PDB. Whether 7.x applies a framework
filter or serves another symbol identity is not established, and P19 settles both on #216;
P28 also owns those settings' configuration surface (#1904);
P36 owns non-normalized migration.
P9 #628 implements v3 remote signatures/cache behavior; #629 implements v2/symbol
retrieval and remote snapshot retention. P10 virtual priority and metadata are implemented in the sections below.
NuGet CLI, Chocolatey, PowerShell, Visual Studio/MSBuild and JFrog NuGet proof belong
to P28/P41 alongside the existing .NET v2/v3 and symbol-byte evidence.

JFrog specifically [replaces `GetUpdates()` and `GetUpdates()/$count` with search](https://docs.jfrog.com/releases/docs/artifactory-deprecations).
Those functions may remain absent with clients migrated to search/v3. This does not
exclude the v2 feed, which current clients still use, or non-normalized repositories
that [JFrog still documents](https://docs.jfrog.com/artifactory/docs/nuget-repositories).

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).
These assignments describe planned work, not current runtime support.

## Verification

- **Unit tests** in `internal/artifacts/ecosystem/nuget` for nuspec parsing (namespaces,
  casing, missing elements), normalisation tables from Microsoft's and JFrog's examples, the
  canonical name, duplicate refusal by every route, overwrite at the version's own path,
  symbols linking, the `nuget.*` properties, PDB v7/Portable PDB keys, malformed offsets and
  extraction budgets, shared-owner deletion/overwrite/copy/restore/reindex, and the
  `maxUniqueSnapshots` rule; `formattest` on every store, with a reindex that reproduces the
  index (#542).
- **Server tests** driving `NuGet.Protocol`'s request sequences: restore through the flat
  container and through the registration, pages at 129 versions, gzip, both hives (#543);
  search and autocomplete filters and paging (#544); `dotnet nuget push` with
  `--skip-duplicate`, delete, relist, symbols and force authentication (#545); v2
  service/EDMX and Atom parsing,
  exact-key restore, 100-entry continuation, latest/SemVer/visibility filters, count and
  fault cases (#546). The focused native `nuget_v2.feature` proves .NET's NuGet.Protocol
  search and prerelease-range restore; the wider client exit matrix belongs to #547.
  Symbol-server tests cover byte equality, GET/HEAD, ranges, conditional requests,
  queued reindex and source deletion for both PDB formats (#571).
- **The NuGet rows** of the status table and the route by principal matrix, the API key as
  credentials and force authentication among them (#543 to #546).
- **Acceptance (#547)** with the .NET SDK images: `dotnet nuget push` and `dotnet restore`
  through v3 and v2 from empty package folders, comparing the consumer lockfile's
  SHA-512 `contentHash` and downloaded bytes to the packed package. Both pinned SDK
  images also cover `--skip-duplicate`, normalised duplicate 409 for admin and a
  publisher without Delete, hard delete and failed restore until re-push, no-op
  relist, companion and standalone `.snupkg` pushes, anonymous forced-authentication
  401, `dotnet package search`, and root-level `maxUniqueSnapshots` retention.
  `jf dotnet nuget push` and v3/v2 `jf dotnet restore` use JFrog CLI 2.126.0's native
  mode and publish artifact/dependency records with `jf rt bp`.
- **Client boundary (#547):** the SDK images contain neither `nuget.exe` nor Mono;
  `nuget.exe list` and `jf nuget restore` are not claimed as passing exit checks.
  Microsoft's [client installation documentation](https://learn.microsoft.com/nuget/install-nuget-client-tools)
  requires Mono for the legacy executable on Linux. The two-SDK matrix exercises
  NuGet.Protocol's v2 feed through `dotnet package search` and `dotnet restore`,
  and the supported JFrog dotnet wrapper, without adding another runtime/image.

## References

- [Research 29](../29-nuget.md), [research 04](../04-package-protocols.md#nuget),
  [research 03](../03-repository-configuration-model.md)
- [0018-package-index](0018-package-index.md), [0032-package-format-handlers](0032-package-format-handlers.md),
  [0033-persistent-work-queue](0033-persistent-work-queue.md), [0034-npm](0034-npm.md)
- NuGet/NuGet.Client 8.1.0.12 (`350273adcd4c`), `NuGet.Protocol` and `NuGet.Commands`
- jfrog-cli-artifactory `4a0f3827cfa0`, `artifactory/commands/dotnet` and `artifactory/commands/nuget`;
  build-info-go `f9d40441f262`, `flexpack/nuget`
- <https://docs.jfrog.com/artifactory/docs/nuget-repositories>,
  <https://docs.jfrog.com/artifactory/docs/migration-tool>
- <https://learn.microsoft.com/en-us/nuget/api/overview>


### P10 virtual v3 reads (#1548)

The v3 source accepts virtual repositories. A request builds merged metadata
from ENG-08's ordered, flattened, readable real members without a merged cache.
NuGet's pure merger unions normalized versions with `model.CompareNuGet` and
retains the first member's complete supplying record. A readable priority holder
shadows non-priority contributions for the whole id. A binary read stops at its
first actual holder, after resolving the backing item or source result, so a
stale index record can fall through and a local winner never asks later remotes.
Earlier priority remotes remain authoritative.

Service-index resources, flat-container versions/packages/nuspecs, both
registration hives and their external 128-version pages/leaves, query and
autocomplete answer under the virtual URL. Upstream raw catalog fields remain
intact; only protocol links are rewritten. Reads and delivery fences keep the
member request, while rendering receives the original virtual request.
A remote lacking the requested resource contributes nothing.

Read precedes policy. Virtual and nested patterns filter contributions before
paging; each member retains its own read/source policy. Unreadable, blacked-out,
offline and pattern-rejected members are hidden with a final `404` when no
readable holder remains. Existing direct local/remote responses retain their
metadata policy, except that a local repository leaves a version whose `.nupkg`
its patterns reject out of every answer, as captured on JFrog 7.184.0 (decision
0032, R3). NUG-03 below adds symbols and writes; the remaining deferred
operations retain the original virtual `501` before parsing/body admission.
V2 reads are implemented by NUG-02 below.
The common forced-auth challenge still runs first.

Search output from each member is bounded by `skip + take`, pages sent upstream
are at most 100, and IDs are deduplicated ignoring case before client paging.
**[I]** Effective member/hit order fixes an ID's position, while its newest
surviving version supplies metadata; `totalHits` counts the distinct visible IDs
the bounded merge observed, not upstream totals. A saturating 12,700-hit window
uses the existing remote graph ceiling; autocomplete accounts for its per-ID
authority reads and returns retained hits before that ceiling. Local scans use a
separate 12,700-candidate defensive ceiling so filtering can advance beyond the
requested hit count without an unbounded catalog scan. These bounds and the
unsettled search rank/count are recorded in research 29 for P19/#216 comparison.

Native qualification uses the pinned .NET SDK 11 and 10 clients, a private
signed-package upstream, a remote parent with a local transitive dependency,
fresh client caches, byte comparisons and native signature verification.


### P10 virtual V2 reads (#1562)

GET/HEAD V2 discovery, EDMX, Packages, FindPackagesById, Search, counts,
individual entries and Download now aggregate readable real members. Package PUT and DELETE use the deployment target. POST relist returns 404. Other unsupported v2 methods return 501 after forced authentication and before body admission. V3 and direct local/remote responses retain controls.

The pure k-way merger reads sorted per-ID member cursors. Normal output retains
only the requested page plus one lookahead, then writes 100 entries and a next
link preserving the virtual URL, query and remaining `$top`. Complete metadata
for each active ID is separate from page retention: it is necessary to compute
latest flags for an ID with more than 100 versions. Whole-repository readers use
#1512's count/range-version and count/package APIs with one candidate package at
a time; partial readers use SearchNuGet cursor pages. Remote collection retains
its existing 100-page/10,000-version/64 MiB bound. Counts consume all cursors.

First normalized-version ownership and priority-ID shadowing precede request
filtering. A priority member containing only prerelease, SemVer2 or unmatched
versions can therefore hide ordinary versions; an unreadable or member-policy
rejected source cannot. Unlisted/mismatching first copies retain ownership.
The retained OData grammar, search terms, targetFramework and ordering behavior
are evaluated after ownership, before paging. Unsupported IsPrerelease grammar
retains its direct-feed `400`; it does not reproduce the 7.x `500` bug.

**[I]** The conflicting priority prose is resolved using RTFACT-25420 and
RTFACT-26719: V2 virtual feeds apply priority shadowing. `IsLatestVersion` and
`IsAbsoluteLatestVersion` are recomputed over the merged visible ID after
shadowing/SemVer/prerelease visibility and before OData predicates. The OSS
`nuget.virtual.feed.isLatest.legacy = TRUE` constant does not settle its
algorithm. Both inferences are logged in research 29 and P19/#216.

Whole Atom records stay attached to their supplying member; links use the
original virtual request. The final source fence follows rendering/stat reads
and checks retained page/count/latest owners, so a losing remote's later denial
cannot hide a local answer. Missing/unreadable members fall through as `404`;
true storage faults remain errors. Native qualification covers actual .NET 11
and 10 V2 virtual restores with local/remote package bytes and V3 regression
controls.

**[I]** Virtual Atom output omits aggregate `DownloadCount`: no reviewed 7.x
source defines aggregation across supplying members, and hidden/losing version
counts must not leak. Local per-version statistics retain their selected stored
owner; direct local and remote counters retain their existing behavior. This is
recorded with the other NUG-02 inferences for P19/#216.

### P10 virtual publishing, symbols and administration (NUG-03)

V2 package PUT and V3 symbol PUT use the configured local/federated deployment
member. Deploy is checked on its real folder and canonical package path; the
existing 201/409 behavior names that member while response URLs retain the
addressed virtual. A missing/unusable DDR is R6's 405 with `Allow: GET`; POST relist is
an empty 404 without mutation **[I]**. DELETE deletes the version from the same member and
asks Delete there; without one it is 400 `This operation can only be performed on local
repositories.`, as captured on JFrog 7.184.0. JFrog keeps the version's `.snupkg`, where
artifactweave deletes it with the package, as on a local repository. Other unsupported
V2 methods retain their previous 501 before parsing or body admission.

A virtual symbol server selects the first readable local extracted PDB or remote
symbol file in effective order, checking path policy and the remote's source
cache/authority boundaries. A member's Read refusal remains absent; storage faults
remain server errors. Forced authentication challenges at the addressed virtual
before its routes. A forced member does not alter an unforced parent's challenge:
7.161.26 `NuGetAuthUtil.repoForcesAuth` reads only the addressed descriptor.

Saving a normalized NuGet virtual requires Enforce Layout on each referenced
member, including nested virtual descriptors. The source-backed 400 message is
`Nuget Repository <key> must have only normalized repositories`. A non-normalized
parent may include normalized children, following the explicit current
[NuGet documentation](https://docs.jfrog.com/artifactory/docs/nuget-repositories)
over the verified source validator's symmetric restriction. DV-111 is unchanged:
all runtime package behavior remains normalized. Mixed-layout nested V2/V3
package downloads still work.

[NuGet reindex](https://docs.jfrog.com/artifactory/reference/calculateNuGetRepositoryMetadata)
accepts a virtual with the existing Manage gate and 200 text. It queues no own or
member work **[I]**. Research 29 and #216 record the unsettled details; no live or
trial vendor capture was used.
