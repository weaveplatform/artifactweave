# Non-REST contracts: OneModel GraphQL, the JFrog MCP Server and user plugins

Read from JFrog's documentation and one public JFrog repository on 2026-12-19. The spec
oracle ([01](01-jfrog-api-landscape.md#parity-oracle)) reads OpenAPI blocks only, so it
cannot see a GraphQL field, an MCP tool or a Groovy closure. This report says where those
three contracts are published, and [`api/nonrest-contracts.json`](../../api/nonrest-contracts.json)
lists them by name. The file is the record: this report holds no list and no total, so it
cannot drift from it.

| Marker | Evidence |
|---|---|
| **[S]** | Seen in the cited public JFrog repository, at the cited commit. |
| **[D]** | Documented on the cited JFrog page. |
| **[I]** | Inferred or unresolved; logged on [#216](https://github.com/weaveplatform/artifactweave/issues/216). |

Only names are taken from a page: namespaces, fields, types, tool names, parameter names,
closure names. No description, summary or example text is committed
([decision 0001](decisions/0001-mirror-the-jfrog-api-surface.md),
[licence caveat](01-jfrog-api-landscape.md#licence-caveat)).

## 1. Where each contract is published

### OneModel GraphQL

**[D]** One endpoint serves every service: `POST /onemodel/api/v1/graphql`. The schema is
served at `GET /onemodel/api/v1/supergraph/schema`, and introspection is on by default.
Both are REST operations of the `integrations-jfrog-platform-onemodel-api` family in
`api/oracle-inventory.json`; what travels through them is not. Source:
[JFrog OneModel GraphQL][onemodel], [Use OneModel GraphQL][use].

**[D]** The overview links one page per service. Each row of the table is a
`graphql-service` entry, and the page is the `source` of its fields and types.

| Service (`name`) | Page | Namespace on the root query |
|---|---|---|
| `apptrust` | [AppTrust GraphQL][gql-apptrust] | `applications` |
| `catalog` | [Catalog GraphQL][gql-catalog] | `publicPackages`, `publicSecurityInfo`, `publicLegalInfo`, `customCatalogLabel`, `customLegalInfo` |
| `evidence` | [Evidence GraphQL][gql-evidence] | `evidence` |
| `release-lifecycle-management` | [Release Lifecycle Management GraphQL][gql-rlm] | `releaseBundleVersion` |
| `stored-packages` | [Stored Packages GraphQL][gql-stored] | `storedPackages` |
| `platform-federation` | [Platform Federation GraphQL][gql-grid] | `grid` |

**[D]** The Catalog page's prose lists a namespace `customCatalogLabels`. Its own mutation
example writes `customCatalogLabel`, and the page documents no field under the plural.
**[S]** JFrog's Terraform provider queries `customCatalogLabel` too
(`jfrog/terraform-provider-xray`, `pkg/xray/resource/resource_catalog_labels_test.go`).
The file records the singular, the form a client sends.

**[S]** The Catalog page names the namespace `publicLegalInfo` and documents no field
under it. JFrog's public skills repository names one, `searchLicenses`
([`catalog-entities.md`][skills], commit `73060b7ccffc`). That entry alone has evidence
`S`; the same file names further Catalog query roots that no documentation page lists,
and they are not entries.

### JFrog MCP Server

**[D]** The server is a separate service, not part of Artifactory. On SaaS JFrog hosts
it ([JFrog MCP Server for SaaS][mcp-saas]). On a self-managed platform it is installed
beside the JPD and clients connect to `<platform URL>/mcp`
([MCP Server Installation][mcp-self]). The self-managed server has two release lines:
General Availability 1.0.x, which JFrog recommends for a new install, and Beta
0.442.x / 0.606.x. Each line has a tools reference of its own.

**[D]** The file lists two of those references, and `releases` on each MCP entry names
the ones that list it:

| `releases` value | Page | Server |
|---|---|---|
| `1.0` | [MCP Server Tools (1.0.x)][mcp-tools-v1] | self-managed General Availability, the form artifactweave mirrors ([10](10-scope-and-tiers.md#artifactory-7x-check)) |
| `saas` | [JFrog MCP Server Tools][mcp-tools] | the server JFrog hosts; the page states no server version, so `checked` in the file is its only version marker |

Both pages group tools into toolsets. Each toolset heading is an `mcp-toolset` entry and
each tool heading an `mcp-tool` entry whose `members` are its parameter names. A tool
both pages list is one entry with both values; a tool one page lists has that value
alone. The pages differ in four ways, and the file follows the 1.0.x page wherever it
lists the tool:

- **Tools.** Each page lists tools the other does not. Three toolsets are on the 1.0.x
  page only: `Artifactory: Troubleshooting`, `Evaluations` and `Unified Policy`. Every
  tool only the SaaS page lists is a Beta tool there.
- **Toolset headings.** Three toolsets hold the same tools under different headings.
  The entry has the 1.0.x heading, and a tool only the SaaS page lists sits in the
  1.0.x-named toolset: `Events` (SaaS: `Event`), `Grid` (SaaS:
  `Platform Federation (Grid)`) and `JFrog AppTrust` (SaaS: `AppTrust`). The SaaS
  headings are not entries.
- **Parameters.** Tool names are the same on both pages for every tool both list. Two
  of those tools differ in parameters: `artifactory_repositories_list` has `offset` and
  `limit` on the 1.0.x page only, and `jfs_curation_query_cvs_audit_events` lists the
  same names in another order. `members` holds the 1.0.x list.
- **Beta.** `beta` is set where the page that is the entry's `source` marks the tool
  Beta. The two pages agree on every tool both list. On 1.0.x a Beta tool is hidden
  from clients unless the integration is registered with `beta_tools_approved`. The
  SaaS page announces that the names of some Beta tools will change.

`source` is the 1.0.x page for every entry that page lists and the SaaS page for the
rest. A toolset's `releases` are those of its tools taken together.

**[D]** The Beta lines 0.442.x and 0.606.x are not in the file. They need JFrog's Online
Beta Agreement to install, JFrog points new installs at 1.0.x, and a release line that
1.0.x supersedes is not the latest 7.x form.

### User plugins

**[D]** [Write Plugins][plugins] lists the variables bound for every plugin (each a
`plugin-variable` entry, with its Java type as the one member) and the table of execution
points. [Plugin Template Source][template] shows the closures and the parameters each
point receives. A `plugin-point` entry has the closure as its `group` and the point as
its `name`; `members` are the parameters the template shows. Both pages say Workers is
the newer, recommended way to extend the platform.

**[D]** The closures `jobs`, `executions`, `realms`, `promotions` and `staging` have
points the plugin author names. The table gives no fixed name for them, so each has one
entry under the placeholder the template itself uses, with the named arguments and
closure parameters of every example of it. `realms` also has the fixed blocks nested in
a realm, `authenticate` and `userExists`.

**[D]** The REST operations that execute, list, reload and download plugins and run
plugin-defined build staging and promotion are not entries here. They are operations of
the `integrations-jfrog-artifactory-plugins-api` family in `api/oracle-inventory.json`.

## 2. How the file was built, and how to rebuild it

1. Save each page as Markdown (append `.md` to its URL). Nothing fetched is committed.
2. GraphQL: for each service page, take every root field written in an entry-point list,
   a query signature or an example query or mutation, as `<namespace>.<field>`, with
   `query` or `mutation` as its member. A field shown only inside an example is still
   **[D]**: the example is JFrog's documentation of it. Take every entity type the page
   names in its entity or type sections and as the type condition of an inline fragment.
3. MCP, for each of the two tools pages: take every second-level heading after
   "Available Toolsets" that has a tool under it as a toolset, every third-level heading
   in backticks as a tool, and every backticked name that starts a line of its parameter
   list as a member. Join the two lists by tool name, never by position or count: set
   `releases`, and take the toolset heading, `members`, `beta` and `source` from the
   1.0.x page where it lists the tool.
4. Plugins: take the first cell of each row of "Globally Bound Variables", each code
   block name of "Plugin Execution Points", and each closure and point of the template.
   A point the table names and the template omits has no members; a point only the
   template shows cites the template.
5. Sort by `id` and run `GOWORK=off go test ./api/ -run '^TestUnitNonRESTContracts$'`.
6. The test holds the tool headings of each page as a dated list and compares the file
   with them, so update `mcpToolsV1` and `mcpToolsSaaS` in `api/nonrest_test.go`, and
   their date, from the same read. The headings of a page are:
   `curl -fsS <page URL>.md | grep -E '^[[:space:]]*### `'`.

There is no generator in the repository. The test and these steps keep the file
checkable; a rebuild is a re-read of the pages.

## 3. What each kind means

| `kind` | `group` | `name` | `members` |
|---|---|---|---|
| `graphql-service` | its own name | the service | none |
| `graphql-field` | the service | `<namespace>.<field>` on the root query or mutation | `query` or `mutation` |
| `graphql-type` | the service | an entity type the service's page names | none |
| `mcp-toolset` | its own name | the toolset heading on the 1.0.x page | none |
| `mcp-tool` | its toolset | the tool | its parameter names |
| `plugin-point` | the closure | the execution point | the parameters it receives |
| `plugin-variable` | `global` | the bound variable | its Java type |

The two MCP kinds also carry `releases`: `1.0`, `saas` or both, in that order. No other
kind has it.

An `id` is `<kind>/<slug(group)>/<slug(name)>`, where the slug is the value in lower case
with each run of characters outside `[a-z0-9._]` replaced by one `-`.

**[D]** Conventions shared by every OneModel service are described here once and are not
entries ([Common Patterns and Conventions][onemodel]): search fields take `where` and
`orderBy` filter objects where the field supports them; lists are Relay-style connections
(`edges`, `node`, `pageInfo`, `totalCount`) paged with `first` and `after`, or `last` and
`before`; a response is always HTTP 200
with failures in `errors`, each with an extension code (`NOT_FOUND`, `ACCESS_DENIED`,
`INVALID_INPUT`); `@experimental` and `@deprecated` mark fields that may change. So the
connection, edge, filter-input and ordering types a page mentions, and the shared
scalars, are left out of the file. Filter fields inside a `where` object, such as the
`nameContainsFold` of a Catalog example, are arguments, not entries; **[I]** the pages do
not define the `Fold` suffix.

`graphql-field`, `mcp-tool` and `plugin-point` are the kinds the capability inventory maps
one gap to ([INV-11](https://github.com/weaveplatform/artifactweave/issues/2554)). The
other four are context for that mapping.

## 4. What artifactweave does today

| Contract | Current behaviour | Where it shows |
|---|---|---|
| OneModel GraphQL | No route: `/onemodel/*` answers 404. The REST operations of the family are `missing` entries of `api/parity-baseline.json` | [10](10-scope-and-tiers.md), row "Catalog and OneModel GraphQL"; `internal/gateway/onemodel` and `internal/security/adapters/graphql` are placeholder packages |
| JFrog MCP Server | Absent: no MCP endpoint and no tool | no route under `/mcp` in `internal/app/router.go` |
| User plugins | No plugin host. The plugin REST operations are `missing` entries of the baseline | `api/parity-baseline.json`, keys under `/artifactory/api/plugins` |
| Workers | Served (P17). JFrog's recommended replacement for user plugins, and the candidate analogue of the execution points | [`docs/operations/workers.md`](../operations/workers.md), `internal/workers/action_producers.json` |

This report does not map an execution point to a Workers action, or an MCP tool to the
REST operation it calls. Each GraphQL field, MCP tool, execution point and bound variable has
one row in [`consumers.json`](../implementation/capability-inventory/consumers.json), which
holds those mappings. A recommended replacement does not erase the original
([decision 0042](decisions/0042-capability-scope-and-supersession.md)).

## 5. Limits

- **[I]** The full supergraph schema is served only by a live instance. The file holds
  the fields and types the pages name. Field arguments, return types, input types, enums
  and every field or type a page does not name are unobserved.
- **[I]** The Catalog page says its list of namespaces is not complete, and documents no
  query under `customCatalogLabel` or `customLegalInfo`, only mutations. Which queries
  those namespaces hold is unobserved.
- **[D]** The file lists the tools of the self-managed 1.0.x reference and of the SaaS
  page, as each page named them on the day in `checked`. It does not list the Beta
  lines 0.442.x and 0.606.x. **[I]** What a live self-managed server answers to
  `tools/list`, with and without `beta_tools_approved`, and the input schemas beyond the
  parameter names, are unobserved.
- **[D]** Beta tool names are announced to change, so a `beta` entry is the name on the
  day in `checked`.
- **[D]** The plugin pages document the Groovy API by name. The types of the Artifactory
  Public API behind the bound variables are published as a jar, not as pages, and are not
  listed.

## 6. Owners

| Contract | Phase | Plan |
|---|---|---|
| OneModel gateway, and the `catalog`, `stored-packages` and `platform-federation` subgraphs | P26 | [plan](../implementation/plan.md) § P26, task 4 |
| `evidence` subgraph | P23, with the P26 gateway | plan § P23 |
| `release-lifecycle-management` subgraph | P24, with the P26 gateway | plan § P24 |
| `apptrust` subgraph | P25, with the P26 gateway | plan § P25 |
| JFrog MCP Server toolsets and tools | P40 | plan § P40; a tool's underlying product keeps its own phase through INV-11's mapping |
| User-plugin execution points and bound variables | P40 | plan § P40, task 4 |

Each entry's `phases` field carries these values. Gap IDs, current behaviour per entry and
acceptance tests are the capability inventory's
([INV-11](https://github.com/weaveplatform/artifactweave/issues/2554)).

[onemodel]: https://docs.jfrog.com/integrations/docs/jfrog-one-model-graphql
[use]: https://docs.jfrog.com/integrations/docs/use-onemodel-graphql
[gql-apptrust]: https://docs.jfrog.com/integrations/docs/apptrust-onemodel-graphql
[gql-catalog]: https://docs.jfrog.com/integrations/docs/catalog-onemodel-graphql
[gql-evidence]: https://docs.jfrog.com/integrations/docs/evidence-onemodel-graphql
[gql-rlm]: https://docs.jfrog.com/integrations/docs/release-lifecycle-management-graphql
[gql-stored]: https://docs.jfrog.com/integrations/docs/stored-packages-onemodel-graphql
[gql-grid]: https://docs.jfrog.com/integrations/docs/platform-federation-onemodel-graphql
[skills]: https://github.com/jfrog/jfrog-skills/blob/73060b7ccffc/skills/jfrog/references/catalog-entities.md
[mcp-tools]: https://docs.jfrog.com/integrations/docs/jfrog-mcp-server-tools
[mcp-tools-v1]: https://docs.jfrog.com/installation/docs/mcp-server-tools-version-1-0
[mcp-saas]: https://docs.jfrog.com/integrations/docs/jfrog-mcp-server
[mcp-self]: https://docs.jfrog.com/installation/docs/mcp
[plugins]: https://docs.jfrog.com/integrations/docs/write-plugins
[template]: https://docs.jfrog.com/integrations/docs/plugin-template-source
