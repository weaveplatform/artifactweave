# 0012: Search and AQL

Status: Accepted (2026-12-10)

Implementation status (2026-12-10): **implemented in P5 (Done 2026-10-16)** ([Build status](../../implementation/plan.md#build-status)).
The P5 grammar, actions and searches extend the P3 query shape, with upstream discovery and transitive search from P9 and the two release domains from [P15](../../implementation/plan.md#p15-qualification-record).
P28 owns the remaining search and AQL contracts, and P34 owns the MySQL dialect.
P19 owns the Artifactory comparisons on [#216](https://github.com/weaveplatform/artifactweave/issues/216).

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 22 section 6](../22-aql-searches-build-info.md#6-artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)); audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

## Context

Artifactory Query Language is how the JFrog CLI resolves every file specification
(`jf rt u/dl/s/cp/mv/del/sp` all post AQL) and how users search. The grammar covers
domains (`items`, `builds` and more), criteria with comparison and pattern operators,
property criteria, includes, sorting, offset, limit and transitivity, plus two actions that
change items. The GET search endpoints (quick, property, checksum, pattern, GAVC, dates,
versions) are specialisations of the same queries. The metadata lives in SQLite and
PostgreSQL. [Research 22](../22-aql-searches-build-info.md) holds the facts this record
relies on.

Current domain refusals below are implementation boundaries. P15 serves the release
domains ([#2090](https://github.com/weaveplatform/artifactweave/issues/2090)); P28 owns
`item.infos` and remaining archive/search/index capabilities; P34 owns the
MySQL dialect. The [capability roadmap](../../implementation/capability-roadmap.md)
requires a named replacement before excluding a deprecated interface, including archive
queries. P19/P41 retain the live-comparison obligations.

## Decision

`internal/artifacts/core/aql` is a parser for the AQL grammar in
[02-artifactory-core-api-inventory](../02-artifactory-core-api-inventory.md) and a
compiler to SQL per dialect.

**Domains.** The domains and fields are those in research 22 §1.1:
- **Primary domains:** `items`, `builds`, `build.promotions`, `releases` and
  `release_artifacts`.
- **Secondary domains,** named by their full relation path from the primary domain in
  either direction: `property` (the properties of whichever item, module or build the path
  reaches), `stat`, `module`, `artifact`, `dependency` and `item`. For example,
  `artifact.module.build.name` from items, and `module.artifact.item.name` from builds.
- **`$msp`** works on item, module and build properties.
- **How paths join**, as Artifactory's SQL joins its tables (research 22 §1.1):
  - an item relates to the build artifacts and dependencies whose SHA-1 is its actual
    SHA-1; files relate to their module, modules to their run, promotions to their run;
  - each relation path is joined once per query, so every criterion on one path meets the
    same row: `artifact.module.build.name` and `artifact.module.build.number` must hold for
    one run, which is what the JFrog CLI's `--build` searches rely on;
  - a path that reaches no row reaches a null row, as an outer join does. No criterion holds
    on it, `$ne` and a negative property criterion included, but an `$or` alternative on
    the found row can still match;
  - a dependency's `name` is its id and its `scope` its scopes joined with `,`, as
    Artifactory stores them.
- **Builds and promotions rows** render `build.<field>` and `build.promotion.<field>` in
  alphabetical order, leaving out empty values; every field is a default. A build's `repo`
  is its project's build-info repository.
- **`releases` and `release_artifacts`** are served over the release bundle v1 versions
  this instance holds ([0023](0023-release-bundles-and-distribution.md), "Storing
  repository and search"; [#2090](https://github.com/weaveplatform/artifactweave/issues/2090)):
  the versions the Artifactory bundle view lists, signed and stored source versions and
  received ones. An OPEN version exists only on Distribution's side, as on JFrog's, and is
  not listed.
  - The fields are the reference's ([aql-entities-fields-reference](https://docs.jfrog.com/artifactory/docs/aql-entities-fields-reference.md),
    "Release Domain Fields" and "Release Artifact Fields"): `name`, `version`, `status`,
    `created`, `signature`, `type`, `storing_repo`, `keep` and `source_service_id`, and
    `path`. `status` is the view's (`COMPLETE`, `IN_PROGRESS`, `FAILED`), which is what
    Artifactory's AQL reads from its `artifact_bundles` table (6.20
    `BundleTransactionStatus`); `type` is `SOURCE` or `TARGET` (6.20 `BundleType`);
    `keep` is 1 for a version retention keeps; `source_service_id` is a received
    version's source instance. `created` compares as a time, as 6.20 types it.
  - A release artifact's `path` is the `<repo>/<path>` this instance holds it at: the
    stored copy, `<storing repo>/<name>/<version>/<target path>`, for a source version,
    and its target path for a received one.
  - Relation paths step from a version to its artifacts (`release_artifact`), from an
    artifact to its version (`release`) and to the item at its path (`item`), and from
    that item back to the artifacts at its path, as 6.20's `AqlTableGraph` links
    `artifact_bundles`, `bundle_files` and `nodes`. An item reached that way steps no
    further.
  - An item reaches the release artifacts at its path and their version,
    `release_artifact.<field>` and `release_artifact.release.<field>`, in a query's
    criteria and its include, as the 7.x architecture diagram links Item and Release Artifact
    ([artifactory-query-language](https://docs.jfrog.com/artifactory/docs/artifactory-query-language.md),
    "AQL Architecture", "Supported from Version 6.0"). That item is an items query's found
    item, or the item a build path reaches from an items, builds or build.promotions query:
    `artifact.item.release_artifact.<field>` and `dependency.item.release_artifact.<field>`
    from items, `module.artifact.item.release_artifact.release.<field>` and
    `module.dependency.item.release_artifact.<field>` from builds, and the same behind
    `build.` from promotions
    ([#2142](https://github.com/weaveplatform/artifactweave/issues/2142)). The diagram draws
    Item once, linked to Artifact and Dependency as to Release Artifact, and [S] 6.20's
    grammar offers `release_artifact` from every item a path names: `ItemDomainsElement`,
    which `BuildArtifactDomainsElement` and `BuildDependenciesDomainsElement` step into,
    lists it, and `AqlTableGraph` links `nodes` to `bundle_files` whichever table led to
    the node. [I] 7.x keeps that grammar; no 7.x page or client shows such a query. A
    release path steps no further. A store's SQL cannot join the release rows, so the
    server reads them first and rewrites the query's criteria on them into criteria on the
    items they step from (`aql.Query.BindReleases`): a row matches when the criteria hold
    with no release artifact at that item's path, or with one at its path on which they
    hold. That is the outer-join rule of every relation path, since AQL criteria are `$and`
    and `$or` of comparisons and none holds on the null row. Each item a release path
    steps from (its anchor) chooses its release artifact on its own, and its path criteria
    share the anchor's row with the query's other criteria on that path, in one join. Such
    a query is an administrator's (the 403 above), from builds and build.promotions too; a
    server without the release reader, a transitive query and a release bundle's query keep
    the 400 the query had before: for the found item the unsupported field, and for an item
    a build path reaches the unknown field, or the include of nothing its path reaches, at
    the same offset. More than 64 release comparisons, or more than 10000 release artifact
    paths to bind, answer 400; an anchor's paths count once for each choice of the other
    anchors' artifacts they are written beside.
  - Rows render as builds rows do, `release.<field>` in alphabetical order with every
    field a default, except that a release artifact's `path` renders as
    `release_artifact.repo_path` and nested rows group under `releaseBundles` and
    `releaseBundleFiles`, which are 6.20's `AqlRestResult.Row` names (the 7.x reference
    shows no release row).
  - Criteria, `.include`, `.sort`, `.offset`, `.limit` and the result cap work as for
    builds. Without a sort, versions order by `created`, `name` and `version`, and a
    version's artifacts by path.
  - Only an administrator may query them, since bundle administration is an
    administrator's in P15 (0023): anyone else gets 403 "AQL release domains need an
    administrator", and an anonymous caller the AQL 403. Items a release artifact reaches
    keep the item read filter of nested rows.
  - The artifacts module reads them through `BundleReader` in `internal/releases/api`, which app binds
    to `releases.BundlesOf` over the store, because the artifacts module is built before
    the releases module. They are evaluated in memory, as `SelectBuilds` evaluates
    builds, over every version read in windows; the result cap trims what is returned,
    not what is read. A server built without the reader answers both domains the 400 it
    gave before they were served.
- **Not delivered (owner: P28).** The remaining AQL work includes item information.
  **`item.infos`** is a documented primary domain, `item.infos.find(...)`
  ([aql-entities-fields-reference](https://docs.jfrog.com/artifactory/docs/aql-entities-fields-reference.md),
  "Item Info Domain Fields"). It answers the same 400 naming the domain, because the item
  store keeps no record of who changed an item's properties or of their checksum
  ([research 10](../10-scope-and-tiers.md#product-families)).
- **The deprecated `archive` domain and `entry` fields** answer the documented parse error.
- **Repository roots.** Every repository that stores items has a root, and `items.find`
  returns it as a row like any folder: the repository's key (a remote's as `<key>-cache`),
  path `.`, name `.`, type `folder` and size 0. A root that has a record, which setting a
  property on it creates, carries that record's times and properties. One without a record
  has no times, properties or statistics, sorts before the stored items its sort keys tie
  with, and roots order among themselves by key. A virtual repository stores nothing and
  has no root. The JFrog CLI skips a result named `.` when it reduces folders for a
  download, copy, move or delete (jfrog-client-go `artifactory/services/utils/searchutil.go`
  and `deleteutils.go`), so `jf rt s` of files, `jf rt dl` and `jf rt del` are unchanged;
  `jf rt s <repo>/ --include-dirs` lists the root as `<repo>/`, as it would against 7.x.
  `items.delete` passes a root over, as **Actions** sets out. The GET searches build their
  queries in code and return no root without a record.

**Remote and virtual repositories.** A `repo` criterion follows research 22 §1.4. Its keys
resolve against the configured repositories before the query runs, on every engine:
- **A remote's key matches its cached items** without `.transitive()`.
- **`<remote>-cache` matches the same items.** A key ending in `-cache` names a cache only
  when no repository has that key, so a local repository called `x-cache` keeps its own.
- **Result rows report `<remote>-cache`.** The CLI's follow-up `GET` of that path then
  reaches the cache.
- **A virtual repository's key expands** to its local and federated members and its
  remote members' caches, through nested virtual repositories. A member that leads back
  to a virtual repository already expanded is skipped. An `$eq` naming a virtual repository adds
  `virtual_repos` to the rows implicitly, beside the default fields.
- **A key no repository has** keeps the plain comparison.
- **Operators.** `$eq` holds for an item in the expansion of its key, and `$ne` for an item
  outside it. `$match` holds for an item whose reported key matches the pattern, or that
  lies in the expansion of a configured key the pattern matches; `$nmatch` holds exactly
  when `$match` does not. So `"libs-*"` reaches what `libs-virtual` stands for under
  `$match`, and excludes it under `$nmatch`. The ordering operators compare the reported
  key, like any text field.
- **`.transitive()`** dispatches read-only `items.find` to an authenticated Smart
  peer that discovery identifies as a local repository (#634/#636). It retains the
  ordinary local/cache search and adds transient upstream rows. Every Boolean
  alternative must constrain the same repository with `$eq`; sort, offset, non-item
  primary domains and includes outside Items/ItemProperties are rejected. The peer
  receives a newly serialized query with the discovered repository key, a bounded
  limit and no transitive suffix, preventing recursive search amplification.
- **Virtual transitive search** walks configured membership in declaration order,
  depth first, and searches the first five distinct remote members. All members'
  actual caches and local items remain eligible. A virtual repeated on its own route
  and a member key no repository has are skipped, as 7.x's member resolution skips
  them (decision 0008, R2; #1252); traversal beyond eight virtual levels or 256 nodes
  fails closed.

  **Not delivered (owner: P28).** The remaining setting work includes the member limit.
  Configurable `artifactory.aql.transitive.remote.repos.limit` is not offered ([DV-204](../../implementation/deviations.md#api-behaviour)). Default five and the
  query restrictions are documented; nested ordering/bounds remain [I]/#216.
- **Transient identity and precedence [I].** An actual cached result reports
  `<local-remote>-cache`. An upstream-only result reports the normal local remote
  key so ordinary downloads can fetch it; no item, blob or query-cache entry is
  created by search. Existing cached paths suppress conflicting peer rows even when
  the cached item's current metadata did not match the query, so peer checksums do
  not describe a path that would deliver different cached bytes. Identical peer
  duplicates collapse; conflicting duplicate rows fail the source response.
- **Authority and failures.** Original and current user/token grants and member and
  traversed virtual patterns filter results; administrators retain the documented
  AQL pattern exemption. Each retained upstream file and its source/credential
  revision is fenced again after all peers finish. Queries are bounded to one minute,
  five peer requests, 8 MiB per JSON response and 10,000 returned rows
  (with the same per-source candidate bound plus one trim sentinel), further narrowed by existing AQL max/limit
  settings. A selected source failure, partial notification, offline source or
  superseded authority aborts the whole response; there is no partial-success 200.
  Unsupported shape/source returns 400, current denial 403, timeout 408 and other
  source failures a sanitized 502. These exact failure/bound choices remain [I] for
  #216, alongside the key/precedence mapping. Responses are `Cache-Control: no-store`.

The [transitive search operations guide](../../operations/transitive-aql.md) records
real pinned CLI usage and qualification, including the download-flag discrepancy.


**Criteria.** `find`, `delete` and `update` take one criteria object, or several separated
by commas, which are one implicit `$and`, as in the documented
`items.find({"repo" : "my_local"},{"@artifactory.licenses" : {"$match" : "*LGPL*"}})`
([aql-search-criteria](https://docs.jfrog.com/artifactory/docs/aql-search-criteria.md),
"Compounding Criteria"). `$before` and `$last` take a number and a unit: `ms`, `mills` or
`millis`; `s` or `seconds`; `minutes` or `mi`; `d` or `days`; `w` or `weeks`; `mo` or
`months`; `y` or `years` (the same page's "Relative Time Operators"; `millis` and `mi` are
what Artifactory 6.20's `AqlRelativeDateComparatorEnum` also parses).

**Output.** The include, sort, offset and limit rules follow research 22 §1.2:
- naming an item field replaces the defaults, and property or statistic fields add to them;
- `property`, `property.*`, `@` and `@*` include every property of an item, and `@<key>`
  one key. Key includes also leave out the items that have none of the named keys (captured
  on JFrog 7.184.0); `@` and `@*` leave out nothing;
- a statistics include adds `stats` only when the item's record holds one of the included
  values, as 6.20 drops a row without data (`InflatableRow.clean`);
- naming fields of a related domain, or the properties or statistics of its rows, adds them
  too, nested, as **Related includes** below sets out;
- `sort`, `offset` and `limit` are accepted whatever the include, and apply to the items, as
  **Exploding includes** below sets out; a sort names only fields in the output;
- `distinct` defaults to true, and `.distinct(false)` turns it off;
- `?compact=true` minifies the response;
- a `stream: true` header selects the streamed timeout, and the response shape stays the
  same.

**Related includes.** An include may name the fields of a domain a relation path reaches,
from `items`, `builds` or `build.promotions`: `<path>.<field>`, or `<path>` or `<path>.*`
for every field of that domain, such as `artifact.module.build.name`,
`artifact.module.build.*` or `artifact`
([aql-query-output](https://docs.jfrog.com/artifactory/docs/aql-query-output.md);
[aql-query-execution](https://docs.jfrog.com/artifactory/docs/aql-query-execution.md):
"you may include any other accessible field from any domain").
- **The primary domain's defaults stay** when only related fields are named, as the
  documented `builds.find(...).include("module.artifact.item.name")` shows.
- **Nesting.** Each found row carries the related rows under `artifacts`, `dependencies`,
  `modules`, `builds`, `build.promotions` or `items`, one level per step of the path: an
  item's builds are `"artifacts":[{"modules":[{"builds":[{...}]}]}]`. A nested row
  renders its fields as Artifactory names them (`artifact.name`, `module.name`,
  `build.number`, `build.promotion.status`, and an item's plain `repo`, `path`, `name`),
  and leaves out empty ones and rows with nothing to show.
- **Which rows.** The include and the relation-path criteria share each path's row, as
  Artifactory's SQL joins each table once for both: a related row is listed when one
  combination of related rows that holds it also satisfies the criteria. So
  `items.find({"artifact.module.build.number":"2"}).include("artifact.module.build.*")`
  lists only build 2 under each item.
- **Telling rows apart.** Rows of one domain under one parent are distinct by the values of
  their included fields, so two runs named `app` fold into one `{"build.name":"app"}`, and
  a step whose fields are not included folds into one row that only carries the next. A
  whole-domain include tells rows apart by identity too, as Artifactory's then includes
  the row's id (6.20's `InflatableRow`).
- **Properties and statistics.** An include may name the properties of the items, modules
  and runs a path reaches, and the statistics of the items, as an items query names its own:
  `<path>.property`, `<path>.property.*`, `<path>.property.key`, `<path>.property.value`,
  `<path>.@`, `<path>.@*` or `<path>.@<key>`, and `<path>.stat`, `<path>.stat.*` or
  `<path>.stat.<field>`. For example `artifact.module.build.@os`,
  `artifact.module.property.*` and `artifact.item.stat`. A builds query names its runs' own
  properties the same way, `@os`, `@*` or `property.*`.
  - **Nesting.** Each nested row carries its properties as an array under `properties` for
    an item, `module.properties` for a module and `build.properties` for a run, with the
    names Artifactory's rows use: `{"key","value"}`, `{"module.property.key",
    "module.property.value"}` and `{"build.property.key","build.property.value"}`. An item's
    statistics are an array under `stats`, with the fields an items query's own carry. A run
    a builds query found carries `build.properties` in its own row. Key includes list those
    keys' properties only; any other form lists them all. The arrays nested in a row render
    after its fields, in the order of their keys.
  - **Filtering.** `<path>.@<key>`, and a builds query's `@<key>`, also requires the row the
    path reaches to have that key, as an items query's own `@<key>` filters the items. Of
    several, each must hold, where an items query's own need only one. The filter
    shares the path's row with the include and the criteria, so a found row without such a
    related row is left out, and only related rows with the key nest.
  - **Folded rows.** Rows folded into one nested row list each property, and each statistics
    record, once by its values. An include of the whole property or statistic domain
    (`property`, `property.*`, `stat`, `stat.*`) keeps each row's apart, as Artifactory's
    then selects each property's and record's id. `@` and `@*`, like `@<key>`, select no
    property id in 6.20 (`ParserToAqlAdapter.addIncludePropertyKeyFilter`), so the rows
    they nest fold by value. A statistics record with none of the included values is left
    out, as Artifactory drops related rows without data.
- **Permissions.** A caller who is not an administrator sees only the related runs, with
  their modules, files and promotions, that the build permission lets them read, and the
  related items they may read that their repository's patterns accept, as for the found
  rows. The properties and statistics of a row the caller does not see are not nested
  either.
- **Limits.** An include whose combinations of related rows pass 1,000,000 answers 400.

**Limits and permission filtering.**
- **Limit before filtering.** `.limit(N)` reads N rows before permission filtering, as
  Artifactory does, so a non-admin may receive fewer than N.
- **Scan factor.** The configuration key `search.aql.non_admin_scan_factor` sets the
  default factor, 1, for non-admin queries. An integer `scan-factor` request header
  greater than 1 overrides it for that request.
- **Result cap.** `search.aql.max_results` caps every query, by default at 500,000 results;
  0 removes the cap. When the cap trims results, `range.notification` carries the
  documented text: "AQL query reached the search hard limit, results are trimmed. Please
  address configurable limit."
- **Release bundle queries.** A release bundle's `items.find` query
  ([0023](0023-release-bundles-and-distribution.md)) runs through the same find path as
  this endpoint, as its author: the same parser, repositories, restrictions, scan factor,
  read and pattern filter, cap and timeout. Only the cap differs: a query selecting more
  rows than `search.aql.max_results` fails rather than being trimmed, because a bundle
  must hold exactly what its query selects **[I]**.
- **Restrictions on non-admins.**
  - A non-admin may query `items`, and must include `repo`, `path` and `name`.
  - A non-admin may also query `builds`, which must include `name`, `number` and `repo`, with
    a password or an ordinary token too, as captured on 7.184.0
    ([#2878](https://github.com/weaveplatform/artifactweave/issues/2878)); JFrog's reference
    asks for a token scoped `build:<pattern>:r`. The rows, their total and the runs an
    include nests are the runs the caller may read under the build permission on the run's
    document path ([0014](0014-build-info.md)). A token's `build:<pattern>:r` narrows them on
    that path, and reaches no artifact; a token scoped to artifacts alone reads no run.
    The result cap, sort, offset and limit apply before this filter, as for `items`, so a
    page can hold fewer runs than its limit while later pages hold more; a scan factor
    reads further.
  - `build.promotions` still asks for a token scoped `build:<pattern>:r` and answers 400
    without one **[I]**. With one, the query answers 200 with no rows, as 7.184.0 answers every caller
    but an administrator, a token that covers the promoted run included (captured). The
    promotions that a `builds` query includes come with each run the caller may read **[I]**.
  - Results honour each repository's include and exclude patterns.

**Errors.**

| Status | When |
|---|---|
| 400 | an empty query, a body over the size limit of 6,000 characters (`AQL query is too long; please reduce the query length to less than 6000 chars`, the number being the limit, as [aql-performance](https://docs.jfrog.com/artifactory/docs/aql-performance.md) shows it), or a syntax or validation error |
| 403 | an anonymous caller when anonymous access is on |
| 408 | the timeout cancels the query: `aql_timeout.query`, 900 seconds by default, or `aql_timeout.streamed`, 7,200 seconds, for a request with a `stream: true` header, as Artifactory's `artifactory.aql.query.timeout.seconds` and `artifactory.aql.streamed.query.timeout` do ([aql-performance](https://docs.jfrog.com/artifactory/docs/aql-performance.md), "What Are the Query Timeout Defaults?"). The deadline cancels the statement in the database. It bounds the reads, the search and the related rows of **Related includes**, and not an action's deletes or updates once they have started. The message is inferred |
| 429 | shared API admission rejects a request at its configured rate or concurrency limits ([API reliability](../api-reliability/README.md)) |

**Not delivered (owner: P28).** The Artifactory-specific AQL concurrency switch
is outside the shared admission contract. [7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed)
added "concurrency limits at both global and per-user levels", but the documented
switch, `artifactory.aql.queries.limit.enabled`, has defaulted to `false` since 7.84.16
([aql-performance](https://docs.jfrog.com/artifactory/docs/aql-performance.md),
"How Do I Configure AQL Rate Limiting?"), so a default 7.x instance may not throttle
at all ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).

**Actions.**
- **`items.delete(<criteria>).dryRun(...)`** and
  **`properties.update(<criteria>).keys(...).newValue(...).dryRun(...)`** answer in the
  `find` shape: the affected rows and a `range`. A dry run therefore lists what a real run
  would change. Rows carry the default item fields; `properties.update` rows add the keys
  it changes, with their new values.
- **A dry run by default.** An action without `.dryRun()` is a dry run. `.dryRun()` takes
  `"true"` or `"false"` in any case, or a JSON boolean; anything else answers 400.
- **Criteria.** `items.delete` takes `find`'s criteria, with the same implicit
  `type: file`. `properties.update` takes `item.<field>` criteria, through `$and` and
  `$or`, and adds no implicit type, because folders carry properties too. The properties
  domain's own `key` and `value` fields answer 400 as unsupported.
- **Suffixes.** `items.delete` takes only `.dryRun()`, and `properties.update` takes
  `.keys()`, `.newValue()` and `.dryRun()`, the first two required. `sort`, `offset` and
  `limit` answer 400, as JFrog documents for delete
  ([aql-syntax](https://docs.jfrog.com/artifactory/docs/aql-syntax.md), "Limitations").
  `include` answers 400 too, which JFrog does not document: Artifactory 6.20's grammar
  accepts `.include()` after both actions (`DomainElement.getChainByDomain`), and whether
  7.x does is to verify against a live Artifactory
  ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).
- **Limits.** The result cap and the scan factor apply as for `find`. A capped action
  changes only the rows it returns, with the cap's notification, and running it again
  reaches the rest.
- **Delete** needs read and delete permission on each item and goes through the trash can,
  as `DELETE` does ([0010](0010-retention-trash-and-gc.md)). A folder takes everything
  below it, as `DELETE` does, and an item it took is still listed.
- **Update** affects an item that has at least one of the keys. Each key it has gets the
  single new value, and keys it lacks are not added. It needs read and annotate permission
  on each item, and writes as set-properties does, in one transaction.
- **Unpermitted items** are skipped and left out of the response, as are items an action
  cannot reach: a virtual repository's own, and a remote repository's outside its cache.
  `items.delete` also passes over a repository's root, whose deletion would empty the
  repository rather than remove one row; `properties.update` may change a root's
  properties.
  For a non-admin, the repository's include and exclude patterns apply as for `find`.

**Dialect traps** are handled explicitly:
- **Pattern operators.** `$match` and `$nmatch` are case-sensitive.
  - SQLite uses `GLOB`, whose `*` and `?` are AQL's wildcards, with `[` escaped so it
    cannot open a character class.
  - PostgreSQL uses `LIKE` with an `ESCAPE` clause. The escape character, `%` and `_` are
    escaped, then `*` becomes `%` and `?` becomes `_`.
- **Property criteria.** Each `@key` criterion compiles to its own `EXISTS` over the
  property table, and `{"@*":v}` is an any-key `EXISTS`.
- **Exploding includes.** Joining properties into the item query would give one row per
  item and property, so they are not joined. The item query is sorted, offset and limited on
  its own, and the store then loads the properties and statistics of the items it returned.
  - **Each result row is one item,** with all of its properties and statistics inside it,
    whatever the include.
  - **`.sort()`** orders the items by the item fields it names.
  - **`.offset(N)`** skips the first N items in that order, and `range.start_pos` is N.
  - **`.limit(N)`** returns at most N items, each with all of its properties.
  - **Related rows** render inside their found row the same way, with their properties and
    statistics, so they never add rows for the window to count.
  - **Not Artifactory's rows.** Beside a property, statistic or related-domain include,
    Artifactory ignores the sort and counts its joined rows, so its limit can return fewer
    items than N ([DV-074](../../implementation/deviations.md#api-behaviour)).
- **Relative dates.** `$before` and `$last` are resolved at compile time.

**Fixtures.** The query shape the JFrog CLI generates is captured as fixtures from the CLI
and stays the first thing the parser must pass:
- `$or` of `$and` groups with `repo`, `path` and `name` matches;
- `type: any` and `path != .`;
- property objects;
- the fixed include list;
- the suffix order: include, sort, offset, transitive, limit.

**GET searches.** The GET search endpoints build AQL internally, run it through the item
store's search, and render their documented response shapes (research 22 §2), including
`X-Result-Detail`.
- **Callers.** Quick, property, checksum, bad checksum, GAVC, versions, latest version,
  dependency and build artifacts search allow anonymous callers, as JFrog's page for each
  says. Creation, dates, usage, pattern and latest version by properties search need a named
  user and answer an anonymous caller 401. Build artifacts search refuses only a caller that
  is not authenticated, as 7.161.26's `BuildArtifactsSearchResource.get` does, and the
  anonymous user is authenticated while anonymous access is on
  ([#2496](https://github.com/weaveplatform/artifactweave/issues/2496)). Results are what the caller may read,
  filtered as AQL's are, so a caller who may read nothing gets no results rather than a 403.
- **`repos`.** A remote's key and its `-cache` key both search the cache, and results
  report the cache key. Quick, creation, dates, usage and pattern search ignore a virtual
  key; property, checksum and bad checksum search its members. A key that names no
  repository finds nothing, except in creation search, which answers its documented 404
  for a key naming no repository the caller may see. Pattern search treats the key in its
  pattern the same way: one naming no local repository or remote cache finds no files.
- **What is searched.** Files only, except property search, which finds folders too. Quick
  search matches the name case-sensitively, as `$match` does. Bad checksum search compares
  the declared and computed checksums itself, because AQL cannot compare two fields; a
  checksum the client never declared counts as bad. Time windows include both ends.
  Pattern search's `*` and `?` stay within a segment, and `**` or a trailing `/` is a 400.
- **Limits.** `search.user_query_limit` (1,000) caps quick, property, checksum, usage,
  dates, creation and GAVC search for anonymous callers, and for every non-admin when
  `search.limit_anonymous_users_only` is false, as Artifactory's
  `artifactory.search.userQueryLimit` and `limitAnonymousUsersOnly` do. Bad checksum search
  stops at its documented 10,000, and `search.aql.max_results` caps every search, the files
  versions and latest version read included. Results past a limit are dropped silently,
  since these responses have no `range` to report it.

**Layout searches.** GAVC, versions and latest version read Maven coordinates from each
file's path through its repository's layout (`internal/artifacts/core/layout`), so Maven, Gradle,
Ivy, sbt and custom layouts follow one rule.
- **Which files.** Files only, descriptors such as POMs included, in repositories whose layout
  defines the organisation, module and base revision tokens. A layout that does not compile
  reads nothing.
- **Coordinates.** `g` matches the dotted organisation, `a` the module and `c` the
  classifier. A file's version is its base revision with its folder integration revision,
  or its file's when the folder has none: `1.0-SNAPSHOT` for every unique snapshot in that
  folder. Its file version prefers the file integration revision: `1.0-20260101.120000-1`.
  Parameters take `*` and `?` and match case-sensitively.
- **Narrowing.** The query takes the files under the start each layout renders for `g` and
  `a`, up to its first optional group or token without a value; the layout's match on each
  file decides. No layout pattern is translated to SQL.
- **GAVC** needs one of `g`, `a`, `v` and `c`.
  - Without `specific` it searches local repositories and caches and answers `uri` results,
    widened by `X-Result-Detail`.
  - With `specific=true`, `repos` may name virtual repositories, searched through their
    members. Each entry has `downloadUri` under the first permitted key in `repos` that reaches the file,
    else under the file's own key, with `ext`, `version` and a `classifier` only when there is
    one. `X-Result-Detail` is ignored.
  - Exact `g` and `a` with `specific=true` also discover upstream files through bounded
    listings. Explicit `remote=0` suppresses discovery; compatibility `remote=1` requires
    that specific shape, so no Storage URI is fabricated for uncached content [I].
    This explicit GAVC discovery does not require `listRemoteFolderItems` [I];
    unlike version-search documentation, the current GAVC page specifies no such flag.
- **Versions and latest version** both answer from one list, as Artifactory's handlers
  (`ArtifactVersionsSearchResource`, `ArtifactLatestVersionSearchResource`) both read its
  search add-on's `getArtifactVersions`. Both need `g` or `a`, and `repos` takes virtual keys.
  - **The list** is the module's versions, each once, newest first in Mercury order
    (`model.CompareMercury`), the order of Artifactory's `MavenVersionComparator`. It ranks
    `1.0-SNAPSHOT` < `1.0-alpha-1` < `1.0-rc1` < `1.0` < `1.0-sp1`; Maven's own
    `ComparableVersion`, which `model.CompareMaven` follows, puts SNAPSHOT above `rc`.
  - **`v` without `*` or `?`** is a module version, and the list holds only its integration
    versions, by file version: `v=1.0-SNAPSHOT` lists `1.0-20260101.120000-1` and its
    siblings, and a release such as `v=1.0` lists nothing. The add-on's documentation says `v`
    "relates to integration versions only", and JFrog's pages and examples agree.
  - **Otherwise** every version counts. Versions lists an integration version by module
    version, so a folder of unique snapshots is one `1.0-SNAPSHOT`; latest version lists it by
    file version. A `v` with wildcards is applied to the list afterwards, as the handlers'
    `PathMatcher` filter is.
  - An empty list is a 404, `Unable to find artifact versions`, from both.
- **Versions** answers the list, filtered by a wildcard `v`, with whether each entry is an
  integration version. A wildcard matching nothing answers an empty list.
- **Latest version** answers `text/plain`, the first entry of the list that fits:
  - without `v`, the first release, else 404 `Latest release version not found`;
  - with a wildcard `v`, the first entry of either kind it matches, else 404 `Latest
    integration version not found`, the handler's message even when it wanted a release;
  - with any other `v`, the first integration entry, else the same 404.
- **`remote=1`** merges authoritative upstream Maven metadata or bounded file listings
  with local/cached versions (#213), without downloading binaries. Non-Maven listings
  require `listRemoteFolderItems`; Maven metadata does not, per the current [D] version
  search documentation checked 2026-10-22. Explicit cache aliases never discover.
  Every virtual ancestor's blackout and include/exclude restrictions remain attached to each
  route; one complete permitted alternative is sufficient. The selected download
  key must admit the actual file. Captured virtual configuration and current
  member grants are fenced before delivery, including merged local/cache results.
  Current version-folder authority filters version-only metadata; actual snapshot and
  GAVC file paths require exact current Read authority. Availability failures obey
  `hardFail`; security/integrity/capability errors remain explicit.
  [Operational bounds and capture obligations](../../operations/upstream-search.md)
  specify the failure, visibility and layout rules. Any other remote value is 400.

**Latest version by properties.** `GET /api/versions/{repo}/{path}` answers the highest value
of the lowercase `version` property, in the versions searches' Mercury order, among the files
the caller may read in
`repo` under the folder `path`.
- `_any` stands for every local repository and cache, or every path. A remote key stands for
  its cache and a virtual key for its members.
- Every query parameter but `listFiles` is a property the files must also carry, read as
  property search reads them. A file's every `version` value counts.
- `artifacts` is empty unless `listFiles=1`, when it lists the files that carry the winning
  version, by download URL, as JFrog's examples show. `listFiles` other than 0 or 1 is a 400.
- No file carrying the property is a 404.

**Build searches.**
- **Dependency search** takes a SHA-1 of 40 hex characters in either case; anything else is a
  400. It answers one `uri` under `/api/build` per build number with a run the caller may
  read whose dependencies include that SHA-1, in the order the runs were published, with
  `?project=` for another project's build.
- **Build artifacts search** reads the default project's builds, and follows Artifactory's
  `BuildArtifactsSearchResource` (7.161.26).
  - The body is checked before the caller, with Artifactory's messages: a blank `buildName`
    is a 400 `Cannot search without build name.`; neither `buildNumber` nor `buildStatus` is
    a 400 `Cannot search without build number or build status.`; both is a 400 naming both.
    Blank means empty or white space only. Then a caller without credentials while anonymous
    access is off is a 401.
  - The run is the most recently started run of `buildNumber`, or of the build for `LATEST`;
    or, given `buildStatus` instead, the most recently started run whose latest promotion
    has exactly that status; among the runs the caller may read. When the caller may read
    none of the runs that qualify, it is the build-info API's refusal.
  - The files are found as a promotion finds them, as in Artifactory (research 22 §3.6).
    Without `repos`, and when every artifact names the repository it was deployed to and its
    path, the files are those at those paths. Otherwise they are the items in `repos` that
    carry the run's `build.name`, `build.number` and `build.timestamp`, or its name and
    number when none carries the timestamp; each, in item order, takes the artifact at its
    own path with its name, else the first artifact left with its checksum, and an artifact
    is taken once. In `repos` a remote key stands for its cache and a virtual key for its
    members; without `repos` every repository counts. A file the caller may not read is left
    out. 7.161.26 then matches the artifacts left by checksum alone, without the build
    properties (`BuildAqlService.matchRemainingArtifactsBySha1`), which artifactweave does
    not do. `mappings` keep the files
    whose whole path matches any `input`, an RE2 expression; an empty `input` is ignored and
    an invalid one is a 400. `GET /api/builds/buildArtifacts/...` still matches by checksum
    alone, since the JFrog CLI ranks its matches itself.
  - Finding no file, whether no run qualifies or its filters leave nothing, is a 404
    `Could not find any build artifacts for build '<name>'`, followed by ` number '<n>'` or,
    without a number, ` status '<s>'`.

## Rationale

A real parser is the only way to serve the CLI's queries and users' queries from one
code path and to test them against both dialects. Compiling to SQL keeps the item table as
the single source of truth and avoids a second index.

**Sort, offset and limit on the items, whatever the include,** gives the JFrog CLI what its
flags ask for: `--offset N` skips N files, and `--sort-by` orders files. Counting joined
item-property rows is a limitation JFrog documents, and its own client works around it by
leaving `property` out of the include for a sort or a limit and fetching properties in a
second query. Refusing the query, as artifactweave first did, broke `jf rt s --offset` and
`jf rt dl --offset` (#386), which keep `property` in the include. The rows differ from
Artifactory's, so this is a deviation
([DV-074](../../implementation/deviations.md#api-behaviour)).

**A fixed transitive member limit of five**, 7.x's default for
`artifactory.aql.transitive.remote.repos.limit`, needs no setting: artifactweave has no
system properties (DV-202), and no client or deployment source asks for another value.
It is a deviation ([DV-204](../../implementation/deviations.md#api-behaviour)) rather
than a later phase's setting (#1904).

**A root without a record made at search time**, rather than a record for every
repository, keeps the item store as it is: a root's record exists only to hold its
properties (#444), and every other reader of the store (listings, usage, replication)
already leaves roots out. Only AQL text gets the rows, because only `items.find` returns
roots in Artifactory; the GET searches keep finding files.

**Related includes nested from the rows the query found**, loaded through the store's own
lookups, keep the SQL each store compiles unchanged and give every store the same rows.
Filtering the nested runs and items by the caller's permissions keeps an include from
showing what the found rows' filter would hide; their properties and statistics belong to
them, so they are hidden with them. Related items are read through the store's own AQL
search, which loads their properties and statistics as it does for the found rows, so a
nested item and the same item found render alike: one without a statistics record has no
`stats`, and one with an empty record has zeros.

**Remote keys matching their caches** is what makes `jf rt dl <remote>/<path>` work once a
file is cached, which JFrog documents as the way to download from a remote (#68).

**Actions answering in the `find` shape**, with per-item permissions, keeps AQL consistent
with the operations it batches. A dry run shows exactly what would be touched, and an AQL
delete or update can do nothing that `DELETE` or set-properties would refuse. JFrog
documents neither choice (research 22 §4). Artifactory 6.20 answers in the `find` shape
too, and leaves out the rows whose action failed (`AqlJsonStreamer.actOnRow`, research 22
§1.5).

**A dry run by default** is what Artifactory 6.20 does: `AqlDeleteItemAction` and
`AqlUpdateItemPropertyAction` both start with `dryRun = true` (research 22 §1.5). JFrog's
7.x pages document no default, and of the two only a dry run leaves a mistyped or
forgotten suffix harmless. Read permission is required beside delete or annotate because
every row the response lists is one the caller then sees.

**Coordinates through the layout**, rather than parsing Maven paths, is what JFrog
describes: the search works for any layout with the tokens it needs. Narrowing by the
rendered start of a path keeps the dialects' only job to a `$match`, which the parity
fixtures already cover, and leaves the regular expressions of custom tokens to Go.

**Following Artifactory's code for versions, latest version and build artifacts** (#214,
#215): where JFrog's pages and the handlers in Artifactory's open-source edition disagree,
clients were written against the server, so the handlers win. The handlers name the
comparator, the 404 messages, which `v` takes which branch, and the build artifacts checks;
what the closed add-on does inside `getArtifactVersions` is read from its documentation
comment, JFrog's examples and a JFrog knowledge-base capture. That capture shows
`latestVersion?v=*SNAPSHOT*` answering 404 `Latest integration version not found` for unique
snapshots and `1.0-SNAPSHOT` for a non-unique one, which only file versions explain, and
`v=1.0-SNAPSHOT` answering `1.0-20220406.094243-3`.

**The folder version for GAVC and versions** groups a unique snapshot's files under the
`1.0-SNAPSHOT` a Maven user asks for. JFrog's versions example lists `1.0-SNAPSHOT` that way;
nothing shows the add-on listing unique snapshots one by one without `v`.

**Mercury order** is what `MavenVersionComparator` wraps
(`VersionComparators.getVersionComparator("mercury")`), the only version comparator in
Artifactory's open-source code, and the one `ArtifactVersionsResult` sorts with. JFrog's
versions example, which lists `1.0-SNAPSHOT` above `1.0`, contradicts it, as it does Maven.

**The default result cap** protects the server's memory from an unbounded query, and is the
value JFrog SaaS uses. Self-managed Artifactory has no default cap, so this is a deviation
([DV-030](../../implementation/deviations.md#api-behaviour)). Operators who want
Artifactory's behaviour set `search.aql.max_results: 0`.

**Alternatives considered:**
- *Pattern-matching the CLI's queries only:* fragile and useless to users.
- *Counting joined item-property rows beside a property include, as Artifactory does:* a
  page could end inside an item's properties, `--offset 1` would skip one property of the
  first file rather than the file, and a limit would return fewer files than it names.
- *Refusing sort, offset and limit beside a property or statistic include:* Artifactory
  accepts the query, and `jf rt s --offset` and `jf rt dl --offset` send it.
- *A separate search engine:* another process to run, against the single-binary goal.
- *Actions answering a count only:* a dry run could not show which items it would touch.
- *Actions for administrators only:* stricter than the per-item operations they batch, for
  no gain.
- *A real run when `.dryRun()` is left out:* one forgotten suffix would delete or rewrite
  everything the criteria match.
- *`properties.update` adding keys an item lacks:* the update would then reach every item
  the criteria match, which no JFrog example asks for. Artifactory 6.20 updates only a key
  the item already has (`PropertiesServiceImpl.editProperty`, research 22 §1.5).
- *No default result cap:* matches self-managed Artifactory, but leaves memory unbounded.
- *GAVC and versions only on Maven paths:* simpler, but wrong for Gradle, Ivy and custom
  layouts, which JFrog says the searches support.
- *Answering `remote=1` 501 until P9:* would refuse a request whose local answer is still
  correct for what is cached.
- *Maven's `ComparableVersion` order for the versions searches:* what Maven itself resolves
  with, but not what Artifactory answers when a snapshot and a pre-release of one base
  version coexist.
- *Build artifacts search answering 200 with no results:* what JFrog's page implies, but
  not what Artifactory's handler does.
- *Build artifacts search refusing the anonymous user:* what this decision first did,
  reading the handler's authentication check as a refusal of anonymous, but 7.161.26's
  handler accepts any authenticated caller, the anonymous user included.

## Artifactory 7.x check

The decision stands against 7.161.32
([research 22 section 6](../22-aql-searches-build-info.md#6-artifactory-7x-check)), except
where a line below says 7.x differs. Its limits, statuses and `scan-factor` come from the
7.x pages. The pattern rule for non-admins matches 7.146.7, which made AQL honour
repository include and exclude patterns "so AQL results align with ... other search
methods". The handlers this decision read from 6.20 (References) remain unconfirmed for
7.x.

`sort`, `offset` and `limit` beside a property or statistic include are accepted, as 7.x
accepts them. JFrog's page says they "will not work" there and shows an "Example where
sorting is ignored", not a refusal
([aql-query-output](https://docs.jfrog.com/artifactory/docs/aql-query-output.md)). The
JFrog CLI depends on it: jfrog-client-go keeps `property` in the include unless a spec has
a sort or a limit (`includePropertiesInAqlForSpec`), so `jf rt s --offset N` and
`jf rt dl --offset N` send `.offset(N)` beside it. What 7.x then returns differs, as
**Exploding includes** and [DV-074](../../implementation/deviations.md#api-behaviour)
record: the same page says a limit can return "fewer artifacts than N when one artifact has
several properties", and a 7.21.7 user report shows the sort ignored
([RTFACT-26346](https://jfrog.atlassian.net/browse/RTFACT-26346)). How 7.x counts an
offset there is inferred ([research 22 §1.2](../22-aql-searches-build-info.md#12-output-sorting-and-limits);
[#216](https://github.com/weaveplatform/artifactweave/issues/216)).

The audit against KB, Jira and client sources on 2026-10-18
([#378](https://github.com/weaveplatform/artifactweave/issues/378)) found where the code
differed; [#410](https://github.com/weaveplatform/artifactweave/issues/410),
[#411](https://github.com/weaveplatform/artifactweave/issues/411),
[#445](https://github.com/weaveplatform/artifactweave/issues/445),
[#494](https://github.com/weaveplatform/artifactweave/issues/494) and
[#506](https://github.com/weaveplatform/artifactweave/issues/506) brought it in line, and
this record states each rule:
- the size limit's message names the limit (**Errors**,
  [aql-performance](https://docs.jfrog.com/artifactory/docs/aql-performance.md));
- the query timeout and its 408 (**Errors**, the same page's "What Are the Query Timeout
  Defaults?");
- the long relative-time units and several criteria objects (**Criteria**,
  [aql-search-criteria](https://docs.jfrog.com/artifactory/docs/aql-search-criteria.md));
- includes of related domains, nested (**Related includes**,
  [aql-query-output](https://docs.jfrog.com/artifactory/docs/aql-query-output.md)), and of
  their rows' properties and statistics: the property arrays are named for the
  `build.properties` and `module.properties` domains
  [aql-syntax](https://docs.jfrog.com/artifactory/docs/aql-syntax.md) lists ("Update Action"),
  and their keys are Artifactory 6.20's (`AqlRestResult.Row`);
- `@` and `@*` including every property, of an item and of a related row (**Output**,
  **Related includes**): `@` is the form the "Sorting in AQL" example of
  [aql-query-output](https://docs.jfrog.com/artifactory/docs/aql-query-output.md) uses for an
  item's properties, and 6.20 reads `@*` as `property.*`
  (`AqlIncludeServiceTest.includePropertiesWithAtAndAsterisk`);
- no `stats` row for an item whose record holds none of the included values (**Output**),
  as 6.20's `InflatableRow.clean` drops a row without data;
- `item.infos` answering the unsupported-domain 400 (**Domains**,
  [aql-entities-fields-reference](https://docs.jfrog.com/artifactory/docs/aql-entities-fields-reference.md));
- every repository's root as an item row (**Domains**). No 7.x page shows a root row; the
  JFrog CLI's code skipping one is the evidence that 7.x returns it.

No release after 7.161.32 self-managed or 7.174.0 SaaS, checked on 2026-10-19, changes these
rules.

Inferred, to verify against a live Artifactory
([#216](https://github.com/weaveplatform/artifactweave/issues/216)):
- the 408's message, which no page gives;
- a root row's times, which Artifactory takes from the root node's record and a root
  without a record here leaves out, and whether a non-admin's root row follows the
  repository's include and exclude patterns as a folder does;
- that `jf rt s <repo>/ --include-dirs` lists the root as `<repo>/` against 7.x, as it does
  here, read from jfrog-client-go's code;
- how 7.x tells nested rows of one domain apart and orders them, read from 6.20's
  `InflatableRow` and `AqlJsonStreamer`, which fold rows by the values of the included
  fields and order them as the database returns them;
- whether 7.x nests related runs and items a non-admin may not read, and their properties
  and statistics;
- that 7.x nests a related row's properties and statistics, and a builds row's own
  properties, under the keys and with the field names of 6.20's `AqlRestResult.Row`;
- that a related row's `@<key>` include filters the found rows, as 6.20's
  `ParserToAqlAdapter` filters them, and that several `@<key>` includes of related rows or of
  a run's own properties must all hold, where 6.20 keeps a row that meets any of them (its
  `AqlIncludeServiceTest.multipleResultFilter`), as an items query's own do here and on
  JFrog 7.184.0;
- how folded rows list their properties and statistics: once by value, or once per row for
  a whole-domain include, read from 6.20's `InflatableRow` and the ids its
  `AqlPhysicalFieldEnum` selects;
- that `<path>.property.key` and `<path>.property.value` list keys and values, as an items
  query's own `property.key` does here, where 6.20 selects only the part named;
- that 7.x reads `@` as every key, which only the "Sorting in AQL" example shows, and `@*`
  as 6.20 does, and folds the related rows they nest by value, as 6.20 selects no property
  id for them;
- that 7.x leaves out an item's `stats` row when its record holds none of the included
  values, as 6.20's `InflatableRow.clean` does.

One difference from JFrog's page is kept on purpose, because **Build searches** follows
Artifactory's `BuildArtifactsSearchResource`, which 7.161.26's source confirms (DV-072): the
build artifacts search's schema requires `buildNumber` and makes `buildStatus` an optional
filter beside it, and its example sends `"buildNumber": "LATEST"` with `"buildStatus":
"Released"`, where artifactweave answers 400 to both, as the handler does
([searchbuildartifacts](https://docs.jfrog.com/artifactory/reference/searchbuildartifacts.md)).
The same page says the search "Requires a privileged user (can be anonymous)", which the
7.161.26 handler bears out, so artifactweave now accepts the anonymous user
([#2496](https://github.com/weaveplatform/artifactweave/issues/2496)).

## Constraints

- The `builds` domain depends on build-info ([0014](0014-build-info.md)).
- Sorting on secondary-domain fields is not supported, as in Artifactory.
- `item.infos` is not served (**Domains**).
- No JFrog page shows how `$ne`, `$match` and `$nmatch` treat a remote or virtual key.
  They are defined above as the complements of `$eq` and `$match` over the expanded
  locations, which is to verify against a live Artifactory.
- Upstream discovery across unequal canonical and remote layouts uses the P9
  [#672 mapped permission contract](../../operations/mapped-remote-discovery.md).
  Canonical query scopes and exact disclosed file grants are separated from upstream
  cursors. Lossless paired mappings work; ambiguous actual paths fail explicitly.
  A query without a representable canonical module folder requires actual root Read;
  filename-only version identity requires permitted actual-file evidence [I].
  GAVC `remote=1` requires `specific=true` and exact coordinates [I]. Explicit
  GAVC ignores the UI listing flag [I], and virtual route filtering/current
  membership failure semantics require capture [I]. Existing
  `downloadUri` is preserved despite current page prose saying `downloadUrl`; these
  decisions remain RC-8/#216 live capture obligations.
- The handlers read are Artifactory 6.20's (`github.com/knottnhupfer/artifactory-oss`,
  `b99e5649bcad`), and how the closed add-on narrows by `v`, and whether it lists unique
  snapshots by module version without `v`, is inferred. Both are to verify against a live
  Artifactory (#216).

## Verification

- Parser tests over the documented syntax, including error cases.
- Compiler fixtures run in memory and on SQLite and PostgreSQL, with identical ordered
  output.
- CLI-generated queries captured as fixtures and replayed, including `download_remote` for
  a remote's cache, and shared cases for remote, cache, nested and cyclic virtual keys
  under every operator.
- Shared build fixtures (`internal/artifacts/core/aql/aqltest`) for every relation path
  in both directions, the CLI's `--build` query shapes, and the `builds` and
  `build.promotions` domains, with identical ordered rows from the reference evaluator,
  the in-memory store, SQLite and PostgreSQL.
- Shared root cases (`aqltest` `rootCases`: `{"path":"."}`, a recorded root, a remote's
  cache, a virtual key, sorts, the window and the cap) with identical ordered rows on the
  reference evaluator and every store, and an acceptance scenario (`aql_roots.feature`) in
  which `jf rt s` finds the files, `jf rt s --include-dirs` lists the root, and `jf rt dl`
  and `jf rt del` pass it over.
- Shared cases for `@` and `@*`, of an item (`aqltest.Cases`) and of related rows and runs
  (`aqltest.RelatedCases`), on the reference evaluator and every store, beside a sort and
  beside an `@<key>` include, and `internal/artifacts/core/aql` and server tests that an
  item's statistics record without the included values renders no `stats`
  ([#506](https://github.com/weaveplatform/artifactweave/issues/506)).
- Shared related-include cases (`aqltest.RelatedCases`) whose nested rows, loaded from each
  store through `aql.AQLSource`, render as the reference corpus's, the properties and
  statistics of related rows and a run's own properties included;
  `internal/artifacts/core/aql` tests pin the nesting, the criteria it shares, the
  folding, the key filter, visibility and the budget, and server tests the properties
  and statistics a non-admin and a build-scoped token see.
- Parser and evaluator tests for the `releases` and `release_artifacts` domains over a
  fake reader (fields, criteria, relation paths, includes, sorts and windows), server
  tests for the administrator gate, the 400s and the cap, storetest-backed tests of
  `releases.BundlesOf` on SQLite and PostgreSQL, an `internal/app` test that queries a
  version created and signed through the version service, and an acceptance scenario
  that queries a version `jf ds rbc --sign` created; `internal/artifacts/core/aql`
  tests of `BindReleases` (each comparison's answers, the null row, build paths beside,
  the Or tree and both dialects' compilation) and server, `internal/app` and acceptance
  cases of an items query that reaches them; for build paths (#2142), `BindReleases`
  tests that the bound query finds what the reference evaluator finds with the release
  rows joined, over items, builds and build.promotions queries with two anchors, the
  binding count and the earlier errors, shared `aqltest` cases of bound queries on every
  store, and server, `internal/app` and acceptance cases.
- Parser tests for the criteria list, the relative-time units and `item.infos`; server
  tests for the 408 on either timeout, the length message and the nested rows a
  non-admin sees.
- An acceptance round trip: `jf rt s --build` and `jf rt dl --build` find the files a
  published build produced, and nothing else.
- An acceptance round trip: `jf rt dl remote/*.jar` downloads a file seeded into the
  remote's cache.
- An acceptance round trip: `jf rt s --offset 1` and `jf rt dl --offset 1` skip the first
  file, which has two properties, and return the rest; shared cases run sort, offset and
  limit beside property, key and statistic includes on every backend.
- Dry-run and real-run tests for both actions, including skipped items, and shared
  fixtures for their criteria run in memory and on SQLite and PostgreSQL.
- GET search endpoint response-shape tests, against Maven, Ivy and broken layouts and
  published builds, with shared fixtures for the layout prefix and the version property
  query shapes run in memory and on SQLite and PostgreSQL.
- Table tests of Mercury order against Mercury's `ComparableVersion` rules, and search tests
  where a release candidate and a snapshot of one base version coexist; a test for each 404
  message and each build artifacts check.

## References

- [22-aql-searches-build-info](../22-aql-searches-build-info.md)
- [02-artifactory-core-api-inventory](../02-artifactory-core-api-inventory.md), Searches and AQL
- [09-jfrog-cli-compatibility](../09-jfrog-cli-compatibility.md), AQL row
- <https://docs.jfrog.com/artifactory/docs/artifactory-query-language>
