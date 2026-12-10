# 0018: Package index

Status: Accepted (2026-12-10)

Implementation status (2026-12-10): **implemented in P3 (Done 2026-10-13), P6 (Done 2026-10-16), P7 (Done 2026-10-19) and P8 (Done 2026-10-21)** ([Build status](../../implementation/plan.md#build-status)). The index store and item-backed rebuild support Docker tags and the P7–P8 format hooks. P28 owns Terraform remote-cache package indexing and optional Docker statistics sharing across tags of one digest, and P19 owns the layout-translation comparison.

Checked against: **Artifactory 7.161.32** on 2026-10-17 ([research 24 section 6](../24-package-format-handlers.md#6-artifactory-7x-check), [#341](https://github.com/weaveplatform/artifactweave/issues/341)).

## Context

Many features need "package X, version Y, files [...]" rather than a path tree: cleanup
policies (`keepLastNVersions`, `includedPackageVersions`), `maxUniqueSnapshots`,
`maxUniqueTags` and Docker tag retention, npm search, NuGet registration pages and
version lists, Terraform version lists, the `GET /api/v2/repositories` package view.
Each package type orders versions differently.

## Decision

The store keeps a `packages`, `versions` and `version_files` index. Each format handler
maintains it on write, delete, move, copy and reindex, recording the package name, the
version string, the parsed version for ordering, timestamps, download statistics and the
files that make up the version. Each package type registers a comparator: semantic
versioning for npm, Go, Helm and Terraform; Artifactory's Mercury ordering for Maven,
Gradle, Ivy and SBT ([0036](0036-maven.md)); PEP 440 for PyPI;
NuGet SemVer2; manifest timestamps for Docker tags.

Retention, search and the registration and version endpoints read the index. The item
tree remains the source of truth; a reindex rebuilds the index from it.

**Docker, OCI and Helm OCI images** ([0031](0031-docker-oci-registry.md),
[research 23](../23-docker-oci-registry.md) section 8):
- **Package:** an image, keyed by its repository and `<name>`, present while the image
  holds any manifest, tagged or not.
- **Version:** a tag, the name of a tag folder that holds `manifest.json` or
  `list.manifest.json`. Digest folders (`sha256:<hex>`) are not versions; they are the
  manifests that tags and indexes point at.
- **Files:** the tag folder's items: the manifest, the config and the layers.
- **Order:** the tag's last push time. Overwriting a tag moves it to the newest place.
- **Retention:** `maxUniqueTags` and `dockerTagRetention` run after each push, on the
  pushed image only, with the rules in decision 0031; a tag removed by `maxUniqueTags`
  takes its retained versions with it.
- **Reads:** the tags list and the catalogs read the index, not the folder tree.

**npm, Go, Maven, PyPI, NuGet, classic Helm and Terraform** maintain the index through the
format hooks of decision [0032](0032-package-format-handlers.md), on every write path including restore from the
trash can and items cached from a remote. Each format's decision sets its package, version,
files and order: npm ([0034](0034-npm.md)), Go modules ([0035](0035-go-modules.md)),
Maven with Gradle, Ivy and SBT ([0036](0036-maven.md)), PyPI ([0037](0037-pypi.md)),
NuGet ([0038](0038-nuget.md)), Helm ([0039](0039-helm.md)) and Terraform
([0040](0040-terraform.md)). The shared rules are:
- **A remote repository's index** covers its cache, which alone holds a remote's items
  (`pkgindex.Stored`, #361). The hooks and a reindex both read only there, and the
  contract suite's cache scenario holds every format to it.

  **Not delivered (owner: P28).** P28 owns package indexing for Terraform remote caches.
  Terraform defers remote-cache indexing: remote repositories have no local
  `terraformType`, so the current handler
  indexes no remote module or provider files.
- **Per-version metadata** (`PackageVersion.Metadata`, such as an npm packument fragment,
  or the time a Go version's `.info` gives, which `@v/list` answers, #417) is a cache of
  what the version's items, content and properties say. A reindex rebuilds
  it, and nothing is kept there that the items do not carry.
- **Download statistics:** a download served through the item path records the version's
  last download (`RecordVersionDownload`), as it records the item's.
- **Layout-translating copies and moves** (`suppressLayouts=0`) never land two source paths
  on one target path, so they never merge two versions into one in the target's index
  (#496). A file whose translated path would drop a value the target layout has no place
  for, such as `go-default`'s `v1.2.3-rc.1.zip` in `simple-default`, which has no file
  revision and would give it `v1.2.3.zip`'s path, is refused and reported, and a move
  leaves it in place. [Research 03](../03-repository-configuration-model.md#layout-translation)
  gives the rule and what each pair of bundled layouts loses; what 7.x does there is **[I]**.
- **Derived metadata and retention** that would contend in the write transaction run from
  the persistent work queue ([0033](0033-persistent-work-queue.md)): Maven metadata and
  `maxUniqueSnapshots`, Helm indexes, NuGet snapshot cleanup and extracted PDBs.

## Rationale

Without a shared index each format would grow its own path-globbing version logic and
cleanup policies could not be correct across types. A derived index that can always be
rebuilt keeps the item tree authoritative.

**Alternatives considered:**
- *Computing versions on demand from paths*: quadratic for large repositories and wrong
  for formats whose version is inside metadata (npm, NuGet).

## Artifactory 7.x check

The decision stands against 7.161.32. The package index is artifactweave's own design, and no
7.x page or note describes Artifactory's internal one. The 7.x notes in this area cover npm and
Maven indexing performance and the following:
- **Not delivered (owner: P28).** P28 owns the optional sharing of download statistics
  across Docker tags of one digest.
  **Docker download statistics.** [7.161.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed) can share download statistics across tags of
  one digest (an opt-in setting). This touches the version download statistics here
  (`pkgindex.RecordDownload`). It is an input for when Docker adopts that setting.

## Constraints

- The index is eventually consistent with the item tree during a reindex; reads during a
  rebuild may be partial.
- P19 tracks the inferred result of a layout-translating copy or move on
  [#216](https://github.com/weaveplatform/artifactweave/issues/216).

## Owned follow-up

The rebuildable index remains the shared contract for P28 completeness and the native
format requirements recorded in P29–P33 and delivered through P9c. Each owning phase
defines its package/version identity and proves deploy, delete, copy/move, restore
and reindex from stored content. P24 owns release bundles v2. Remote discovery and
virtual resolution follow their format contracts. A format may use generic storage,
as release bundles v1 does, without keeping a package index.

The [capability roadmap](../../implementation/capability-roadmap.md) records the
phase boundaries under decision [0042](0042-capability-scope-and-supersession.md).

## Verification

- Comparator tests per package type against documented ordering examples.
- Index maintenance tests for every write path per format.
- Reindex rebuild equivalence test.
- Docker: tag order after overwrites, `maxUniqueTags` and `dockerTagRetention` after a push,
  and a multi-architecture tag removed as one unit.
- Docker, npm, Go, Maven, PyPI, NuGet, Helm and Terraform: the shared format contract suite
  (`internal/artifacts/core/formattest`) on the in-memory, SQLite and PostgreSQL stores.
- `package_wiring.feature`: protocol-visible content after REST deploy, copy, delete,
  trash restore and reindex for the P8 formats.

## References

- [04-package-protocols](../04-package-protocols.md)
- [07-webhooks-retention-projects](../07-webhooks-retention-projects.md), retention criteria
- <https://peps.python.org/pep-0440/>
- <https://learn.microsoft.com/en-us/nuget/concepts/package-versioning>
