# AQL, searches and build-info

Research baseline: **2026-10-15**.

Checked against: **Artifactory 7.161.32** (self-managed; SaaS 7.174.0) on 2026-10-17, by [#341](https://github.com/weaveplatform/artifactweave/issues/341); [the 7.x check](#6-artifactory-7x-check) records it. Audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

Phase P5 completed Artifactory Query Language, the GET search endpoints and
build-info. Decision [0012](decisions/0012-search-and-aql.md) covers search and AQL, and
decision [0014](decisions/0014-build-info.md) covers build-info. This report collects what
Artifactory and its clients do where those decisions,
[research 02](02-artifactory-core-api-inventory.md) and
[research 09](09-jfrog-cli-compatibility.md) leave a point open. P3 shipped the `items`
domain in the shape the JFrog CLI generates (`pkg/aql`); this report records the
contracts researched for the completed P5 implementation. P9 implements bounded
Smart Remote transitive AQL and upstream version/GAVC lookups, with combined-tree
qualification pending; the explicitly unsupported domains and Builds Diff retain their documented
refusals ([build status](../implementation/plan.md#build-status),
[deviations](../implementation/deviations.md)).

Each claim is labelled:

| Label | Means |
|---|---|
| **[D]** | documented by JFrog at the cited URL, read on 2026-10-15, or on 2026-10-18 for what the audit (#378) added |
| **[S]** | seen in source code at the cited commit |
| **[J]** | recorded in JFrog's public Jira at the cited issue; a user report alone stays on [#216](https://github.com/weaveplatform/artifactweave/issues/216) |
| **[I]** | inferred from the documented facts; not stated by any source |

Sources:
- **AQL pages** under `https://docs.jfrog.com/artifactory/docs/`: `aql-syntax`,
  `aql-search-criteria`, `aql-query-output`, `aql-query-execution`, `aql-repository-queries`,
  `aql-entities-fields-reference`, `aql-performance` and `aql-examples`, each read with `.md`
  appended.
- **The Builds API pages** under `https://docs.jfrog.com/integrations/reference/`:
  `uploadbuild`, `appendbuild`, `promotebuild`, `renamebuild`, `getbuildruns`,
  `getallbuilds`, `getbuildinfo`, `controlbuildretention`, `deletebuilds` and
  `deletebuildsmultiple`. Each embeds an OpenAPI 3.1 block.
- **The cached search definitions** in `.specoracle/artifactory-searches-api/`.
- **Source at pinned commits:** jfrog-client-go at `0646d7b50f9a` (the commit `jf` 2.126.0
  pins), jfrog-cli-artifactory at `4a0f3827cfa0`, build-info-go at `f9d40441f262` and
  jfrog-cli-core at `b47892ded3a0`.
- **Artifactory's own source**, for promotion and retention (§3.6): the open source edition
  6.20.0 as mirrored at `github.com/knottnhupfer/artifactory-oss` `b99e5649bcad`, and the
  Java build-info model at `github.com/jfrog/build-info` `4f0d5407279e`.

## 1. AQL

### 1.1 Domains and fields

- **[D] Primary domains:** `items`, `builds`, `build.promotions`, `releases` and
  `release_artifacts` (`aql-syntax`), plus `item.infos` (`aql-entities-fields-reference`).
  The `archive` domain and the `entry` fields are deprecated, and since Q3 2024 they "will
  result in a query parsing error".
- **[D] Item fields:** `repo`, `path`, `name`, `created`, `modified`, `updated`,
  `created_by`, `modified_by`, `type` (`file`, `folder` or `any`; default `file`), `depth`,
  `original_md5`, `actual_md5`, `original_sha1`, `actual_sha1`, `sha256`, `size` and
  `virtual_repos`.
- **[D] Build fields:** `url`, `name`, `number`, `created`, `created_by`, `modified`,
  `modified_by`, `started` and `repo`. `started` is taken from the build-info document and
  stays fixed through promotion and replication.
- **[D] Fields of the other domains:**

  | Domain | Fields |
  |---|---|
  | Promotion | `created`, `created_by`, `status`, `repo`, `comment`, `user` (the CI user) |
  | Property | `key`, `value` |
  | Statistic | `downloaded`, `downloads`, `downloaded_by`, `remote_downloads`, `remote_downloaded`, `remote_downloaded_by`, `remote_origin`, `remote_path` |
  | Artifact | `name`, `type`, `sha1`, `md5` |
  | Module | `name` |
  | Dependency | `name`, `scope`, `type`, `sha1`, `md5` |
  | Item info | `item_id`, `props_modified`, `props_modified_by`, `props_md5` |
- **[D] Relation paths.** A field of another domain is named by its full relation path from
  the primary domain, for example `items.find({"artifact.module.name":"mymodule"})` and
  `builds.find({"module.artifact.item.name":"artifactory.war"})` (`aql-syntax`).
- **[S] The CLI's build-scoped file searches** use exactly these paths:
  `{"$and":[{"artifact.module.build.name":"<n>","artifact.module.build.number":"<v>"}]}` for
  artifacts, and the matching `dependency.module.build.*` pair for dependencies
  (jfrog-client-go `artifactory/services/utils/aqlquerybuilder.go`, `buildClauseItems`).
- **[D] `$msp`** (match on a single property) works on every domain that has properties:
  item, module and build (`aql-search-criteria`).
- **[S] How Artifactory joins the domains.** Artifactory's open source edition, last
  published in 2022 (mirrored at `github.com/knottnhupfer/artifactory-oss`, `master`), shows
  the model behind the paths:
  - **By SHA-1.** Items join build artifacts and dependencies on the item's actual SHA-1
    (`AqlTableGraph`: `nodes.sha1_actual` to `build_artifacts.sha1` and
    `build_dependencies.sha1`). The `sha256` fields of both are commented out of
    `AqlPhysicalFieldEnum`.
  - **One table per domain.** The SQL generator joins each table once, with outer joins, so
    criteria on `artifact.module.build.name` and `artifact.module.build.number` meet on one
    build. Each property criterion, by contrast, is its own subquery, which is why `$msp`
    exists.
  - **A dependency's name is its id.** `BuildStoreServiceImpl` stores
    `dependency.getId()` as the dependency name and its scope set joined with `,` as the
    scope; build-info dependencies carry an id, not a name.
- **[S] Repository roots are items.** Artifactory keeps a node for each repository's root,
  with path and name `.`, so `items.find` returns it where the criteria match a folder at
  the root. jfrog-client-go skips a result named `.` when it reduces folders for a
  download, copy or move (`artifactory/services/utils/searchutil.go`) and when it deletes
  (`deleteutils.go`); its delete query also sends `"path":{"$ne":"."}` with `"type":"any"`.
  `jf rt s <repo>/ --include-dirs` applies no reduction, so it lists the root as `<repo>/`.
  No 7.x page shows a root row, so its times and fields are [I].
- **[D] Criteria lists and relative times.** `find(...)` takes several criteria objects
  separated by commas, an implicit `$and` ("Compounding Criteria"), and `$before` and
  `$last` take the units `mills` or `ms`, `seconds` or `s`, `minutes`, `days` or `d`,
  `weeks` or `w`, `months` or `mo`, and `years` or `y` ("Relative Time Operators")
  (`aql-search-criteria`). [S] Artifactory 6.20's `AqlRelativeDateComparatorEnum` also
  parses `millis` and `mi`.

### 1.2 Output, sorting and limits

- **[D] Includes.** Naming any item field in `.include()` replaces the default fields;
  naming only property or statistic fields keeps the defaults and adds them
  (`aql-query-output`).
- **[D] Every property.** `property.*` includes every property of each item, and
  `@<key>` one key's. Captured on JFrog 7.184.0, `.include("@k1","@k2")` returns the items
  that have any of the keys. The "Sorting in AQL" example includes `"@"` to find "the jars in
  artifactory and their properties" (`aql-query-output`, updated 2026-10-05).
  - **[S] 6.20 reads `@*` as `property.*`.**
    `AqlIncludeServiceTest.includePropertiesWithAtAndAsterisk` expects the rows
    `ensureSortOnIncludedDomain` expects for `property.*`, and
    `ParserToAqlAdapter.addIncludePropertyKeyFilter` adds no key filter for `*`. It selects
    the key and the value but not the property's id, so the rows it nests fold by value, as
    for `@<key>`.
  - **[S] A row without data is dropped** (`InflatableRow.clean`), so an item whose
    statistics record holds none of the included values has no `stats`.
- **[D] Sort, limit and offset** work only when the query has no include, or when the include
  names fields of the primary domain only. Sorting is only on fields in the output.
  - **Beside another domain's fields they are accepted, not refused.** The page shows such a
    query as an "Example where sorting is ignored", and says sort, limit and offset "will not
    work" there. `.limit(N)` can return "fewer artifacts than N when one artifact has
    several properties", so it counts the joined item-property rows
    ([aql-query-output](https://docs.jfrog.com/artifactory/docs/aql-query-output.md),
    updated 2026-10-05).
  - **[J] What a user saw on 7.21.7.** A sort beside an `@svc` include answered 200 with the
    rows unsorted, and a comment reports `.limit(10)` beside `property` returning 2 items
    ([RTFACT-26346](https://jfrog.atlassian.net/browse/RTFACT-26346), closed without a fix
    version).
  - **[D] Since 7.104.5** "AQL results are complete and not missing properties"
    ([7.104.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed)).
  - **[S] The JFrog CLI sends this shape.** jfrog-client-go drops `property` from the include
    only for a sort or a limit, and then fetches properties in a second query
    (`includePropertiesInAqlForSpec` in `aqlquerybuilder.go`, master `3b4b900d`). So
    `jf rt s --offset N` and `jf rt dl --offset N` send `.offset(N)` beside `property`;
    jf 2.126.0's query is the `search_offset` fixture in `pkg/aql/aqltest/testdata`.
  - **[I] How `.offset(N)` counts** there: by joined rows, as `.limit(N)` does, and whether
    an item cut by the window keeps all its properties since 7.104.5. No source says either
    ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).
- **[D] Limit and permissions.** `.limit(N)` reads N rows before permission filtering, so a
  non-admin may get fewer than N.
  - The `scan-factor` request header (7.133.0 and later) lets the search read beyond N, so a
    caller can still receive up to N results it may read.
  - The `artifactory.aql.query.non.admin.scan.factor` property sets the factor for every
    user, default 1. A header value above 1 overrides it for that request (`aql-performance`).
- **[D] Result cap.**
  - Self-managed Artifactory has "no default maximum result limit". Since 7.90.6,
    `aql.search.query.max.limit` can set one.
  - SaaS has used a fixed default of 500,000 results since 7.100.2, and from 7.107.0 sets
    `aql.search.query.max.limit` to 500,000 (`aql-performance`).
  - When the cap trims results, the `range` block gains `notification`: "AQL query reached
    the search hard limit, results are trimmed. Please address configurable limit."
    (`aql-query-output`).
- **[D] `?compact=true`** minifies the JSON. A `stream: true` request header switches the
  server to cursor reads in batches of 50,000 rows; the response shape is unchanged
  (`aql-query-execution`).
- **[D] Builds rows** carry `build.<field>` keys, as the `builds.find` example in
  `aql-query-output` shows.
- **[S] Promotions rows** carry `build.promotion.<field>` keys in the open source edition
  6.20 (`AqlRestResult.Row`, `@JsonProperty("build.promotion.created")` and the rest). No
  7.x page shows a `build.promotions.find` row, so the form is unconfirmed for 7.x.
- **[S] Row fields.** In the open source edition every build and promotion field is a
  default result field (`AqlPhysicalFieldEnum`), and result rows serialise their keys
  alphabetically and leave out nulls (`AqlRestResult.Row`: Jackson `alphabetic = true`,
  `NON_NULL`).
- **[D] Fields of other domains** in an include nest under `modules`, `artifacts`, `items`
  and so on, as the `builds.find` example with `.include("module.artifact.item.name")` in
  `aql-query-output` shows; the build's default fields stay beside them. For items, "you
  may include any other accessible field from any domain" (`aql-query-execution`), and
  `aql-performance` includes `"artifact.module.build.*"`.
  - **[S] How 6.20 builds the nesting.** The include's fields are selected through the same
    joins as the criteria, one table per domain (`BasicSqlGenerator.tables`), so a nested
    row is one the criteria allow. `InflatableRow` folds the joined rows into each found
    row, telling rows of one domain apart by the values of their selected fields, and
    `AqlRestResult.Row` names the groups `items`, `artifacts`, `dependencies`, `modules`,
    `builds` and `build.promotions`. An include of a whole domain (`artifact`,
    `artifact.module.build.*`) selects its id too, which keeps its rows apart.
- **[D] Properties of modules and runs** are domains of their own: `aql-syntax` names
  `build.properties` and `module.properties` beside the item properties ("Update Action").
  - **[S] How 6.20 nests a related row's properties and statistics.** `AqlRestResult.Row`
    puts an item's properties under `properties` as `key` and `value`, a module's under
    `module.properties` as `module.property.key` and `module.property.value`, a run's under
    `build.properties` as `build.property.key` and `build.property.value`, and an item's
    statistics under `stats`, at whichever level the row nests, a builds row's own
    included. An include of the whole property or statistic domain selects its id too
    (`AqlPhysicalFieldEnum` `propertyId`, `modulePropertyId`, `buildPropertyId`, `statId`),
    so folded rows keep each one's apart; otherwise `InflatableRow` folds them by value, and
    drops a row without data (`clean`).
  - **[S] An `@<key>` include of any of them filters.**
    `ParserToAqlAdapter.handleIncludePropertyKeyFilter` adds the same result filter for item,
    module and build properties, on the table the include selects from, so a found row
    needs a related row with the key. Several such filters are joined with `or`
    (`AqlIncludeServiceTest.multipleResultFilter`). A `property.key` or `property.value`
    include selects only that column (`handleIncludeExtraField`).
- **[D] `virtual_repos`** needs `repo`, `path` and `name` in the result set. It must usually
  be requested, and it is added implicitly when the query targets a virtual repository
  (`aql-repository-queries`).

### 1.3 Errors and permissions

- **[D] Status codes** (`aql-query-execution`):

  | Status | When |
  |---|---|
  | 400 | the query is empty, over the size limit (`AQL query is too long; please reduce the query length to less than 6000 chars`, the number being the configured limit, `aql-performance`), or fails syntax or validation |
  | 403 | an anonymous user runs a query |
  | 408 | the database cancels the query after `artifactory.aql.query.timeout.seconds`, 900 by default, or `artifactory.aql.streamed.query.timeout`, 7,200, with a `stream: true` header (`aql-performance`, "What Are the Query Timeout Defaults?") |
  | 429 | the concurrent-query limit is reached |
- **[D] Non-admins.** Without a scoped token, a non-admin may query only the `items` domain,
  and must include `repo`, `path` and `name`. A scoped token with `build:<pattern>:r` may run
  `builds.find()`, and must include `name`, `number` and `repo`. A missing field logs "AQL
  minimal field expectation error".
  - The pattern is a path in the build-info repository: `build:artifactory-build-info/**:r`
    reaches every build and `build:artifactory-build-info/my-build/**:r` one build name
    (`aql-query-execution`, quick reference).
  - **[S]** The 2022 open source edition predates build scopes: it drops every row of a
    domain other than items for a non-admin (`AqlRestResult.canRead`).
  - Captured on 7.184.0: `builds.find` with `name`, `number` and `repo` answers a non-admin
    with a password and a right to read the build 200 with that run, whatever the page says;
    without `repo` it answers 400.
  - Captured on 7.184.0: `build.promotions.find` answers a non-admin 200 with no rows,
    with a password and with any `build:` scope. Only an administrator got the row.
- **[D] Repository patterns.** AQL results honour each repository's include and exclude
  patterns.

### 1.4 Remote caches and virtual repositories (#68)

- **[D] Published examples include a cache key.** In the example `items.find({"repo" :
  "docker-remote-repo"}).transitive()`, a result row reports `"repo":
  "docker-remote-repo-cache"` (`aql-repository-queries`, example 1).
- **[D] What `.transitive()` does.** It enables "a search within a remote repository", which
  means a Smart Remote repository. In a virtual repository, the transitive search covers only
  the first five remote repositories (`aql-repository-queries`).
- **[D] Virtual repositories.** `items.find({"repo":"my-virtual"})` covers the "local
  repositories and remote repository caches included in the specified virtual repository"
  without `.transitive()`. With it, the query also lists items on Smart Remote members
  (`aql-repository-queries`).
- **[D] Transitive query limitations.** A `.transitive()` query takes no `.sort()` or
  `.offset()`, its `.include()` may name only item and item property fields, and it must
  name a single repository with `$eq`. The number of remote members searched is
  `artifactory.aql.transitive.remote.repos.limit`, five by default
  (`aql-repository-queries`, "Transitive Query Limitations").
- **[D] The CLI's own guidance.** For a remote file that is not yet cached, it says to fetch
  it once, then "Run `jf rt dl` again against the same path", with the example
  `jf rt dl "generic-remote/path/file.zip" ./ --fail-no-op`
  (`https://docs.jfrog.com/artifactory/docs/generic-files.md`, "Download from remote
  repositories").
  - `--transitive` (7.17.0 and later) is offered as an alternative to the first fetch,
    through a virtual repository that includes the remote.
  - The CLI sends the remote's own key, with no `.transitive()` unless `--transitive` is
    given ([research 09](09-jfrog-cli-compatibility.md)).
- **[I] So a remote's key matches its cache.** A `repo` criterion naming a remote matches
  that remote's cached items without `.transitive()`, and the result rows report
  `<remote>-cache`. The CLI then downloads `GET <remote>-cache/<path>`, which Artifactory
  serves.
- **[I] The cache key matches too.** A criterion naming `<remote>-cache` matches the same
  items: the result rows carry that key, and the permission evaluator already resolves it
  to the remote (`internal/authz`).
- **[S, checked 2026-10-22] Pinned CLI download identity.** JFrog CLI 2.126.0 uses
  jfrog-client-go `0646d7b50f9a`: `ResultItem.GetItemRelativePath` joins the returned
  repository/path/name without cache-suffix normalization, and `DownloadService`
  uses that path directly ([searchutil.go](https://github.com/jfrog/jfrog-client-go/blob/0646d7b50f9a/artifactory/services/utils/searchutil.go#L441),
  [download.go](https://github.com/jfrog/jfrog-client-go/blob/0646d7b50f9a/artifactory/services/download.go)).
  cli-artifactory `4a0f3827cfa0` exposes search `--transitive`; its Download flag list
  omits that flag and `setTransitiveInDownloadSpec` instead reads
  `JFROG_CLI_TRANSITIVE_DOWNLOAD` (or the legacy experimental variable).
  [Pinned command/activation](https://github.com/jfrog/jfrog-cli-artifactory/blob/4a0f3827cfa0/artifactory/cli/cli.go#L2651),
  [flag list](https://github.com/jfrog/jfrog-cli-artifactory/blob/4a0f3827cfa0/cliutils/flagkit/flags.go#L631).
  The current [generic-files guide](https://docs.jfrog.com/artifactory/docs/generic-files)
  documents both flag and environment; pinned native testing rejects the download
  flag. This discrepancy belongs in #216; tests use the actual environment behavior.
- **[I, #636] Uncached rows use the normal local remote key**, while actual cache
  rows retain `-cache`; existing cached paths win regardless of predicate match.
  The controlled-peer CLI proof does not establish Artifactory's exact mapping.
  Capture direct/virtual cold and warm keys, duplicate precedence, nested member
  order, partial failures and permission-change behavior on current 7.x in #216.


Confidence:
- **High** that a remote's key matches its cache: two JFrog pages agree.
- **Medium** on the exact semantics of `$ne`, `$match` and `$nmatch` against a remote or
  virtual key, which no page shows.

### 1.5 Actions

- **[D] `items.delete(<criteria>).dryRun("true"|"false")`** works on the items domain only,
  and does not support `sort`, `limit` or `offset` (`aql-syntax`, `aql-examples`).
- **[D] `properties.update(<criteria>).keys(...).newValue("v").dryRun(...)`** updates item
  properties only, with `item.*` paths in the criteria (same pages).
- **Undocumented:** no page gives the response body, the permission each action needs, what
  an action without `.dryRun()` does, the version that introduced them, or a licence tier.
  Section 4 and decision 0012 cover what artifactweave does.
- **[S] What Artifactory 6.20 does,** unconfirmed for 7.x:
  - an action without `.dryRun()` is a dry run: `AqlDeleteItemAction` and
    `AqlUpdateItemPropertyAction` both declare `private boolean dryRun = true;`;
  - `properties.update` changes only keys the item already has
    (`PropertiesServiceImpl.editProperty`: "Only update if property actually exists for
    path.");
  - an action answers the `find` result stream, and leaves out the rows whose action failed
    (`AqlJsonStreamer.actOnRow`: "Don't return rows that failed the action.").
- **[S] Suffixes on actions.** 6.20's grammar accepts `.include()` and `.dryRun()` after
  `items.delete(...)`, and `.keys()`, `.newValue()`, `.include()` and `.dryRun()` after
  `properties.update(...)` (`DomainElement.getChainByDomain`). The 7.x pages list only
  `.limit()`, `.offset()` and `.sort()` as unsupported with `.delete()` (`aql-syntax`,
  "Limitations").

## 2. Searches

The cached definitions in `.specoracle/artifactory-searches-api/` match the specification in
`api/src/artifactory/paths-searches.yaml`, authored in P1.

- **[D] Quick (`artifact`), property (`prop`), checksum, bad checksum, usage, dates, creation
  and pattern** search local repositories and remote caches. Property, checksum and bad
  checksum search also take virtual repositories in `repos`.
  - Quick, property, checksum and bad checksum search allow anonymous callers ("Requires a
    privileged user (can be anonymous)"); creation, dates, usage and pattern search need "a
    privileged non-anonymous user".
  - `X-Result-Detail: info` and `properties` widen each result beyond the `uri`.
- **[D] GAVC, versions and latest version** read Maven coordinates through the repository's
  layout (`pkg/layout`, P0).
  - GAVC, versions, latest version, dependency and build artifacts search allow anonymous
    callers; latest version by properties needs "an authenticated user (not anonymous)".
  - `latestVersion` answers `text/plain`. It needs a layout with `[org]` and `[module]`;
    without `v` it returns the latest release, and with an integration version such as
    `1.0-SNAPSHOT` the latest integration version (the page's example answers
    `1.0-201203131455-2`, a file integration revision).
  - `versions` returns release and integration versions unless `v` names one. Its example lists
    `1.2`, `1.0-SNAPSHOT`, `1.0` in that order, which is neither Maven order nor the Mercury
    order Artifactory sorts with.
  - [S] Artifactory 6.20's handlers (`ArtifactVersionsSearchResource`,
    `ArtifactLatestVersionSearchResource`) read one list from the search add-on's
    `getArtifactVersions`, sorted newest first by `MavenVersionComparator`, which wraps
    versions-maven-plugin's "mercury" comparator (snapshot < alpha < beta < milestone < rc <
    release < sp). An empty list is a 404 `Unable to find artifact versions` from both.
    Latest version takes the first release (404 `Latest release version not found`), the
    first entry a wildcard `v` matches, or the first integration entry for any other `v`
    (both 404 `Latest integration version not found`). The add-on documents `v` as relating
    "to integration versions only".
  - `remote=1` asks remote repositories' upstream: `maven-metadata.xml` for Maven, a remote
    listing for other layouts.
  - `specific=true` (7.37.9) adds remote and virtual repositories to GAVC and answers
    `downloadUri`, `ext`, `version` and `classifier`; the example's `downloadUri` names the
    virtual repository searched.
  - `/api/versions/{repo}/{path}` compares the lowercase `version` property. Its example answers
    `artifacts: []` without `listFiles=1`, and download URLs with it.
- **[D] Build-info searches.** `dependency` and `buildArtifacts` read build-info. `license`
  belongs to the licence feature, and JFrog records Archive Search as "completely
  deprecated in Artifactory 7.90.5"
  ([deprecations](https://docs.jfrog.com/releases/docs/artifactory-deprecations.md)).
  Neither is implemented in P5, and `GET /api/search/archive` currently answers 501.
  P28 owns license and archive-content search; deprecation alone does not exclude the
  capability without a proved replacement and migration path
  ([capability roadmap](../implementation/capability-roadmap.md)).
  - `buildArtifacts` takes `buildNumber: LATEST`, the latest promotion status as
    `buildStatus`, and `mappings[].input` regular expressions. No page documents a 404.
  - [S] Artifactory's `BuildArtifactsSearchResource.get` (6.20 and 7.161.26) refuses a blank
    `buildName`, neither or both of `buildNumber` and `buildStatus` (400s), then a caller
    that is not authenticated (401), and answers 404 `Could not find any build artifacts for
    build '<name>' number '<n>'` (or `status '<s>'`) whenever it finds no file. In 7.161.26
    the anonymous user is authenticated while anonymous access is on, so it may search, and
    `BuildArtifactService.getBuildArtifacts` then needs read on the run (403 otherwise) and
    leaves out the files the caller may not read.
  - [S] It finds a run's files as a promotion does (7.161.26,
    `BuildArtifactService.getBuildArtifactsFileInfos`, §3.6), limited to `repos`, and then
    matches the artifacts left by checksum alone
    (`BuildAqlService.matchRemainingArtifactsBySha1`).
- **[S] No JFrog CLI caller.** jfrog-client-go v1.55.0 and jfrog-cli-core v2.60.0 call none of
  GAVC, versions, latest version, latest version by properties, dependency or build artifacts
  search: `jf rt dl --build` finds a build's files through
  `GET /api/builds/buildArtifacts/...` and AQL (§3.1).
- **[D] Limits for internal and anonymous users.** "All searches return limited results for
  internal and anonymous users (same limits as in the user interface)", configurable by
  system property. This is the shared description on every cached search page.

## 3. Build-info

### 3.1 The API

The Builds API pages carry OpenAPI 3.1 blocks. The spec oracle fetches them from the
`jfrog-artifactory-build-api` index (#162; renamed from `jfrog-artifactory-builds-api`, whose
index answers 404 since 2026-11-12, #1308). The index lists each page once, under its plain
slug (`uploadbuild`, `promotebuild`, ...).

| Operation | Request | Documented response | What the CLI checks [S] |
|---|---|---|---|
| Build upload | `PUT /api/build[?buildRepo=&project=]`, JSON body | 200, 400, 401 and 403 in `uploadbuild`, with no header (2026-11-12). Its `uploadbuild-1` twin, which documented 204 with `X-Checksum-Sha256`, answers 404 (2026-11-12). [S] 6.20's `BuildResource.addBuild` answers 204, and [J] [RTFACT-20291](https://jfrog.atlassian.net/browse/RTFACT-20291) (2019, open) asks for a 201 in place of the upload's 204. No 7.x release note records a change. **[I]** which of 200 and 204 7.x answers, and whether it still sends `X-Checksum-Sha256`; the server keeps 204 with the header ([#1381](https://github.com/weaveplatform/artifactweave/issues/1381)) | 200, 201 or 204, and reads `X-Checksum-Sha256` from the response for `--detailed-summary` (`artifactory/services/buildinfo.go`, `PublishBuildInfo`) |
| All builds | `GET /api/build[?project=]` | 200 `{uri, builds[{uri:"/<name>", lastStarted}]}`; no 404 listed | not called |
| Build runs | `GET /api/build/{name}[?project=]` | 200 `{uri, buildsNumbers[{uri:"/<number>", started}]}`; 404 | 200; 404 means not found |
| Build info | `GET /api/build/{name}/{number}[?started=&diff=&project=]` | 200 `{uri, buildInfo}`; 404. `diff` names "an older build to which you want to compare contents", for the Builds Diff | 200; 404 means not found; never sends `diff` |
| Build append | `POST /api/build/append/{name}/{number}[?started=&buildRepo=&project=]` | 204 | not called: `jf rt build-append` appends locally |
| Promotion | `POST /api/build/promote/{name}/{number}[?project=]`, `application/vnd.org.jfrog.artifactory.build.PromotionRequest+json` | 200 `{messages[]}` | 200 (`artifactory/services/promote.go`) |
| Rename | `POST /api/build/rename/{name}?to=` | 200 `text/plain`, `Build renaming of '<from>' to '<to>' was successfully started.` | not called |
| Retention | `POST /api/build/retention/{name}[?async=]`, `count` typed `integer` | 200 | **204** (`artifactory/services/discardBuilds.go`); `count` is sent as a **string** (`MaxBuilds string json:"count,omitempty"`) |
| Delete | `DELETE /api/build/{name}?buildNumbers=&artifacts=0\|1&deleteAll=0\|1` | 200 `text/plain`, `The following builds has been deleted successfully: 'my-build#51', 'my-build#52', 'my-build#55'.` (`deletebuilds`) | not called |
| Delete (multiple) | `POST /api/build/delete`, `{project, buildName, buildNumbers[], deleteArtifacts, deleteAll}` | 200 `text/plain`, the same text as delete | 200 or 204 |
| Build artifacts | `GET /api/builds/buildArtifacts/{name}/{number}/{build-info repo}` | undocumented | 200 `[{repo, path, name}]`; any error falls back to AQL (`artifactory/services/utils/artifactoryutils.go`) |

- **The Builds Diff.** `getbuildinfo` links `diff` to a "Builds Diff" page that now redirects
  back to `getbuildinfo`, so no 7.x page gives its response.
  - **[S] What 6.20 checks** (`BuildResource.getBuildInfo`): `diff=null` is a 400
    `Parameter 'diff' must contain a value, if specified.`; a number with no run is a 404
    `No build was found for build name: <name> , build number: <diff> `; a run that started
    before the one to compare with is a 400 `Build number should be greater than the build
    number to compare against.`
  - **[S] The response model** is `BuildsDiff`: `artifacts`, `dependencies` and
    `properties`, each with `new`, `updated`, `unchanged` and `removed` lists of entries
    with `name`, `diffName`, `module`, `type`, `sha1`, `md5` and `uri`. The closed
    `RestAddon.getBuildsDiff` fills it, so how entries are matched is not known.
- **[D] Linking artifacts.** For the Builds UI to link an artifact in `modules[].artifacts`,
  it must already exist with matching checksums, and carry `build.name` and `build.number`
  properties equal to the document's `name` and `number`; otherwise the UI shows "No path
  found (externally resolved or deleted/overwritten)" (`uploadbuild`, "Link artifacts to
  the build"). The page states these as what the UI needs, not as a check on the upload.
- **[D] Permissions.**
  - Upload needs deploy permission on the build, plus delete to overwrite an existing
    build-info artifact.
  - Reads need read permission on the build.
  - Promotion needs deploy; rename needs deploy and delete; retention and deletion need
    delete.
- **[D] Promotion options.** By default it covers all artifacts of all scopes, with
  dependencies off. `scopes` are additive, and the target may be a virtual repository
  (5.7 and later). `properties` are attached to the build's artifacts whether or not a target
  is given.

### 3.2 The document

- **[S] What the CLI sends.** build-info-go's `BuildInfo` sends `name`, `number`, `agent`,
  `buildAgent`, `modules`, `started`, `durationMillis`, `properties`, `artifactoryPrincipal`,
  `url`, `issues`, `artifactoryPluginVersion` and `vcs`. It sends no `version` field.
  `started` uses the layout `2006-01-02T15:04:05.000-0700` (`entities/buildinfo.go`).
- **[D] The OpenAPI schema** additionally lists `version`, `type`, `licenseControl` and
  `buildRetention`.
- **[S] Module types** include `build`, `generic`, `maven`, `gradle`, `docker`, `npm`, `nuget`,
  `go`, `python`, `terraform`, `helm`, `conan`, `nix`, `uv`, `gem`, `apk`, `cargo` and
  `debian`. A module of type `build` names another build as `<name>/<number>`, and the CLI's
  build searches follow such modules recursively (`getAggregatedBuilds`).

### 3.3 Identity and storage

- **[S] A run, not a number, is the identity.** One build name and number may have several
  runs. `jf rt bp --overwrite` counts how often a number appears in the build runs, and sends
  that number that many times in `POST /api/build/delete` (jfrog-cli-artifactory
  `artifactory/commands/buildinfo/publish.go`, `CalculateBuildNumberFrequency`, whose comment
  reads "the build number is not unique"; jfrog-client-go `createDeleteBuildInfoBody`). A run
  is identified by name, number and `started`, not by name and number alone.
- **[S] The document is stored as an item.**
  - It lives in `<project>-build-info`, at `<name>/<number>-<started epoch ms>.json`.
  - The repository is `artifactory-build-info` when the project is empty or `default`
    (`GetBuildInfoRepositoryByProject`).
  - The CLI's query for it matches `path` against the encoded name and `name` against
    `<encoded number>-<timestamp>.json`.
- **[S] How names and numbers are encoded** (`aqlquerybuilder.go`,
  `encodeForBuildInfoRepository`):

  | Character | Encoding |
  |---|---|
  | `/` | `%2F` |
  | `\` | `%5C` |
  | `\|` | `%7C` |
  | `*` | `%2A` |
  | `?` | `%3F` |
  | `'` | `%22` (as written in the source) |
  | `:` | `%3A` |
  | `;` | `%3B` |
  | `%` | `%25` |

  Any whitespace becomes a space, and a space next to an encoded `/` becomes `%20`.
- **[S] `LATEST`.** The CLI finds the latest number with
  `items.find({"type":"file","repo":"<project>-build-info","path":{"$match":"<encoded name>"}}).sort({"$desc":["created"]}).limit(1)`,
  then strips the name after its last `-` (`GetLatestBuildNumberFromArtifactory`,
  `CreateAqlQueryForLatestCreated`).
- **[S] Build-append** finds the document's SHA-1 and MD5 by querying that item
  (`CreateAqlQueryForBuildInfoJson`).
- **[S] Raw paths.** The promotion URL path-escapes name and number with `url.PathEscape`, so
  a `/` arrives as `%2F` in the path (`buildUrlWithEscapingSlash.go`). A router that decodes
  the path before matching splits such a name.

### 3.4 Properties on upload

- **[S] The CLI sets the build properties itself.** `jf rt u --build-name --build-number`
  adds the matrix parameters `build.name=<n>;build.number=<v>;build.timestamp=<ms>`
  (jfrog-cli-core `common/build/buildutils.go`, `CreateBuildProperties`). The server already
  stores matrix parameters as properties (P3).
- **[S] VCS properties after publishing.** `jf rt bp` may set CI VCS properties on the build's
  artifacts through `PUT api/storage` and the build-artifacts API
  (`commands/buildinfo/civcs_props.go`).

### 3.5 Terraform

- **[S] No provider manages build-info.** Neither jfrog/artifactory nor jfrog/platform does.
  The only use of `api/build` in either is a release-bundle test fixture
  (`resource_artifactory_release_bundle_v2_test.go`). Build permissions are already covered
  by `platform_permission` (#85).

### 3.6 Promotion and retention in Artifactory's source

The open source edition carries the REST resource and the promotion logic; the discard
itself is in the closed Pro build add-on.

- **[S] Promotion** (`BuildResource.promote`, `BuildPromotionHelper`, `BaseBuildPromoter`):
  - It answers **400 when `failFast` is set and any message is an error or a warning**,
    and 200 otherwise, with `{messages[]}` either way. A missing build or target repository
    is 404; a fail-fast promotion with artifacts it cannot find is 400.
  - A virtual target becomes its default deployment repository.
  - Artifacts are the items carrying the run's `build.name` and `build.number` properties
    whose SHA-1 is an artifact's, in `sourceRepo` when one is given. Dependencies are found
    by checksum alone, in any repository, filtered by `scopes`. An unmatched artifact or
    dependency is an error: `Unable to find artifact '<name>' of build '<name>' #<number>`.
  - [S] 7.161.26 chooses the files differently (`BuildPromotionService.collectItems`,
    `BuildArtifactService.getBuildArtifactsFileInfos`). With no `sourceRepo`, when every
    artifact names its `originalDeploymentRepo` (a virtual one standing for its default
    deployment repository) and its path, each is the file there if its SHA-1 matches; one
    miss sends every artifact to the property route
    (`collectBuildArtifactFileInfosByManifest`; the deduplication switch
    `build.artifacts.query.deduplication.enabled` is off by default). The property route
    queries files with the run's `build.name`, `build.number` and `build.timestamp`, then
    without the timestamp if that finds none (`BuildAqlArtifacts`), and each file takes the
    entry with its SHA-1 at its own path with its name, else the first such entry left,
    consuming it (`BuildAqlService.matchDistinctArtifactsToFileInfos`). Files in virtual,
    release bundle or trash repositories are skipped. A dependency is the readable file with
    its SHA-1 that `BuildDependencyService.getDependencyFileInfoSelector` settles on: local
    or federated over a cache, then at the dependency's path, then named as its id, else the
    first found. Decision 0014 follows this.
  - Files are moved or copied to the target at the paths they had, with the dry-run and
    fail-fast flags passed on. What a fail-fast move had done before the error stays done.
  - `properties` are added to the files at the target, or where they are without one; a
    file the caller may not annotate is a warning.
  - The promotion is recorded only with a `status`, not in a dry run, and not when a
    fail-fast promotion met an error or warning. Each case adds an info line such as
    `Skipping promotion status update: no status received.`
  - Message levels are the status entries' level names: `ERROR`, `WARNING`, `INFO`
    (`PromotionResult`). The docs show them in lower case. The Jenkins plugin fails a
    promotion on a `WARNING` or `ERROR` line (`jfrog/hudson-artifactory-plugin`,
    `ArtifactoryPromoter`).
- **[S] Retention** (`BuildResource.retention`, `BuildServiceImpl.addBuild`):
  - A `count` of 0 is refused with 400 "Max count retention needs to be a positive number".
    build-info's `BuildRetention` defaults `count` to -1, which keeps any number of runs.
  - `async` is a plain boolean parameter, so an absent one is false and the request discards
    before answering, unless the `build.retention.always.async` property is set. The docs give
    true as the default.
  - The request is one discard; it records no lasting policy. A published document's
    `buildRetention` is applied once, after the run is stored.
  - `minimumBuildDate` is a `java.util.Date`, which Jackson reads from epoch milliseconds or
    a timestamp.
- **[I] Protected numbers and `count`.** The closed add-on decides whether runs of a
  protected number count towards `count`. Build retention mirrors Jenkins's "discard old
  builds", whose log rotation counts builds kept forever towards the number kept.

## 4. Inferred and undocumented

These points are not stated by any 7.x source. Decision 0012 or 0014 records what
artifactweave does for each.

- **[I] Reading a number without `started`.** `GET /api/build/{name}/{number}` without
  `started` answers the most recent run with that number.
- **[I] What actions return.** A dry run must show which items it would touch, which suggests
  `.delete()` and `.update()` answer in the `find` shape: the affected rows and a `range`.
  Artifactory 6.20 does, leaving out the rows whose action failed (§1.5).
- **[I] What actions need.** `.delete()` would follow `DELETE` and need delete permission on
  each item; `.update()` would follow set-properties and need annotate permission.
- **[I] An action without `.dryRun()`.** Every documented example names it, so no 7.x page
  shows the default. Artifactory 6.20 defaults to a dry run (§1.5), and only a dry run makes
  leaving it out harmless.
- **[I] Offset beside a property include.** Whether `.offset(N)` counts joined
  item-property rows, as `.limit(N)` does, and whether an item the window cuts keeps all its
  properties since 7.104.5 (§1.2).
- **[I] Out of P5.** `item.infos` needs who modified an item's properties and their
  checksum, which the item store does not keep; it currently answers 400 as unsupported.
  P28 owns that domain and its property-change metadata
  ([decision 0012](decisions/0012-search-and-aql.md),
  [capability roadmap](../implementation/capability-roadmap.md)). The `releases` and
  `release_artifacts` domains, which depended on release bundles v1, are served since P15
  ([#2090](https://github.com/weaveplatform/artifactweave/issues/2090)).
- **[D] Release fields.** `name`, `version`, `status`, `created`, `signature`, `type`,
  `storing_repo`, `keep` (Int) and `source_service_id`; a release artifact's `path`, "the
  release artifact full repo path" (`aql-entities-fields-reference`). `release` is a field
  path name. [S] Artifactory 6.20 has the same fields up to `storing_repo`, all of them
  defaults, with `created` a date (`AqlPhysicalFieldEnum`); its `status` is the bundle's
  transaction status (`BundleTransactionStatus`: `COMPLETE`, `INPROGRESS`, `FAILED`,
  `CLOSE_INPROGRESS`) and `type` `SOURCE` or `TARGET` (`BundleType`). It links
  `artifact_bundles` to `bundle_files` and `bundle_files` to `nodes` by node id, both ways
  (`AqlTableGraph`), renders `release.<field>` and `release_artifact.repo_path`, and nests
  related rows under `releaseBundles` and `releaseBundleFiles` (`AqlRestResult.Row`).
- **[I] Release rows in 7.x.** No 7.x page shows a release row: artifactweave renders
  6.20's names and keys, `status` as the Artifactory bundle view's (`IN_PROGRESS` rather
  than 6.20's `INPROGRESS`), `keep` as 1 or 0, `source_service_id` only for a received
  version, and a release artifact's `path` as where this instance holds it (a source
  version's stored copy); an item reached from a release artifact steps no further. Only
  an administrator may query the domains (403 otherwise), and they are evaluated in memory
  with the result cap on what is returned.
- **[D] Items reach release artifacts.** The AQL architecture diagram
  (`artifactory-query-language`, "AQL Architecture", "Supported from Version 6.0") links
  Item and Release Artifact both ways, and Release Artifact and Release. It draws Item
  once, linked to Artifact and Dependency too, so a build path's item reaches them as the
  found item does: `items.find({"artifact.item.release_artifact.<field>"})` and
  `builds.find({"module.artifact.item.release_artifact.release.<field>"})`. [S] 6.20's
  grammar agrees: `ItemDomainsElement`, which the artifact and dependency elements step
  into, offers `release_artifact`, and `AqlTableGraph` links `nodes` and `bundle_files`
  by node id. [I] That 7.x keeps 6.20's grammar; no 7.x page or client sends such a query
  (jfrog-client-go names `release_artifact.release.*` from the found item only,
  `aqlquerybuilder.go`). artifactweave serves `release_artifact.*` and
  `release_artifact.release.*` from an items query's found item and, since #2142, from
  the item a build path reaches in items, builds and build.promotions queries; it refuses
  such a query from a non-administrator with the release domains' 403, keeps the earlier
  400 for a transitive query and a release bundle's query, and refuses more than 64 release
  comparisons or 10000 release artifact paths with 400.
- **[I] Nested rows in 7.x.** How 7.x tells nested rows of one domain apart and orders
  them, and whether it nests runs and items a non-admin may not read, with their
  properties and statistics (§1.2).
- **[I] Nested properties and statistics in 7.x.** That 7.x nests them as 6.20 does, with
  6.20's keys, folding and `@<key>` filter; whether several `@<key>` includes of related rows
  must all hold or any of them, where those of the found items need any; and whether
  `property.key` or `property.value` alone lists only that part (§1.2).
- **[I] `@` and `@*` in 7.x.** That 7.x reads `@` as every key, which only the "Sorting in
  AQL" example shows, and `@*` as 6.20 does; that the rows they nest fold by value; and that
  an item's `stats` row without data is left out, as 6.20 drops it (§1.2).
- **[I] Root rows.** A root row's times, and whether a non-admin's root row follows the
  repository's include and exclude patterns (§1.1).
- **[I] The 408's message**, which no page gives (§1.3).

## 5. Versions at the research baseline

| Component | Version |
|---|---|
| JFrog Artifactory docs (AQL, searches) | read 2026-10-15 |
| JFrog Builds API reference | read 2026-10-15 |
| JFrog CLI | 2.126.0 (acceptance) |
| jfrog-client-go | `0646d7b50f9a` |
| jfrog-cli-artifactory | `4a0f3827cfa0` |
| build-info-go | `f9d40441f262` |
| jfrog-cli-core | `b47892ded3a0` |
| Artifactory open source edition (mirror) | 6.20.0, `b99e5649bcad` |
| jfrog/build-info (Java) | `4f0d5407279e` |

## 6. Artifactory 7.x check

Checked against Artifactory 7.161.32 on 2026-10-17 ([#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

**Sources.** JFrog's current documentation, read on 2026-10-17 (the pages named below), and the Artifactory release notes: self-managed 7.84.3 to 7.161.32 ([self-managed releases](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases)), SaaS 7.80.0 to 7.174.0 ([SaaS releases](https://docs.jfrog.com/releases/docs/artifactory-saas-releases)), the [known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues) and the [deprecations](https://docs.jfrog.com/releases/docs/artifactory-deprecations). JFrog no longer publishes the notes for 7.0 to 7.83 (the [end-of-life page](https://docs.jfrog.com/releases/docs/artifactory-end-of-life) keeps only their dates), so a change in that range shows only through the current documentation. The pages read again are [artifactory-query-language](https://docs.jfrog.com/artifactory/docs/artifactory-query-language.md),
[aql-performance](https://docs.jfrog.com/artifactory/docs/aql-performance.md), [aql-query-output](https://docs.jfrog.com/artifactory/docs/aql-query-output.md), [aql-query-execution](https://docs.jfrog.com/artifactory/docs/aql-query-execution.md),
[aql-search-criteria](https://docs.jfrog.com/artifactory/docs/aql-search-criteria.md), [aql-entities-fields-reference](https://docs.jfrog.com/artifactory/docs/aql-entities-fields-reference.md), [searchaql](https://docs.jfrog.com/artifactory/reference/searchaql.md) and the
search references.

**Confirmed for 7.x:** the AQL rules of section 1 were taken from these pages and stand:
- the query size limit, 6,000 characters, from [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed);
- `scan-factor`, from 7.133.0, and `.limit()` read before permission filtering;
- the 408 timeout;
- throttling with 429, from 7.84, off by default from 7.84.16;
- the SaaS result cap.

Two 7.x changes back the repository-pattern rule:
- AQL results honour include and exclude patterns for non-admins from [7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed), "so AQL
  results align with repository access rules and other search methods";
- concurrency limits apply globally and per user from the same release.

**[I] Whether 7.x throttles by default** is unconfirmed. The 7.146.7 note says an AQL limit
"includes concurrency limits at both global and per-user levels", and names no property. The
only documented switch, `artifactory.aql.queries.limit.enabled`, has defaulted to `false`
since 7.84.16 ([aql-performance](https://docs.jfrog.com/artifactory/docs/aql-performance.md),
"How Do I Configure AQL Rate Limiting?"), so a default instance may answer no 429 at all.
artifactweave sets no concurrency limit (`internal/artifacts/adapters/http/aql.go`). The
default is to verify against a live Artifactory
([#216](https://github.com/weaveplatform/artifactweave/issues/216)).

**Where artifactweave differed.** The audit of 2026-10-18 found code that differed from the
pages above: the size limit's message, the query timeout, the long relative-time units,
criteria lists, related-domain includes and the properties and statistics of their rows,
`item.infos`, repository roots, and the Builds API's publish status, `buildRepo`, `diff` and
rename and delete texts.
[#410](https://github.com/weaveplatform/artifactweave/issues/410),
[#411](https://github.com/weaveplatform/artifactweave/issues/411),
[#412](https://github.com/weaveplatform/artifactweave/issues/412),
[#445](https://github.com/weaveplatform/artifactweave/issues/445),
[#494](https://github.com/weaveplatform/artifactweave/issues/494) and
[#506](https://github.com/weaveplatform/artifactweave/issues/506) brought the code in line,
and the 7.x check sections of [decision 0012](decisions/0012-search-and-aql.md#artifactory-7x-check)
and [decision 0014](decisions/0014-build-info.md#artifactory-7x-check) state each rule. The
Builds Diff remains unimplemented ([DV-088](../implementation/deviations.md#api-behaviour));
P28 owns contract capture and implementation. No release
after 7.161.32 self-managed or 7.174.0 SaaS, checked on 2026-10-19, changes them.

The search APIs' rate limiting ([7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed)) and the bad checksum search's 10,000 cap
([7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed)) are in decision 0012.

**Changed or added in 7.x (build-info):**
- **Duplicate entries.** From 7.90.15 self-managed and 7.98.5 SaaS,
  `artifactory.build.block.duplicate.entries` (default `true`) fails a build-info publish that
  has duplicate entries ([known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues), RTDEV-47671).
  - **[S] The source's default differs.** 7.161.26 defines the setting with a default of
    false (`ConstantValues.buildBlockDuplicateEntries`, `build.block.duplicate.entries`,
    read by `BuildSysConfigService.isBuildBlockDuplicateEntries` in `BuildCreateCommand`),
    where the known issue documents true.
  - **Captured on JFrog 7.184.0.** A publish whose module lists an artifact twice answers 204
    and both copies are returned, so the check is off there. artifactweave's default follows
    it (decision 0014, #2883).
  - **What the sources say.** The known issue describes the case as "the same artifact was
    used in the build more than once", and the [7.90.13 note](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-79013-self-managed) as "duplicate artifacts"
    making the publish fail "with an error". Neither defines a duplicate, or gives the status
    or message. The [Build Upload reference](https://docs.jfrog.com/integrations/reference/uploadbuild.md) lists only 400 for a bad body, 401
    and 403.
  - **What is not a duplicate.** [7.161.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed) fixed the Build Info UI
    "incorrectly" deduplicating artifacts of one build "that shared the same hash sum but were
    located in different paths" (RTDEV-71186), and 7.125.4 made release bundles keep "the same
    artifact in multiple paths" from different modules. Files sharing a checksum, and a file
    in several modules, are therefore legitimate.
  - **[S] The client's own rule.** The JFrog CLI merges the partial records of one module
    before publishing: artifacts with the same name and SHA-1 are one artifact, and
    dependencies with the same id and SHA-1 are one dependency (`build-info-go`,
    `entities/buildinfo.go`, `mergeArtifacts` and `mergeDependenciesLists`). It merged
    artifacts by SHA-1 alone until a release that keeps files sharing content under
    different names, such as a `.nupkg` and its `.snupkg`, apart (its `RELEASE.md`).
  - **[I] artifactweave's rule** follows from these: within one module, two artifacts with
    the same name, path and checksums, or two dependencies with the same id and checksums,
    are a duplicate, answered with 400 when `build.block_duplicate_entries` is on
    (decision 0014).
- **Same-checksum dependencies.** Promotion finds every dependency, even when several share
  a SHA ([7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed)).
  In 7.161.26 each is chosen without regard to the others, so several may be one file.
- **Folder entries.** Build-info entries that name a folder are ignored rather than failing
  ([7.161.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)).
- **Failed searches.** A failed build-info search by artifact answers 400, not 500
  ([7.161.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed)).
- **Empty statuses.** A publish with an empty `statuses` section is accepted ([7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed)).

[#353](https://github.com/weaveplatform/artifactweave/issues/353) brought decision 0014 up to date with the duplicate entries, same-checksum and
folder points; the build artifacts search already answered 400 to a request it could not
run.

**Unconfirmed for 7.x:** the **[S]** claims from Artifactory 6.20, which stay on [#216](https://github.com/weaveplatform/artifactweave/issues/216):
- the domain joins (section 1.1);
- the promotion row keys (section 1.2);
- the keys, folding and `@<key>` filter of nested properties and statistics (section 1.2);
- `@*` as every key, the folding of the rows `@` and `@*` nest, and no `stats` row without
  data (section 1.2);
- the pre-scope build drop;
- the actions' default dry run, update rule, row shape and suffixes (section 1.5);
- the versions, latest version and build artifacts handlers (section 2);
- promotion and retention (section 3).

The **[S]** claims from the JFrog CLI and build-info-go describe current clients and need no
7.x check.
