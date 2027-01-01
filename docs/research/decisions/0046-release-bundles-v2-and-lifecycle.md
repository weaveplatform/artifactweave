# 0046: Release bundles v2 and the release lifecycle

Status: Accepted (2026-12-31)

Tracked by the P24 backlog,
[#2824](https://github.com/weaveplatform/artifactweave/issues/2824). This record states the
design; [the plan](../../implementation/plan.md#p24-lifecycle-and-release-bundles-v2) holds
the sequence and each ticket its progress.

## Context

Release Lifecycle Management in Artifactory 7.x has a client create an immutable release
bundle v2 version from files, builds, AQL results or other bundles, promote it through the
stages of a project's lifecycle, distribute it to edges, and export or import it as an
archive. `jf`, the `artifactory` and `platform` Terraform providers and the GraphQL endpoint
all call it. Until P24 artifactweave answered the whole `/lifecycle` prefix with one 501 and
had no stage or lifecycle route.

Release bundles v1 and their distribution exist already
([decision 0023](0023-release-bundles-and-distribution.md)). v2 is a different format, with
other routes, another signature and other storage, so it is decided here and not as an
amendment to 0023.

[Research 47](../47-release-lifecycle.md) records what a 7.184.0 instance answered
(**Captured**), what JFrog's pages state (**Documented**), what the clients send
(**Client**) and artifactweave's own answers where none of them settles a point (**[I]**).

## Decision

### Contract

The Lifecycle API is a service of its own: `api/src/lifecycle`, bundled as
`api/lifecycle.openapi.yaml`, generated into `internal/platform/gen/lifecycle` and
`pkg/client/lifecycle`, and served under `/lifecycle` by the releases module's
`releaseshttp.LifecycleAPI`. It holds 44 operations: the 42 the reference documents and two
only the client calls, `getBundleVersionExistence` and `deletePromotion`. The eight stage and
lifecycle operations are part of the Access spec, under `/access/api/v2`. The eight
`/distribution/api/v2/distribution` operations and the fourteen cleanup operations were
specified before P24 and keep their place.

Where the sources disagree, captured behaviour is followed over a documented page, and a
documented page over client source (R1). Errors below `/lifecycle` use the Artifactory
envelope, `{"errors":[{"status":…,"message":"…"}]}`. A path below `/lifecycle/` that no
operation takes answers 404 `404 page not found` as plain text, as captured; so does a known
path sent a method it does not take **[I]**.

Every Lifecycle operation takes `project` and `repository_key`. `repository_key`, when
given, is the storing repository as sent; otherwise `project` gives
`<project>-release-bundles-v2`, and no project or `default` gives `release-bundles-v2`. The
project of a request is its `project` parameter and is never derived from `repository_key`
**[I]**.

### Stored form

A version is one DSSE envelope, stored at
`<storing repository>/<name>/<version>/release-bundle.json.evd`. Its payload is an in-toto
Statement v1 with predicate type `https://jfrog.com/evidence/release-bundle/v1`; each
subject is one file with its digest, size, package type, source repository and properties.
The files are copied into the version, to
`<name>/<version>/artifacts/<package type>/<path>`, and a build source's build-info to
`<name>/<version>/builds/<build repository>/<build name>/<number>-<started millis>.json`. A
version therefore does not depend on its sources: deleting a source file leaves it whole.

### Storing repositories

The storing repository is `release-bundles-v2`, or `<project>-release-bundles-v2` for a
project: local, package type `releasebundles`. The global one is created on first use, not
seeded, and a project's on the project's first version (R31). A storing repository refuses a
client's deploy, delete, property write, copy and move with the captured answers. Those
refusals apply only to a repository whose key is `release-bundles-v2` or ends
`-release-bundles-v2`. Deleting a storing repository is allowed and drops its versions,
promotions and protection (R30).

Release bundle permissions are judged on the storing repository, through the existing
actions of the `releaseBundle` section of a permission target (R10). A permission target
that names only v1's `release-bundles` grants nothing on v2 (R31).

### Signing

A version is signed with a key pair of `/artifactory/api/security/keypair`, named by the
header `X-JFrog-Signing-Key-Name`. With no header the pair `default-lifecycle-key` is used,
and created on first use as a GPG pair with an RSA 2048 key and no expiry (R4). An RSA pair
signs the DSSE pre-authentication encoding with RSASSA-PKCS1-v1_5 and SHA-256; a GPG pair
signs the same bytes with an ASCII-armoured detached signature.

### v1 and v2 share nothing

v1 keeps `internal/releases/core/bundlev1`, the `release_bundles` tables, the
`release-bundles` repository, its JWS signature and the `bundle_signing_keys` it signs with.
v2 shares no table, route or key with it: v2 never reads `bundle_signing_keys`, no v2
request is read as v1, and no v1 answer changes.

### Stages, lifecycle and promotion

A stage and an environment are one record: the existing `environments` table, extended with
a category (R8). `DEV` and `PROD` are built in. A project's lifecycle orders its promote
stages and names its release stage.

Promotion copies a version's files to the repositories assigned to a stage and adds a
promotion record. Stage order is not enforced, and a repeat promotion to one stage adds a
record (R2). A file a promotion placed is protected on every path that could remove or
replace it until the promotion is deleted or rolled back, or the version deleted (R7).
Promoting needs Read and Distribute on the release bundle, write and annotate on each target
path, and delete on a target path to replace other content; rolling back needs Read,
Distribute and Delete on the bundle, and deleting a promotion needs Delete on it (decision
79, as replaced after the capture on JFrog 7.184.0).

### Distribution, export and import

A v2 distribution travels over the peer protocol of
[decision 0021](0021-peer-trust-and-sync-protocol.md), whose v2 entries need protocol minor 1.4;
an edge on 1.3 is not a valid v2 target (R9). Both export families and both imports are
built, on one archive engine (decision 75). None of this could be captured, so it follows
the documented pages and the client source, and each answer is **[I]** (decision 74).

### Owner decisions

The numbers continue the owner decisions of earlier phases, as research 47 lists them.

| # | Decision |
|---|---|
| 73 | P24 serves the release bundle queries on `/onemodel/api/v1/graphql` as well as REST, so the two mirror each other. |
| 74 | Distribution to edges, both export families and import are built from JFrog's reference pages and the `jf` and Terraform client source, because the trial had no Distribution service and its licence hid air-gap export. Each answer not captured is **[I]** and listed on #216. artifactweave has no licence tiers. |
| 75 | Both export and import families are built (the one `jf` calls through `/lifecycle/api/v2/distribution/export` and `/artifactory/api/release/import`, and the air-gap one under `/lifecycle/api/v2/release_bundle/export` and `/import`), on one archive engine. |
| 76 | No qualification ticket or record. Each ticket carries its own CI proof; the last tickets are the `jf` and Terraform client proofs and the operator guide. |
| 77 | A promotion record omits `xray_retrieval_status` until P26, because no scan happened. A promotion with `promotion_authorization_type: app_trust_authorized_promotion` is refused with 400 naming P25; `undefined` or absent is accepted. |
| 78 | A path supplied by two sources is resolved as captured: by default the file created later is kept, whichever was deployed last, and creation succeeds; with `conflict_resolution=manual` creation answers 400 with JFrog's text and leaves a FAILED version. |
| 79 | Promoting needs Read and Distribute on the release bundle, write and annotate on each target repository path, also an empty one, and delete on a target path to replace other content. Rolling back needs Read, Distribute and Delete on the bundle. Deleting a promotion needs Delete on the bundle. The owner replaced the first form of this decision (Read and Create) after the capture on JFrog 7.184.0. |
| 80 | A `DELETE /lifecycle/api/v2/release_bundle/records/{name}/{version}` that carries a `distribution_rules` body (what `jf release-bundle-delete-remote` sends with no rules or site `*`) removes the version from the matching edges, keeps the source's version and answers 200 **[I]**. Without a body it deletes the source version as captured. |
| 81 | A deleted version is kept for the trash can's retention period (`TrashRetentionDays`, default 14), whether or not the trash can is enabled, then purged **[I]**. |
| 82 | The five Distribution v1 key operations decision 0023 assigned to P24 (`PUT /distribution/api/v1/keys/pgp` and the four `keys/gpg` routes) are not planned: outside the published specification, unused by v2, and exercised by no client scenario in CI (jfrog-client-go and two Terraform resources can call them). |

### Rulings

The rulings of the backlog index that fix the design, by their number there and in their
words.

| # | Ruling |
|---|---|
| R1 | Captured behaviour (research 47) is followed as seen, over documented pages; documented pages over client source. Client-only calls that `jf` or Terraform make are built: `release_bundle/existence`, `DELETE promotion/records/{name}/{version}/{created}`, properties through the storage API on `release-bundle.json.evd`, the signing header on promote and finalize. |
| R2 | Stage order is not enforced. Repeat promotion to one stage adds a record. `release_status` is `RELEASED` only while the current stage is the lifecycle's release stage. |
| R3 | Creating a version writes no evidence file; each promotion writes one `promotion-<created millis>.json` (captured). Distribution evidence is documented only: **[I]**. |
| R4 | With no signing header the key pair `default-lifecycle-key` is used, and created on first use as a GPG pair with an RSA 2048 key and no expiry (captured). An RSA pair signs the DSSE pre-authentication encoding with RSASSA-PKCS1-v1_5 and SHA-256 (verified from a capture). A GPG pair signs the same bytes with an ASCII-armoured detached signature, base64 in `sig` (documented). v2 never reads the v1 `bundle_signing_keys`. |
| R5 | Mirror the contract, not its bugs: an empty or incomplete cleanup `searchCriteria` answers 400 **[I]**, not JFrog's 500. |
| R6 | Version status words: `DRAFT`, `COMPLETED`, `FAILED` (captured), `STARTED` while work is in progress and `DELETING` during an asynchronous delete (documented). A failed create leaves a FAILED version that answers 409 to a new create until it is deleted **[I]**. |
| R7 | A file a promotion placed is protected on every path that could remove or replace it: client delete and deploy, move, cleanup policies, archive policies and trash operations skip it and report it (the client answers 409 with the captured text; a policy run records it as skipped **[I]**). Deleting the promotion, rolling it back or deleting the version lifts the protection. Deleting a whole repository is allowed and removes its promoted files **[I]**. |
| R8 | Stages and environments are one record in the existing `environments` table, extended with a category. The existing limits on environments stay **[I]**. `code` is refused with the captured 400. Only `DEV` and `PROD` are built in. |
| R9 | v2 distribution entries need peer protocol minor 1.4. An edge on 1.3 is not a valid v2 target: its tracker site fails with a clear message **[I]**. v1 distribution is unchanged, and no v2 request is read as v1 (decision 0023). |
| R10 | Release bundle permissions use the existing role actions (`READ_`, `ANNOTATE_`, `CREATE_`, `DISTRIBUTE_`, `DELETE_RELEASE_BUNDLE`) on the `releaseBundle` section of a permission target, which covers the storing repository. |
| R11 | The CI `jf` pin (2.131.0) rises only if a command a ticket proves is missing from it; the ticket that needs it changes `.github/actions/jfrog-cli/action.yml` and says why. |
| R12 | Xray-dependent behaviour (scan status, blocking a promotion or a distribution) is out of scope, P26. AppTrust application versions as sources or owners are out of scope, P25. |
| R13 | The research page for P24 is `docs/research/47-release-lifecycle.md`. Each ticket that chooses an **[I]** answer adds its row there under a section "Artifactweave choices" and to the #216 comment. |
| R14 | Two skeleton tickets were split: DST-02a and DST-02b; CLN-01a and CLN-01b. Every reference names the split ID that owns the thing referred to. |
| R16 | `getBundleVersionSignature` belongs to RB-01. Counts: 42 Lifecycle operations in the parity baseline plus the two client-only ones (`getBundleVersionExistence`, `deletePromotion`), 8 stage and lifecycle operations, 8 Distribution v2, 14 cleanup. |
| R30 | Deleting a repository is allowed. For an ordinary repository CLN-03 drops its promoted-file rows. For a storing repository RB-06 drops its versions, promotions and protection. |
| R31 | The global storing repository is created on first use, not seeded. The captured refusals apply only to repositories whose key is `release-bundles-v2` or ends `-release-bundles-v2`; v1's `release-bundles` answers are unchanged. An existing `releaseBundle` permission target grants nothing on v2 until it names the v2 repository. |
| R43 | A fact is marked Captured only if research 47 at the base revision states it. A fact a ticket needs that the page lacks is **[I]**, or documented with its URL. |
| R44 | Sections of research 47 that do not exist at the base revision are named with the ticket that adds them. A ticket that needs another new section adds it itself and says so in Changes. |

### Left to later phases

- **P25, AppTrust.** Application versions as sources or owners of a bundle, and promotion
  authorised by AppTrust: a promotion with
  `promotion_authorization_type: app_trust_authorized_promotion` is refused with 400 naming
  P25 (decision 77, R12). The three AppTrust stage reads under
  `/apptrust/api/v1/projects/{project}/stages` are P25's.
- **P26, Xray.** Scan status and the blocking of a promotion or a distribution by a policy
  (R12). A promotion record omits `xray_retrieval_status` until then (decision 77).
- **Not planned.** The five Distribution v1 key operations of decision 82; see
  [decision 0023](0023-release-bundles-and-distribution.md#retained-operations).

The owner of each incomplete operation is its ticket in the P24 backlog, and the capability
is the row "Lifecycle, stages, release bundles v2, promotion, distribution and bundle
cleanup" of the [capability roadmap](../../implementation/capability-roadmap.md).

## Rationale

Keeping v2 apart from v1 follows what Artifactory does: the two have different routes,
envelopes, signatures and repositories, and a client of one never calls the other. Sharing
tables or keys would let a change for one alter the other's answers, which decision 0023
already rules out.

Copying the files into the version, and not pinning the sources as v1 does, is what the
capture shows, and it is what makes a version immutable: nothing done to a source afterwards
reaches it.

Following the capture over the documentation matters where they disagree, because clients
are written against the running product. Stage order is the clearest case: a lifecycle
orders its stages, and the instance accepts a promotion to any of them in any order.

Lifecycle stays in scope although JFrog now recommends AppTrust for new work
([decision 0042](0042-capability-scope-and-supersession.md)): `jf` and both Terraform
providers still call it.

The **[I]** answers are artifactweave's own and depart from nothing Artifactory is known to
do; research 47's "Artifactweave choices" lists each, and
[#216](https://github.com/weaveplatform/artifactweave/issues/216) repeats them.

## Constraints

- Distribution, both export families, both imports and the received reads could not be
  captured: the trial had no Distribution service, and its licence hid air-gap export. They
  follow documented and client facts only.
- Not captured either: a change to the global lifecycle, deleting a built-in stage, the
  answers a non-admin user gets, a GPG signature, a `packages` source and creating a build
  cleanup policy.
- artifactweave has no licence tiers, so no operation is refused for a licence.
- A v2 distribution needs every target edge on peer protocol 1.4.

## Verification

- `TestAccUnimplementedOperationsAnswer501` (`internal/app/stub_test.go`): every specified
  operation that is not served answers 501 in its service's envelope.
- `TestAccLifecycleRoutes` (`internal/app/lifecycle_routes_test.go`): the plain-text 404 of
  an unknown path and of a method a path does not take, and the promotions of a repository
  path of one segment and of several.
- `TestUnitLifecycleScope` (`internal/releases/adapters/http/lifecycle_test.go`): the
  storing repository and project of a request.
- `TestAccSpecParity` (`api/parity_test.go`): the spec against JFrog's published
  definitions; `api/parity-baseline.json` holds the two places where the spec follows the
  capture.
- `test/acceptance/features/lifecycle.feature`.

## References

- [Research 47](../47-release-lifecycle.md): the captures, the documented and client facts,
  and the register of choices.
- [Decision 0023](0023-release-bundles-and-distribution.md): release bundles v1 and
  distribution.
- [Decision 0021](0021-peer-trust-and-sync-protocol.md): the peer protocol.
- [Decision 0006](0006-authorization-native-permission-model.md): permissions.
- [Decision 0002](0002-spec-first-flat-crud-handwritten-item-paths.md): spec first.
- JFrog's reference, one page per operation:
  `https://docs.jfrog.com/governance/reference/<operationId>.md`.
- `github.com/jfrog/jfrog-client-go`, `lifecycle/services`.
