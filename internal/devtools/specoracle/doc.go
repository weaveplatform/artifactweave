// Package specoracle keeps a local, gitignored cache of the OpenAPI blocks
// JFrog embeds on each docs.jfrog.com endpoint page and compares them with the
// specs this project authors under api/. JFrog's definitions are proprietary,
// so the cache is a test oracle only: it is fetched on demand, never committed,
// and the committed artefact is the parity baseline, which lists only paths,
// field names and status codes (decision record 0001).
//
// # Role
//
// devtools layer: the library behind tools/specoracle, whose subcommands the
// Makefile's oracle targets run, and behind TestAccSpecParity in api/; never
// linked into the server binary. It imports only the standard library and
// gopkg.in/yaml.v3.
//
// # Inputs
//
//   - Fetch: the llms.txt index of each API family and the endpoint pages it
//     lists, over HTTP. By default 4 pages at a time, each after a 200 ms
//     pause, with up to 3 attempts on 429, 5xx and transport errors and a
//     backoff that doubles from that pause, under a user agent that names
//     this project. When a family's index fails, the parent llms.txt one
//     directory up, in the section that lists the most pages an earlier
//     fetch found for the family (FetchOptions.Known, which tools/specoracle
//     reads from api/oracle-inventory.json). The four evidenced administration
//     aliases follow current pages to their endorsed full definitions (#1988);
//     historical page URLs are discovery anchors, not perpetual membership.
//   - Fetch, when FetchOptions.SiteIndex is set: the llms.txt of the whole
//     docs site, read once after the families, for the family indexes it
//     lists (ListedFamilies).
//   - The cache directory, .specoracle by convention: one
//     <family>/<page>.json file per block, and manifest.json (Load,
//     BuildInventory, Scaffold).
//   - Our bundled specs, api/*.openapi.yaml (LoadOurs), and the accepted
//     gaps, api/parity-baseline.json (ReadBaseline).
//   - The source catalogue, api/oracle-sources.json (ReadSources): every
//     family fetched or left out, with its status, and every path prefix
//     the fetched operations use.
//
// # Outputs
//
//   - The cache and its Manifest: each page's file, status and checksum, or
//     why it was skipped or failed, and each family's record: which index
//     its pages came from, or why none did (CheckFamilies). Listed holds
//     the family indexes the site index listed, or ListedError why it could
//     not be read (CheckListed).
//   - A Report: the operations JFrog documents that we do not define,
//     divergent operations with their findings, matched operations and our
//     extras, with a per-family Summary and a String that diffs cleanly.
//   - api/parity-baseline.json (WriteBaseline), and the Diff of a report
//     against it: regressions and improvements.
//   - The Inventory of every named schema, field, enum, parameter and
//     operation in the cache, as api/oracle-inventory.json and the Markdown
//     of research 14.
//   - Scaffold: a draft OpenAPI 3.1.0 fragment for one family, every
//     description the TODO(author) Placeholder, and every operation's
//     x-idempotency, x-cost and x-pagination too (decision 0043).
//
// # Invariants
//
//   - The cache is never committed, because JFrog's definitions are
//     proprietary. What is committed from it, the baseline, the inventory
//     and scaffolded fragments, holds facts such as paths, field names,
//     types, enums and status codes, never JFrog's prose.
//   - The comparison covers only what a client observes on the wire, never
//     descriptions, and both sides pass through one normaliser, so a second
//     parser cannot skew it.
//   - An operation, parameter or response marked
//     x-artifactweave-extension: true is left out on both sides: an
//     optional extension JFrog's clients never send or can ignore (#1395),
//     such as the shared 429 and 503 every admitted operation declares, so
//     declaring one never moves the baseline. A whole document whose info
//     is so marked, the peer API's (decision 0021), is ours alone: LoadOurs
//     leaves out all of it, so it is neither extra nor a family.
//   - Fetch records a page that fails or has no block in the manifest.
//     Manifest-backed reads reject any damaged declared block and ignore
//     orphan files. Standalone legacy fixtures without a manifest retain
//     parse failures in the oracle's Errors.
//   - A whole family is never dropped without a failure: CheckFamilies names
//     every family the cache holds no block of, with its index URL, and the
//     parity test, the baseline and the inventory refuse such a cache
//     (#1308).
//   - An operation's key starts with the path of its block's
//     servers[0].url. The one exception is familyBases: a family whose
//     blocks declare an address that is not the service's is keyed under
//     the documented one, only while the block declares that exact wrong
//     URL. Runtime Security is the one entry (/runtime/api/v1 for
//     http://localhost:9999/v1); without it those keys would begin /v1/.
//   - ReadSources refuses a catalogue with an unknown field, a list out of
//     order, a repeat, or a malformed status, date, phase, slug or project,
//     and names the row. What needs the index list, the inventory or
//     api/src is checked by tools/specoracle, which this library must not
//     import.
//   - A family JFrog lists is never absent from the catalogue without a
//     failure: CheckListed returns one UncataloguedError for each family
//     index the site index listed that has no catalogue row, and an error
//     wrapping ErrSiteIndex when the manifest cannot show what the site
//     lists. It checks one direction: the catalogue keeps retired indexes
//     the site no longer lists. A failed site index does not fail Fetch.
//   - A withdrawn family never returns without a failure: its row does not
//     answer for its index in CheckListed, and CheckWithdrawn returns an
//     error for each of its operations the crawl holds in any family.
//   - A missing baseline file reads as an empty baseline, so a repository
//     that forgot to commit it fails on every gap instead of passing.
//   - TestAccSpecParity treats a cache without manifest.json as no cache and
//     skips.
//
// # References
//
//   - Decision 0001:
//     docs/research/decisions/0001-mirror-the-jfrog-api-surface.md.
//   - Research 01: docs/research/01-jfrog-api-landscape.md#parity-oracle;
//     research 14: docs/research/14-data-model-inventory.md.
//   - Plan: docs/implementation/plan.md#p0-foundations, task 10, and
//     #p1-data-model-and-api-schemas, tasks 1 and 3.
//   - docs/testing/ci.md: the parity job, which restores or fetches the
//     cache.
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the devtools tree) and "Package mapping" (the
//     mapping row).
//   - https://github.com/weaveplatform/artifactweave/issues/990
//
// # Status
//
// Implemented P0 (fetch, comparison and baseline) and P1 (inventory and
// scaffold). Moved here in P9d. P20 added the source catalogue and the
// Runtime Security base-path correction (#2533), then the site-index record
// and CheckListed (#2542). The scaffold writes OpenAPI 3.1.0 fragments since
// the spec migration (#2543). The withdrawn status and CheckWithdrawn came
// with JFrog's removal of three administration families (#2788).
//
// # Testing
//
//   - TestUnitExtractBlock, TestUnitParseIndexAndSlugs: a page's embedded
//     block, an index's links, and the cache's file names.
//   - TestAccFetchWritesCacheAndManifest: against a local HTTP server, pages
//     with a block are cached, a page without one, a 404 and an index that
//     keeps failing are recorded, and a flaky page succeeds on retry.
//     TestAccFetchErrors: no index, no cache directory, a cancelled context.
//   - TestAccFetchTakesAFailedFamilyIndexFromItsParent,
//     TestAccFetchRecordsEachFamilyNoSourceGave: against a chi model of
//     docs.jfrog.com, a family whose index answers 404 or keeps failing is
//     fetched from its parent section, and each way the fallback can fail
//     leaves the family missing and named by CheckFamilies.
//     TestAccFetchCurrentGroupsUsesCompletePublishedDefinition and
//     TestAccFetchCurrentGroupsRejectsUnverifiedSources cover current Groups
//     discovery, full-definition ownership and rejection of unrelated sources.
//     TestAccFetchCurrentAliasesOwnOnlyTheirFullDefinitions and
//     TestAccFetchCurrentAliasesRejectWrongEndorsement cover System, AWS IAM
//     and Access Federation without substituting their broad parent sections.
//     TestUnitManifestSnapshotIgnoresOrphanFiles and
//     TestUnitManifestSnapshotRejectsRecordedDamage cover the declared current
//     snapshot, stale warm files, missing/corrupt blocks and safe file paths.
//     TestUnitCheckFamiliesReadsTheManifest, TestUnitKnownPagesReadsTheInventory,
//     TestUnitParentURLAndSections.
//   - TestUnitLoadAndCompare, TestUnitLoadOursErrors,
//     TestUnitAddMergesOperationsSharingAKey: both sides load through one
//     normaliser, a broken block becomes a parse error while a spec that
//     cannot be read fails, two pages that document one route merge, and
//     the report, summary and text agree.
//   - TestUnitLoadOursSkipsExtensions: an operation, a parameter and a
//     response marked as an extension are not compared.
//     TestUnitLoadOursSkipsOwnServices: a document whose info is marked
//     contributes nothing, and an unmarked one beside it still does.
//   - TestUnitBaselineRoundTrip: a written baseline reads back, Diff splits
//     regressions from improvements, and an absent file reads as empty.
//   - TestAccFetchRecordsListedFamilies: against the chi model with a site
//     index, Fetch records exactly the family indexes it lists, records a
//     site index that keeps failing or answers 404 without failing the
//     crawl, and writes neither field without a site index.
//     TestUnitCheckListed: nil when every listed family is catalogued, one
//     error per family that is not, and ErrSiteIndex for a failed or absent
//     listing.
//   - TestUnitReadSources: a valid catalogue round-trips and each
//     file-local mistake is refused with its row. TestUnitCheckWithdrawn:
//     a withdrawn operation back in any family, and a withdrawn index listed
//     again, are errors. TestUnitFamilyBasePath:
//     Load, BuildInventory and Scaffold key a Runtime Security block under
//     /runtime/api/v1, and any other URL or family keeps what it declares.
//   - TestUnitBuildInventory, TestUnitManifestSourcesDegrades,
//     TestUnitScaffold, TestUnitScaffoldHelpers, TestUnitHelpers.
//
// TestAccSpecParity in api/parity_test.go runs the comparison on the real
// specs against the cache and api/parity-baseline.json.
package specoracle
