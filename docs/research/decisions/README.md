# Design decisions

These records set out the intended design of artifactweave, the weaveplatform artifact
registry. Each one gives the context, the contract, the rationale, the constraints and the
evidence that verifies it or is required to verify the planned design. A decision's status
records its design approval, not whether every described capability is implemented.
Existing Accepted records retain their approvals; implementation progress and the P18
initial acceptance review, followed by P41's expanded qualification, are tracked in the [implementation plan](../../implementation/plan.md)
and [definition of done](../../implementation/definition-of-done.md).

Use the [template](TEMPLATE.md) for new decisions and leave out sections that would be
empty. Integrate amendments into the relevant record, keeping its number and filename so
existing links still resolve.

Three rules keep the set readable:

- **Research files hold facts and citations; decision records hold the decision and the
  rationale.** A record links to the section of the numbered research report that holds the
  endpoint tables, field lists or protocol facts it relies on. It never restates them.
- **Records never contain implementation milestones or sequencing.** Ordering belongs in
  the [implementation plan](../../implementation/plan.md).
- **A deliberate departure from Artifactory is also listed in the
  [deviations register](../../implementation/deviations.md)**, which links back to the
  record. The record's Rationale says why.

Status values: Proposed, Accepted, Superseded.

| Decision | Design | Status |
|---|---|---|
| 0001 | [Mirror the JFrog API surface](0001-mirror-the-jfrog-api-surface.md) | Accepted |
| 0002 | [Spec-first for flat CRUD, hand-written handlers for item paths](0002-spec-first-flat-crud-handwritten-item-paths.md) | Accepted |
| 0003 | [Repository model and Docker access method](0003-repository-model.md) | Accepted |
| 0004 | [Storage: SQL metadata, item model and content-addressed blobs](0004-storage-sql-metadata-and-blobs.md) | Proposed |
| 0005 | [Authentication, tokens and compatibility version strings](0005-authentication-and-tokens.md) | Accepted |
| 0006 | [Authorization: native Artifactory permission model](0006-authorization-native-permission-model.md) | Accepted |
| 0007 | [Remote repositories: proxy and cache](0007-remote-repositories.md) | Accepted |
| 0008 | [Virtual repositories](0008-virtual-repositories.md) | Accepted |
| 0009 | [Configuration as code](0009-configuration-as-code.md) | Proposed |
| 0010 | [Retention, trash can and garbage collection](0010-retention-trash-and-gc.md) | Proposed |
| 0011 | [Webhooks](0011-webhooks.md) | Proposed |
| 0012 | [Search and AQL](0012-search-and-aql.md) | Accepted |
| 0013 | [Projects and environments](0013-projects-and-environments.md) | Proposed |
| 0014 | [Build-info](0014-build-info.md) | Accepted |
| 0015 | [Testing and acceptance](0015-testing-and-acceptance.md) | Proposed |
| 0016 | [Observability and health](0016-observability-and-health.md) | Proposed |
| 0017 | [Sealed columns and master key](0017-sealed-columns-and-master-key.md) | Accepted |
| 0018 | [Package index](0018-package-index.md) | Accepted |
| 0019 | [Human authentication tiers](0019-human-authentication-tiers.md) | Accepted |
| 0020 | [Domain model derived from the wire entities](0020-domain-model.md) | Accepted |
| 0021 | [Peer trust and sync protocol](0021-peer-trust-and-sync-protocol.md) | Accepted |
| 0022 | [Federated repositories](0022-federated-repositories.md) | Accepted |
| 0023 | [Release bundles v1 and Distribution](0023-release-bundles-and-distribution.md) | Accepted |
| 0024 | [Cold storage tier](0024-cold-storage-tier.md) | Proposed |
| 0025 | [Platform federation and topology](0025-platform-federation-and-topology.md) | Accepted |
| 0026 | [Workers runtime](0026-workers-runtime.md) | Proposed |
| 0027 | [Cloud blob backends: Google Cloud Storage and Azure Blob Storage](0027-cloud-blob-backends.md) | Proposed |
| 0028 | [Mirroring blobs across stores, clouds and regions](0028-blob-mirroring.md) | Proposed |
| 0029 | [CDN delivery and download redirect](0029-cdn-delivery-and-download-redirect.md) | Proposed |
| 0030 | [Reference deployments and platform testing](0030-reference-deployments.md) | Accepted |
| 0031 | [Docker and OCI registry protocol and storage layout](0031-docker-oci-registry.md) | Accepted |
| 0032 | [Package format handlers](0032-package-format-handlers.md) | Accepted |
| 0033 | [Persistent work queue](0033-persistent-work-queue.md) | Accepted |
| 0034 | [npm local repositories](0034-npm.md) | Accepted |
| 0035 | [Go modules](0035-go-modules.md) | Accepted |
| 0036 | [Maven, Gradle, Ivy and SBT](0036-maven.md) | Accepted |
| 0037 | [PyPI local repositories](0037-pypi.md) | Accepted |
| 0038 | [NuGet repositories](0038-nuget.md) | Accepted |
| 0039 | [Helm and Helm OCI](0039-helm.md) | Accepted |
| 0040 | [Terraform registry: modules and providers](0040-terraform.md) | Accepted |
| 0041 | [Terraform backend](0041-terraform-backend.md) | Proposed |
| 0042 | [Capability scope and supersession](0042-capability-scope-and-supersession.md) | Accepted |
| 0043 | [API retry safety and bounded execution](0043-api-reliability.md) | Proposed |
| 0044 | [Modular-monolith migration](0044-modular-monolith-migration.md) | Accepted |
| 0045 | [An LZMA2 decoder whose dictionary grows as it fills](0045-lzma2-growing-dictionary.md) | Accepted |
| 0046 | [Release bundles v2 and the release lifecycle](0046-release-bundles-v2-and-lifecycle.md) | Accepted |
