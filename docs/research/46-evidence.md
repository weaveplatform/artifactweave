# 46: Evidence and native signatures (P23)

Audit date: **2026-12-27**. Local baseline: **85ab7e676**. This page records what a running
JFrog platform answered, and what it could not show. FND-01 of the P23 backlog extends it
with the documented and client-source facts. It changes no handler.

Labels:

- **Captured**: recorded on the audit date from a JFrog SaaS trial running Artifactory
  7.184.0 and Evidence 7.1791.0 with an **Enterprise** licence, through `jf` 2.138.1. The
  test data was deleted afterwards. The host, account and tokens are not recorded.
- **Client**: read from the source of JFrog's published clients.
- **Choice**: an artifactweave decision, written **[I]**: the target does not settle it.

## What the licence hid

**Captured.** Creating evidence, by subject or by entity, and deleting it answer 403:

```json
{"errors":[{"message":"evidence deployment requires an Enterprise+ license"}]}
```

`GET` and `POST /artifactory/api/security/keys/trusted` answer 403 with `Multiple Trusted Keys
is only available on Enterprise Plus licensed Artifactory instances.` So these stay
unobserved, and every answer artifactweave gives for them is **[I]** on
[#216](https://github.com/weaveplatform/artifactweave/issues/216):

- the 201 body and every refusal of a create after the licence check;
- what sets `verified` for an uploaded key, an unknown alias or a Sigstore bundle;
- revocation, `include_revoked` and re-posting;
- evidence following a copy, move, overwrite or trash restore;
- Federation, and any behaviour without internet access.

artifactweave has no licence tiers, so it serves these operations to everyone their
permissions allow.

## Storage and generated evidence

All **Captured**, from one release bundle promotion, which creates one record.

- The file is `<repo>/.evidence/<A>/<B>/promotion-<millis>.json`. `A` is the SHA-256 of the
  subject's path without the repository. `B` is the subject's SHA-256.
- A download of that path answers 200, and so do its storage information and a folder listing.
- An AQL `items.find` on the repository does not return it.
- `PUT` under `.evidence/` answers 403: `The .evidence directory is read-only: skipping the
  operation on: '<repo>/.evidence/'`.
- The record has `verified: false` and `signing_key.alias` naming the server key pair that
  signed it. A key pair the server holds is therefore not treated as a trusted key.
- It has `provider_id: "jfrog"`, `stage` set to the target environment,
  `predicate_category: "Workflow"`, `predicate_slug: "promotion"` and
  `system_evidence: false`, a field the REST reference does not list.
- `id` is 64 hexadecimal characters, and is not the file's `sha256`.
- `subject.name` and `subject.version` are empty strings in lists, and filled when read by id.
- 30 seconds after the bundle version was deleted, the record was gone from the by-id
  read (404) and the search. An empty `.evidence/<A>` folder remained.

## REST reads

| Request | Captured answer |
|---|---|
| `GET /evidence/api/v1/system/version` | 200, plain text, without credentials |
| `GET /evidence/api/v1/config/` | 401 without credentials; else 200 `{"evidence_file_size_limit_mb":16,"external_evidence_collection_supported":false,"is_saas":true}` |
| `GET subject/{path}`, no evidence | 200 `{"evidence":[]}` |
| `GET subject/{path}`, unknown repository | 404 `Repository <key> not found` |
| `GET evidence-search` without `repository_key` | 400 `repoKey is empty` |
| `GET evidence-search`, unknown repository | 200 `{"evidence":[]}` |
| `GET evidence-by-id/{id}`, unknown | 404 `evidence not found: <id>` |
| `GET entity/{type}/{id}?repo=`, none | 200 `{"evidence":[]}` |

Errors have the shape `{"errors":[{"message":"…"}]}`, with no `status` member.

## Prepare

`POST /evidence/api/v1/evidence/prepare` works on the Enterprise licence. **Captured:**

| Subject | Answer |
|---|---|
| Artifact, package or release bundle that exists | 200 with `post_url`, `dsse_payload`, `dsse_payload_type`. The package's `post_url` names its lead file; the release bundle's statement carries `stage` |
| Artifact that does not exist | 404 `File not found: <repo>/<path>` |
| Build that does not exist | 404 `subject not found` |
| Entity without a scope | 404 `Repository <type>-entity not found` |
| Wrong `subject_sha256` | **500** `provided subject_sha256 does not match the file's sha256` |
| Unknown `subject_type`, or missing fields | 400 with one Go validator line per field, e.g. `Key: 'IntotoStatementGenerateRequest.Subject.SubjectType' Error:Field validation for 'SubjectType' failed on the 'oneof' tag` |

## Package lead files

`POST /artifactory/api/packagesSearch/leadFile` takes `package_type` (upper case),
`package_repo_name`, `package_name` and `package_version`, and answers `<repo>:<path>` as text.
`jf evd create` calls it for a package subject (**Client**).

**Captured**, for a package that does not exist in a local repository of each type:

- **40 types answer 404 `Not Found`:** agentpackages, agentplugins, alpine, ansible,
  bazelmodules, bower, cargo, chef, cocoapods, composer, conan, conda, cran, debian, docker,
  gems, generic, go, gradle, helm, helmoci, hex, huggingfaceml, luarocks, machinelearning,
  maven, nix, npm, nuget, oci, opkg, puppet, pypi, rpm, sbt, skills, swift, terraform,
  terraformbackend, vagrant.
- **8 types answer 501 `Not Implemented`:** aieditorextensions, gitlfs, ivy, jetbrainsplugins,
  nimmodel, p2, pub, vcs. The trial refused to create a local repository of aieditorextensions,
  jetbrainsplugins, nimmodel, p2 and vcs.

**Captured**, for a small package of each type:

| Type | Name and version sent | Lead file |
|---|---|---|
| npm | `p23pkg`, `1.0.0` | `p23pkg/-/p23pkg-1.0.0.tgz` |
| maven | `com.p23:p23pkg`, `1.0.0` | `com/p23/p23pkg/1.0.0/p23pkg-1.0.0.pom` |
| go | `example.com/p23pkg`, `v1.0.0`; without the `v`, 404 | `example.com/p23pkg/@v/v1.0.0.mod` |
| docker | `p23img`, `1.0` | `p23img/1.0/manifest.json` |
| docker, multi-platform | `p23img`, `2.0` | `p23img/2.0/list.manifest.json` |
| pypi, nuget, cargo, helm, composer | name, version | the package archive |
| terraform | `p23/p23pkg/aws`, `1.0.0` | `p23/p23pkg/aws/1.0.0.zip` |
| swift | `p23.p23pkg`, `1.0.0`; with `/`, 404 | `p23/p23pkg/p23pkg-1.0.0.zip` |
| skills, agentplugins | `p23pkg`, `1.0.0` | `p23pkg/1.0.0/p23pkg-1.0.0.zip` |
| generic | `p23pkg`, `1.0.0` | `p23pkg/1.0.0/p23pkg.bin` |

The gradle, sbt and debian test packages still answered 404 minutes after upload. The cause
is not known, so their lead files, and those of the other types, are **[I]**.

## GraphQL

`POST /onemodel/api/v1/graphql`. **Captured:**

- Every GraphQL error came with HTTP 200, a query validation error included.
- An unknown field: `Cannot query field "nosuch" on type "Evidence".` with a `path`. `jf`
  looks for `Cannot query field` before it retries without attachments (**Client**).
- A subject without `repositoryKey`: `repositoryKey must be provided for an artifact subject`,
  with `path`, `locations`, `extensions.serviceName` and `"data":null`.
- `jf evd get` read the promotion record. `jf evd verify` passed with
  `--use-artifactory-keys`, reading `signingKey.publicKey`, and with `--public-keys`.

The evidence types, by introspection:

| Type | Fields |
|---|---|
| `EvidenceSubject` | `fullPath: String!`, `repositoryKey: String`, `projectKey: String`, `applicationKey: String`, `path: String`, `name: String`, `sha256: Sha256`, `entityType: String`, `entityId: String`, `evidenceConnection(where: EvidenceSubjectToEvidenceWhereInput, orderBy: EvidenceOrderInput, first: Int, after: Cursor): EvidenceConnection!` |
| `EvidenceQueries` | `getEvidenceById(id: String!, includeRevoked: Boolean): Evidence`, `getEvidence(repositoryKey: String!, path: String!, name: String!, sha256: Sha256, includeRevoked: Boolean): Evidence`, `searchEvidence(where: EvidenceWhereInput, first: Int, after: Cursor): EvidenceConnection!` |
| `EvidenceWhereInput` | `hasSubjectWith: EvidenceSubjectWhereInput!`, `includeRevoked: Boolean` |
| `EvidenceSubjectWhereInput` | `repositoryKey: String`, `projectKey: String`, `applicationKey: String`, `path: String`, `name: String`, `sha256: Sha256`, `entityType: String`, `entityId: String` |
| `EvidenceSubjectToEvidenceWhereInput` | `predicateCategory: String`, `predicateType: String`, `predicateSlug: String`, `verified: Boolean`, `createdBy: String`, `providerId: String`, `stageName: String`, `createdAfter: Date`, `createdBefore: Date`, `includeRevoked: Boolean` |
| `EvidenceOrderInput` | `field: EvidenceOrderField!`, `direction: SortOrderDirection!` |
| `EvidenceOrderField` | `CREATED_AT`, `NAME`, `PREDICATE_CATEGORY`, `PREDICATE_TYPE`, `VERIFIED` |
| `EvidenceConnection` | `edges: [EvidenceEdge!]`, `pageInfo: PageInfo!`, `totalCount: Int!` |
| `EvidenceEdge` | `node: Evidence`, `cursor: Cursor` |
| `Evidence` | `evidenceId: String`, `downloadPath: String`, `name: String`, `sha256: Sha256`, `subject: EvidenceSubject`, `predicateCategory: String`, `predicateType: String`, `predicateSlug: String`, `predicate: JSON`, `createdAt: Date`, `createdBy: String`, `verified: Boolean`, `systemEvidence: Boolean`, `signingKey: EvidenceSigningKey`, `providerId: String`, `stageName: String`, `attachments: [EvidenceAttachment!]!`, `revoked: Boolean!`, `revocation: EvidenceRevocation` |
| `EvidenceRevocation` | `revokedAt: Date`, `revokedBy: String` |
| `EvidenceAttachment` | `name: String!`, `sha256: Sha256!`, `type: String`, `downloadPath: String!` |
| `EvidenceSigningKey` | `alias: String`, `publicKey: String` |


## Repository key pairs

**Captured** under `/artifactory/api/v2/repositories/{repo}/keyPairs`:

| Request | Answer |
|---|---|
| `GET keyPairs` | 405 `Method Not Allowed` |
| `POST primary`, `text/plain` pair name | 200 `Key Pair '<pair>' of repo '<repo>' was set as primary.` |
| `POST secondary` | 200 `Key Pair '<pair>' of repo '<repo>' was set as secondary.` |
| `POST promote` | 200 `Secondary Key Pair of repo '<repo>' promoted.` |
| `GET primary/public` | 200, the public key as text |
| `DELETE primary` | 200 `Primary Key Pair of repo '<repo>' deleted successfully.` |

A generic repository accepts a primary pair, and one pair can be both primary and secondary.

#2769 serves these and the operations not captured, whose answers are inferred
([research 05](05-platform-identity-and-security-apis.md), open questions).

## Native signatures

| Ecosystem | Captured |
|---|---|
| npm | `GET -/npm/v1/attestations/{name}@{version}` and `-/npm/v1/keys` answer 200 through a remote and a virtual repository. The packument's `dist.attestations.url` is rewritten to the repository. A local repository stores a published `.sigstore` attachment beside the tarball, then answers 404 `Repo <key> does not support npm attestations` |
| Go | `sumdb/sum.golang.org/supported` and `lookup` answer 200 through a remote repository, 404 on a local one |
| PyPI | A remote index omits the upstream's provenance link, and `integrity/…/provenance` answers 404 |
| RubyGems | `api/v1/attestations/…` answers 404 through a remote and on a local repository |
| Swift | A release with an invalid `source-archive-signature` is accepted (201). The signature is not stored, and the release's `resources` do not mention it |

## Decisions taken from this

- **[I]** `verified` is true when the signature matches an uploaded trusted key, or when a
  certificate-signed bundle checks out against the administrator's trust root file and its
  signer matches a rule the administrator wrote. Otherwise the evidence is stored with
  `verified: false` and the reason. JFrog's own client verifies a bundle without checking
  who signed it, which would let any holder of a public Sigstore certificate pass.
- P23 serves the evidence queries of the GraphQL endpoint. P26 adds the other services to it.
- P23 serves npm attestations and the Go checksum database as captured. It also serves
  attestations of packages published to a local npm repository, and passes on PyPI
  provenance from remotes: two additions to 7.x.
- RubyGems, Conda, Pub, Swift, Ansible, p2 and Conan signatures stay with P28.
- A signed Swift release stays refused. Discarding the signature would mislead its publisher.
