# 0024: Cold storage tier

Checked against: Artifactory 7.161.32

Status: Proposed

Implementation status (2026-12-15): **features delivered, P16 qualified on merged main** ([P16 qualification](../../implementation/p16-qualification.md)). The server provides the in-instance tier, both policy families and
archive runs, archived item AQL, legacy restore and expiry. P19a
([#2231](https://github.com/weaveplatform/artifactweave/issues/2231), 2026-12-17)
adds Smart package search, Smart package restore and restore-summary
correlation from the 7.161.26 source and docs. P37 owns separate cold-instance and
vendor interoperability contracts. See the [P16 scope and evidence](../../implementation/p16-qualification.md). [0042](0042-capability-scope-and-supersession.md)
replaces permanent scope cuts; [research 10](../10-scope-and-tiers.md) records current
availability.

## Context

JFrog archives rarely used content to a separate cold Artifactory instance (self-hosted,
Enterprise X and Enterprise+) or through smart archiving policies to an archive instance in
JFrog Cloud (Enterprise+; SaaS from 7.111, a self-hosted active instance from 7.117.14);
both keep the content searchable and restorable from the live instance
([research 16](../16-enterprise-products.md#2-cold-storage-archive-and-retention),
[archive](https://docs.jfrog.com/administration/docs/archive.md)). The
owner brought both API families into scope on 2026-10-13 and chose a cold blob tier inside
the same instance over a second cold instance.

## Decision

**Two blob stores.** The application configuration may define a `cold_blob` store next to
the hot `blob` store ([0004](0004-storage-sql-metadata-and-blobs.md)), using the same
backends: local disk, S3, Google Cloud Storage, Azure Blob Storage or a mirror of them
([0027](0027-cloud-blob-backends.md), [0028](0028-blob-mirroring.md)), typically a bucket
or container whose default storage class is an archive or infrequent-access class. Without a cold store configured, archive policies can be created but runs fail with
a clear error and the namespace endpoint still answers.

**Archiving moves items, not just bytes.** A run selects items or package versions, then
for each item:

1. copies the blob to the cold store and verifies its sha256;
2. writes an archived-item record holding the item's full metadata (repository, path,
   name, checksums, size, properties, statistics, creation and modification data, the
   package and version when archived as a package), the policy key, the run id and the
   archive time;
3. removes the item from the hot index (through the trash can unless `skipTrashcan`), and
   lets blob garbage collection reclaim the hot copy once nothing references it.

A package-level archive moves every file of the version together and removes the version
from the package index ([0018](0018-package-index.md)).

**Two policy families, one engine.** Cold-storage archive policies
(`/api/retention/archive/policies`, selection by repositories, paths, names, properties,
age or a custom AQL query) and smart archiving policies (`/api/archive/v2/packages/policies`,
the cleanup-policy envelope) are stored separately with their own wire shapes and
statuses, and run by the same archiving engine and scheduler
([0010](0010-retention-trash-and-gc.md)). `preview` and `convertToAql` evaluate the
selection without moving anything. Runs take a lease so one policy never overlaps itself,
honour `durationInMinutes`, and report the execution status fields JFrog documents.

**Search.** `/api/retention/search` runs AQL over the archived-item records with the
items domain only. Filters and sorting use the original repository and path. The AQL
response projects `repo` as `<namespace>/<repository>` and uses the original `path`
and `name`.

Smart package discovery is scoped to the original repository's project and its incarnation
at archive publication. This lets a project find its archives after a repository
transfer and prevents a new project with the same key from seeing the previous project's
archives. Apply the project filter before grouping and counting search results. A
request with an explicit project key requires authority for its current incarnation.
Omitting the key requires platform administration and selects global archives and
legacy records whose original project is unknown.

**Smart manifests (P19a, [#2231](https://github.com/weaveplatform/artifactweave/issues/2231)).**
7.x lists a Smart archive by the name of its manifest file in the
`archived-packages-metadata` repository (`PackageArchiveSearchResult`,
`ArtifactRetentionConstants`, 7.161.26 [S]). ArtifactWeave writes no manifest
files. The first archived record of each version carries the manifest name,
`<last name segment>-<version>-<archive millis>.json` after JFrog's published
draft [D], with a unique index per namespace. On a clash the version's archive
time moves forward 1 ms. The search reads only those records, and a restore
resolves each name to the whole version within the caller's scope. Records
written before artifacts migration 0012 have no name and are not listed (no
backfill before release). The remaining [I] points are in the
[compatibility record](../p16-jfrog-archive-compatibility.md#what-the-716126-source-settles-p19-checked-2026-12-17).

**Restore.** `/api/retention/restore` creates a restore job that copies each
blob back from the cold store. `/api/archive/v2/restore/packages` creates the
same kind of job for whole Smart archived versions, at most 10,000 files
(`retention.v2.warm.restore.artifact.limit` [S]); a larger selection is
admitted as a run that has already failed, as the guide describes. A project
administrator restores only into the project's repositories, and each unit
rechecks that the project keeps its incarnation. A legacy restore recreates the item at its
original path, a fallback or a central destination, restores its properties
and re-indexes packages. The archived record and cold blob remain until
expiry. P16 caps a job at 30,000 files after package expansion, matching
the documented JFrog default
(`artifactory.retention.warm.restore.artifact.limit`, confirmed for 7.x by
[cold storage](https://docs.jfrog.com/administration/docs/cold-storage.md)).
A unit that fails (one artifact, or one package version) keeps a reason with its
failed count. JFrog's restore status reports only counts (getRestoreProcessStatus),
so the history's `failures` list is an optional extension ([I], #216, #2297): the
unit's archived `<repository>/<path>` items and either a refusing worker's message,
bounded to 256 bytes on one line, or a fixed code. Codes, not error text, so no
store or blob-store detail reaches the history.

**Expiry.** `expirationTimeInMonths` purges archived records and their cold blobs once
they reach the age; purging is a run with its own status.

**Evidence.** The evidence about an archived file (P23, `.evidence/<SHA-256 of the file's
path>/`) is part of the file's unit (LIFE-01a, #2781): staged, recorded, removed, restored
and expired with it, in the same transactions and under the same execution and times. Its
records carry no package version, are in no count, search, preview or restore selection,
and a restore to another path rewrites the path of the subject they name.

**Initial binding boundary.** P16's internal tier does not bind a separate instance;
the initial peer design proposes 404 for `artifactory-cold`. Current pairing operations
remain stubs. P37 must implement separate cold-instance pairing, transfer and restore
contracts, including vendor integration research.

**Namespace.** Each instance generates a stable namespace id at first start and returns it
from `/api/retention/namespace`; archived records carry it so content restored into
another instance can be told apart. `artifactweave instance clone` (CLONE-01, #2395) gives
a restored copy a new namespace and moves its archived records to it in the same
transaction, so the clone restores the archive it copied and the two instances never
report one namespace. Archived bytes are addressed by digest, so only the records change;
the clone still needs its own cold store, since two instances on one store can expire each
other's bytes whatever their namespaces.

## Rationale

A cold tier inside the instance delivers the cost saving that motivates cold storage
without operating a second registry, and the object stores' archive and infrequent-access
storage classes already give the cheaper medium. Keeping full metadata in the hot database while the bytes move means search,
preview and restore never touch the slow tier until content is actually needed. Running
both JFrog policy families on one engine avoids two archiving implementations for one
purpose.

Alternatives considered:

- *A separate cold instance (JFrog's model).* Scheduled for P37; it can reuse the peer
  protocol ([0021](0021-peer-trust-and-sync-protocol.md)) between artifactweave instances,
  while vendor interoperability requires its own qualified contract.
- *Changing the storage class of objects in place.* Ties archiving to each provider's
  storage-class API and makes local disk deployments unable to archive.

## Constraints

- Restoring from archive storage classes can take hours on some providers; the restore
  job reports progress and does not block requests.
- Archived records live in the hot database, which therefore grows with archived content;
  the records are compact and indexed for search only.
- The JFrog namespace field is named `jfrogColdStorageNamespaceId` on the wire and is
  kept as named.
- Two 7.x behaviours affect local operation:
  - A package version already in cold storage is not archived again: Artifactory keeps
    the older archived copy and skips the newer one with an info log (7.71.2,
    [legacy notes](https://releases.jfrog.io/artifactory/legacydocs/Artifactory-Self-Managed-Release-Notes-End-of-Life.pdf)).
  - Archiving from a federated repository changes the executing member. P16
    tests that its peer still serves the file. JFrog also documents this
    behavior. [Local move test](../../../internal/artifacts/core/item/archive_move_test.go) · [Cold storage](https://docs.jfrog.com/administration/docs/cold-storage.md).

## Verification

- Acceptance with MinIO as the cold tier: a policy archives eligible versions, search finds
  them, restore returns byte-identical content with properties, and expiry purges them.
- Terraform: `artifactory_archive_policy` applies, plans clean and destroys.
- Engine tests for preview, AQL conversion, lease exclusivity and partial failures.

## References

- [Research 16](../16-enterprise-products.md), section 2
- [0004](0004-storage-sql-metadata-and-blobs.md), [0010](0010-retention-trash-and-gc.md),
  [0012](0012-search-and-aql.md), [0018](0018-package-index.md)
- <https://docs.jfrog.com/administration/docs/cold-storage.md>
- <https://docs.jfrog.com/administration/docs/archive.md>
