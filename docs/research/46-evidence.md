# 46: Evidence and native signatures (P23)

Audit date: **2026-12-27**. Local baseline: **85ab7e676**. This page records what a running
JFrog platform answered, and what it could not show. FND-01 of the P23 backlog
([#2761](https://github.com/weaveplatform/artifactweave/issues/2761)) added the documented
and client-source facts, from [Operations](#operations) to [Client flow](#client-flow), and
the register of [artifactweave's choices](#artifactweave-choices).

Labels:

- **Captured**: recorded on the audit date from a JFrog SaaS trial running Artifactory
  7.184.0 and Evidence 7.1791.0 with an **Enterprise** licence, through `jf` 2.138.1. The
  test data was deleted afterwards. The host, account and tokens are not recorded.
- **Documented**: read on 2026-12-28 from JFrog's public documentation, at the URL given.
  The reference has one page per operation,
  `https://docs.jfrog.com/governance/reference/<lower-case operationId>.md`.
- **Client**: read from the source of JFrog's published clients:
  `github.com/jfrog/jfrog-cli-evidence` at commit `79be0b09` unless another is named.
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
  `system_evidence: false`, a field the REST reference does not list. artifactweave answers
  it as `false` on every record: [I] for evidence a client uploaded.
- `id` is 64 hexadecimal characters, and is not the file's `sha256`.
- `subject.name` and `subject.version` are empty strings in lists, and filled when read by id.
- 30 seconds after the bundle version was deleted, the record was gone from the by-id
  read (404) and the search. An empty `.evidence/<A>` folder remained.

What artifactweave makes of the folder, including each write it refuses and what it does
where 7.x was not captured, is in
[research 15, § 2.2](15-data-model.md#22-item-artifactory-artifacts-storage-api), "The
reserved `.evidence` folder".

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

artifactweave serves the first two rows (FND-01). It answers the version `7.1791.0`, as
captured, and `is_saas: false`, because it is not the hosted service.

It serves the read by subject and the create for a file (EVD-01). `config/` then answers
`external_evidence_collection_supported: true`: the captured `false` came from the trial's
licence, and setup-jfrog-cli reads the member to decide whether to upload GitHub
attestations. The read answers for the file's content as it is now, so evidence of
overwritten content is hidden until that content returns to the path. The create's answers
that no capture gives are in the register below.

It serves the search and the read by id (EVD-04), with the three captured answers above.
Every read of evidence, these two and the read by subject, shows a record only to a caller
who may read its subject, and only while the file at the subject's path holds the content
the record is about. Both are decided when the record is read, so no answer waits for an
event. A search passes over the records it does not show without counting them: `offset`
counts shown records, a page is short only at the end of the list, and no answer carries a
total. `include=predicates,signatures` adds the statement's predicate and the document's
signatures to each record of all three reads. The predicate's numbers are written as the
client signed them, and a signature is written in standard base64 whichever alphabet the
client used. What no capture or reference settles is in the register below.

It serves the revocation (EVD-05): `DELETE evidence/{selector}`, where the selector is the
subject's repository key and path followed by the evidence file's name. Nothing is deleted.
The record gets the caller's name and the time, the evidence file gets the property
`evidence.revocation` with the same two facts, and both are written in one transaction, so
a failure leaves neither and answers the 503. From then on the three reads show the record
only with `include_revoked=true`, marked `revoked`, `revoked_at` and `revoked_by`; active
evidence carries none of the three. The answer is 204 whether the evidence was active,
already revoked or never there, and a second revocation keeps the first one's name and
time. The subject's content is not asked for, so evidence of overwritten content can be
revoked and stays revoked when that content returns. The byte-identical document posted to
the subject again makes the record active under its id and judges it as an upload of that
moment: `verified` follows the trusted keys as they are then, not as they were. The
licence hid all of this in 7.x, so every answer beyond the reference page is in the
register below.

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

**Documented**, not captured: the request's members and the answer's, `include_pae` and
`pre_authentication_encoding`, and `build_timestamp` as "numeric only" with a ten-digit
example ([prepareEvidence](https://docs.jfrog.com/governance/reference/prepareevidence.md)).

It serves the preparation for an artifact, a package version, a build (EVD-03) and a
release bundle version (PRO-03). A package version stands for its lead file ("Package lead files") and a build run for its
stored build-info document, so every statement names one file's `sha256` and `post_url`
is that file's create route. The caller needs Read on the file. The wrong
`subject_sha256` answers 400 with the captured message, not the captured 500
([DV-224](../implementation/deviations.md)). Application versions are refused by
name until P25 (R5). Release bundle versions are in
[47-release-lifecycle.md](47-release-lifecycle.md#evidence-about-a-version). A free entity (EVD-06) has a placeholder
in place of a file: its statement names `{"<type>":"<id>"}` and `post_url` is the
entity's route with its scope. The rows "Prepare: …" and "Entity: …" of the register
hold what no source settles.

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

The evidence types, by introspection. `Query` has the other services' fields in 7.x too:

| Type | Fields |
|---|---|
| `Query` | `evidence: EvidenceQueries!` |
| `EvidenceSubject` | `fullPath: String!`, `repositoryKey: String`, `projectKey: String`, `applicationKey: String`, `path: String`, `name: String`, `sha256: Sha256`, `entityType: String`, `entityId: String`, `evidenceConnection(where: EvidenceSubjectToEvidenceWhereInput, orderBy: EvidenceOrderInput, first: Int, after: Cursor): EvidenceConnection!` |
| `EvidenceQueries` | `getEvidenceById(id: String!, includeRevoked: Boolean = false): Evidence`, `getEvidence(repositoryKey: String!, path: String!, name: String!, sha256: Sha256, includeRevoked: Boolean = false): Evidence`, `searchEvidence(where: EvidenceWhereInput, first: Int, after: Cursor): EvidenceConnection!` |
| `EvidenceWhereInput` | `hasSubjectWith: EvidenceSubjectWhereInput!`, `includeRevoked: Boolean = false` |
| `EvidenceSubjectWhereInput` | `repositoryKey: String`, `projectKey: String`, `applicationKey: String`, `path: String`, `name: String`, `sha256: Sha256`, `entityType: String`, `entityId: String` |
| `EvidenceSubjectToEvidenceWhereInput` | `predicateCategory: String`, `predicateType: String`, `predicateSlug: String`, `verified: Boolean`, `createdBy: String`, `providerId: String`, `stageName: String`, `createdAfter: Date`, `createdBefore: Date`, `includeRevoked: Boolean = false` |
| `EvidenceOrderInput` | `field: EvidenceOrderField!`, `direction: SortOrderDirection! = ASC` |
| `EvidenceOrderField` | `CREATED_AT`, `NAME`, `PREDICATE_CATEGORY`, `PREDICATE_TYPE`, `VERIFIED` |
| `EvidenceConnection` | `edges: [EvidenceEdge!]`, `pageInfo: PageInfo!`, `totalCount: Int!` |
| `EvidenceEdge` | `node: Evidence`, `cursor: Cursor` |
| `Evidence` | `evidenceId: String`, `downloadPath: String`, `name: String`, `sha256: Sha256`, `repositoryKey: String` and `path: String` (both deprecated: the repository of the subject, and its path with its name), `subject: EvidenceSubject`, `predicateCategory: String`, `predicateType: String`, `predicateSlug: String`, `predicate: JSON`, `createdAt: Date`, `createdBy: String`, `verified: Boolean`, `systemEvidence: Boolean`, `signingKey: EvidenceSigningKey`, `providerId: String`, `stageName: String`, `attachments: [EvidenceAttachment!]!`, `revoked: Boolean!`, `revocation: EvidenceRevocation` |
| `EvidenceRevocation` | `revokedAt: Date`, `revokedBy: String` |
| `EvidenceAttachment` | `name: String!`, `sha256: Sha256!`, `type: String`, `downloadPath: String!` |
| `EvidenceSigningKey` | `alias: String`, `publicKey: String` |
| `PageInfo` | `hasNextPage: Boolean!`, `hasPreviousPage: Boolean!`, `startCursor: Cursor`, `endCursor: Cursor` |
| `SortOrderDirection` | `ASC`, `DESC` |

The scalars are `Sha256` (64 lower-case hexadecimal characters), `JSON`, `Date` (ISO 8601
with milliseconds and time zone) and `Cursor`. **Documented:** `first` defaults to 100,
which is also its maximum, `after` is exclusive, and a request that is not executed is
answered 400 or 401 with `{"code":"Bad Request","message":"…"}`
([querySupergraph](https://docs.jfrog.com/integrations/reference/querysupergraph.md)).

artifactweave serves these types
([GQL-01](https://github.com/weaveplatform/artifactweave/issues/2778)) and those of the
[release bundle queries](47-release-lifecycle.md#graphql), and nothing else of OneModel. What the sources
leave open is in the register below, under "GraphQL".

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

## Operations

**Documented**, one reference page each. Every route is below `/evidence/api/v1`.

| Operation | Route | Statuses |
|---|---|---|
| `deployEvidence` | `POST /subject/{subjectRepoPath}?providerId=` | 201, 400, 401, 403, 404, 409, 412, 413 |
| `getEvidenceBySubject` | `GET /subject/{subjectRepoPath}` | 200, 400, 401, 403 |
| `prepareEvidence` | `POST /evidence/prepare?include_pae=` | 200, 400, 401, 404, 412, 413 |
| `getEvidenceById` | `GET /evidence-by-id/{id}` | 200, 400, 401, 404 |
| `searchEvidence` | `GET /evidence-search` | 200, 400, 401 |
| `deleteEvidence` | `DELETE /evidence/{selector}` | 204, 400, 401, 403, 503 |
| `deployEvidenceByEntity` | `POST /entity/{type}/{id}` | 201, 400, 401, 403, 404, 409, 413 |
| `getEvidenceByEntity` | `GET /entity/{type}/{id}` | 200, 400, 401, 403 |
| `deleteEvidenceByEntity` | `DELETE /entity/{type}/{id}/{evidenceName}` | 204, 400, 401, 403, 503 |

- **Captured:** a subject read in an unknown repository answers 404, which the reference
  does not list.
- **Captured** and **Client:** the reference omits two routes that 7.x serves:
  `GET /system/version` (`evidence/client/client_version.go`) and `GET /config/`.
- **Documented:** 412 means the Artifactory behind the service is too old for attachments.
  413 means the body exceeds the size limit.
- **Documented:** a delete revokes. It keeps the file, its attachments and its verification
  result, hides the evidence from reads that do not ask for revoked evidence, and records
  who revoked it and when. A delete of evidence that is already revoked, or does not
  exist, also answers 204. Posting the byte-identical evidence again reactivates it. The
  503 carries the code `REVOCATION_NOT_PROPAGATED`, and nothing has changed when it is sent
  ([deleteEvidence](https://docs.jfrog.com/governance/reference/deleteevidence.md),
  [delete evidence](https://docs.jfrog.com/governance/docs/delete-evidence)).
- **Documented:** the error schema has `message` and an optional `details`. The captures
  never carried `details`.
- **Documented:** the subject's repository may be local, federated, virtual or remote
  ([deployment workflow](https://docs.jfrog.com/governance/docs/evidence-deployment-workflow)).

Entities, **Documented** on
[deployEvidenceByEntity](https://docs.jfrog.com/governance/reference/deployevidencebyentity.md):

- The types `artifact`, `package-version`, `application-version`, `release-bundle-version`
  and `build-version` are reserved. Each resolves to a lead file that already exists, and
  the signed subject digest is that file's `sha256`, as on the subject route.
- Any other type is a non-artifact entity. The service creates a placeholder for it under
  `<scope>-<type>-entity/.entities/…` when needed. The signed subject digest is
  `{"<type>":"<id>"}`. Its id holds only the characters `-_.A-Za-z0-9`.
- The scope is at most one of the query parameters `repo`, `project` and `application`.
  With none, the repository is `<type>-entity`.
- 404 means the entity repository or the lead artifact does not exist.

## Signed document

- **Documented:** `payloadType` is `application/vnd.in-toto+json`, and `payload` is the
  base64 of an in-toto statement whose `_type` starts with `https://in-toto.io/Statement/`
  ([evidence payload](https://docs.jfrog.com/governance/docs/evidence-payload)).
- **Client:** JFrog's own statement members, beside in-toto's `subject`, `predicateType`
  and `predicate`, are `createdAt` (Go layout `2006-01-02T15:04:05.000Z`), `createdBy`,
  `markdown`, `stage` and `attachments[{name,sha256,type}]`
  (`evidence/intoto/intoto_statement_v1.go`).
- **Client:** `providerId` is a query parameter of the create request, not a member of the
  statement.
- **Documented:** an attachment is stored beside the evidence file as
  `attachments/<document sha256>-<first 32 hex of the attachment's sha256>-<name>`
  ([create evidence using REST APIs](https://docs.jfrog.com/governance/docs/create-evidence-using-rest-apis)).
- **Documented:** the same page shows a create answer for predicate type
  `https://slsa.dev/provenance/v1`: `predicate_slug` `slsa-provenance`,
  `predicate_category` `Workflow` and the file name
  `slsa-provenance-1774941164937-b67ee5f4.json`. The `.evidence/<A>/<B>/` folders of its
  path agree with the capture. The document's `sha256` starts `8203f2f5`, so the eight
  hexadecimal characters of the name are not the start of it, and the `id` is none of the
  digests the page shows.
- **Documented**, and in conflict with the line above: the
  [CLI sample commands](https://docs.jfrog.com/governance/docs/create-evidence-cli-sample-commands)
  show `slsa-provenance-v1` and `PROVENANCE` for the same type, and JFrog's "Evidence
  OneModel GraphQL" guide shows the category `BUILD`. Only the REST page's values agree
  with its own file name, so the register follows that page.

## Body detection

**Documented** on [deployEvidence](https://docs.jfrog.com/governance/reference/deployevidence.md).
The service picks one of three shapes from the body itself:

- a DSSE envelope (`payload`, `payloadType`, `signatures`), with an optional `attachments`
  array of at most one entry;
- a Sigstore bundle, whose top-level `mediaType` starts with
  `application/vnd.dev.sigstore.bundle`. The bundle holds its own DSSE envelope;
- an OCI evidence bundle, with a top-level `type` of `oci.bundle`, which holds a DSSE
  envelope and a public key. JFrog publishes no schema for it.

## Keys and algorithms

- **Documented:** a signing key is RSA, EC or Ed25519
  ([create a key pair](https://docs.jfrog.com/governance/docs/create-a-key-pair-for-evidence)).
- **Documented:** RSA-PSS signatures, base64url signatures and Sigstore bundles are accepted
  ([2026-01-13 changelog](https://docs.jfrog.com/release-info/changelog/2026-01-13-apptrust-evidence-system-enhancements)).
- **Documented:** a signature's `keyid` is the alias of a trusted public key, compared with
  case. An RSA-PSS signature names itself by the `keyid` `<alias>;PS256`
  ([create evidence using REST APIs](https://docs.jfrog.com/governance/docs/create-evidence-using-rest-apis)).
- **Documented:** the signature is verified when the envelope includes a key id
  ([deployment workflow](https://docs.jfrog.com/governance/docs/evidence-deployment-workflow)).
- **Client:** `jf evd generate-key-pair` makes an ECDSA P-256 pair and posts the public half
  as `{"alias","key"}` to `POST /artifactory/api/security/keys/trusted`, accepting 200 or
  201. It exits 0 when the upload fails (`evidence/generate/generate_key_pair.go`;
  `github.com/jfrog/jfrog-client-go` at `45c51cfc`, `artifactory/services/trustedkeys.go`).
- **Client:** every `jf evd` command needs an access token. With a user name and password it stops
  with `evidence service does not support basic authentication` before it sends a request.
- **Client:** the same file reads each listed key's `kid`, `type`, `alias`, `fingerprint`
  and `issuedBy`, and its times as integers under `issued` and `expiry`. artifactweave serves
  `type`, and keeps sending the times as dates under `issued_on` and `valid_until` and the
  owner under `issued_by`, which the Terraform provider reads.

## Sigstore bundles

**Documented:** a Sigstore bundle is accepted as a body
([2026-01-13 changelog](https://docs.jfrog.com/release-info/changelog/2026-01-13-apptrust-evidence-system-enhancements)).
JFrog documents no rule for how the service checks one, so the rules here are artifactweave's
and follow the [Sigstore client specification](https://github.com/sigstore/sigstore-go/blob/main/docs/verification.md),
through `github.com/sigstore/sigstore-go`.

- The bundle's DSSE envelope has exactly one signature, as the library requires, and the
  envelope rules of this page apply to it. A bundle with a message signature is refused:
  evidence needs a statement.
- A bundle carries a certificate or names a key by a hint. A key-signed bundle with an
  empty hint is refused. One with a hint is judged by the trusted key whose alias is the
  hint, exactly as an envelope is by its `keyid` `[I]`: the envelope's own `keyid` is not
  read, and neither a trust root nor a signer rule plays a part. A server key pair of that
  name is no trusted key.
- A certificate-signed bundle is checked against the trust roots of
  `evidence.trusted_root_file`: one Sigstore trusted root document, or several with one on
  each line, as `gh attestation trusted-root` prints them. The file is read at start. The
  server fetches no root and makes no outbound call to check a signature.
- Each root is applied alone, in the file's order, and the first that verifies the bundle
  wins. A root that lists transparency logs demands an entry in one of them. A root that
  lists certificate transparency logs demands a certificate timestamp embedded in the
  certificate. Every root demands proof of the signing time, from a log's integrated time
  or a signed timestamp, and the certificate's validity is judged at that time: a signing
  certificate lives for minutes and has usually expired when the evidence is uploaded.
- The roots are not merged. Sigstore's public root lists logs, and the root of a private
  deployment may list only a timestamp authority. In a merged set a certificate of the
  first could pass with the weaker proof of the second.
- Verification returns the OIDC issuer and the subject alternative name of the certificate,
  and the SHA-256 of the root document that verified it. The verdict records all three, and
  only for a certificate that verified.
- A verified certificate proves who signed, not that the signer is trusted: anyone can get
  a certificate from a public authority. `evidence.trusted_signers` lists the trusted
  signers as rules, each a name, an issuer and either a subject or an RE2 expression that
  must match the whole subject. The first rule that matches, in the order they are
  written, is recorded with the verdict, and only then is the evidence `verified`
  ([DV-225](../implementation/deviations.md#security)).

| Bundle | `signature` | Reason | `verified` |
|---|---|---|---|
| Certificate-signed, no trust root file | `unchecked` | `no_trust_root` | false |
| The signature does not match the payload | `invalid` | `signature_mismatch` | false |
| The certificate, its log entry or its signing time fails every root | `invalid` | `certificate_untrusted` | false |
| A root verifies it, no rule matches the signer | `valid` | `signer_not_trusted` | false |
| A root verifies it, a rule matches | `valid` | none | true |

The verdict is decided at upload and kept: a restart with other rules or another root
changes no stored verdict, and evidence uploaded again is judged by the new trust.

## Permissions

**Documented**, in the 403 of each operation's reference page. Each is held on the subject's
repository path.

| Operation | Permissions |
|---|---|
| Create | Read and Annotate |
| Read | Read |
| Delete | Read and Delete |

The entity pages document a 403 without naming the permissions, and the pages for
`prepareEvidence`, `getEvidenceById` and `searchEvidence` document none.

## Client flow

All **Client**.

- Before an entity command or a revocation, `jf` reads `GET /evidence/api/v1/system/version`.
  It needs at least 7.1269.0 for the entity routes and 7.1695.0 for revocation. An answer
  that is not `major.minor.patch` counts as a development build and passes
  (`evidence/utils/evidence_version.go`). So artifactweave answers the captured Evidence
  version, never its own.
- `jf evd create` builds the statement, signs it and posts the envelope to
  `subject/<repository path>` or `entity/<type>/<id>`. It accepts 200 and 201. For a
  package it first asks `POST /artifactory/api/packagesSearch/leadFile` for the subject
  (`evidence/package.go`).
- `jf evd get` and `jf evd verify` read through `POST /onemodel/api/v1/graphql`, not the
  REST reads. `verify` needs an Evidence version of at least 7.125.0
  (`evidence/verify/verify_base.go`).
- `verify` checks an envelope against one key at a time and requires the envelope to hold
  exactly as many signatures as keys (`evidence/dsse/dsse.go`), so it cannot pass an
  envelope with two signatures against a single key.

## Artifactweave choices

The register of every point the sources do not settle, each **[I]** and listed on
[#216](https://github.com/weaveplatform/artifactweave/issues/216), and of the points a
source does settle, with its link. Later P23 tickets take these rules from here.

| Point | Rule | Source |
|---|---|---|
| Slug | `https://slsa.dev/provenance/v1` gives `slsa-provenance`. For every other `predicateType`: take its path segments, drop trailing version segments (`v1`, `1.0`) and take the last. Lower-case it, replace each run of characters outside `a-z0-9` with `-`, trim `-` and cut at 64. Nothing left gives `evidence` | The SLSA slug: [create evidence using REST APIs](https://docs.jfrog.com/governance/docs/create-evidence-using-rest-apis). The general rule: [I] |
| Category | `Workflow` for the slugs `promotion`, as captured, and `slsa-provenance`. Empty for every type no source maps | `slsa-provenance`: [create evidence using REST APIs](https://docs.jfrog.com/governance/docs/create-evidence-using-rest-apis). Empty otherwise: [I] |
| Id | SHA-256, in hexadecimal, of `<repository>:<path of the document>`. 7.x's id is 64 hexadecimal characters that no documented digest gives | [I] |
| File name | `<slug>-<millis>-<8 hex>.json`. `<millis>` is the upload time. `<8 hex>` is the start of the document's own SHA-256, which 7.x's is not | [I] |
| Entity shard (R2) | The first two hexadecimal characters of the SHA-256 of the entity id | [I] |
| Entity digest | The subject SHA-256 of a non-artifact entity is the SHA-256 of its id | [I] |
| Entity statement | The statement's subject digest is exactly `{"<type>":"<id>"}`. [EVD-06](https://github.com/weaveplatform/artifactweave/issues/2774) and [LIFE-02](https://github.com/weaveplatform/artifactweave/issues/2784) both check it so | [deployEvidenceByEntity](https://docs.jfrog.com/governance/reference/deployevidencebyentity.md) |
| Entity repository (R2) | Not created on first use: a create in a repository that does not exist answers 404, as the captured `prepare` does. Only the placeholder inside it is created | [deployEvidenceByEntity](https://docs.jfrog.com/governance/reference/deployevidencebyentity.md) |
| 409 (R6) | A byte-identical, unrevoked document already exists for the same subject. A revoked one posted again is reactivated under its id | Reactivation: [deleteEvidence](https://docs.jfrog.com/governance/reference/deleteevidence.md). What counts as existing: [I] |
| OCI bundle | 400: the format is not published | [I] |
| Unknown envelope members | Ignored | [I] |
| Several signatures | One that verifies is enough | [I] |
| Create: server-owned fields | `created_by` is the caller and `created_at` the server's clock. The statement's `createdBy` and `createdAt` are claims, kept in the document and not in the record | [I] |
| Create: subject type | `build` for a file in a build-info repository, judged in the build section of a permission; `entity` for an entity's placeholder; `package`, with the name and version, for the lead file of exactly one package version; `artifact` for every other file. The package index says which versions a file belongs to. Types it keeps no file links for (generic, cargo, composer, bazelmodules) are `package` only when the create names the `package-version`, and `artifact` through the file's own route | [I] |
| Create: not a file | 400 `<repo>/<path> is not a file evidence can be attached to` for a folder and a path inside `.evidence` | [I] |
| Create: virtual repository | The first member that holds the file is asked for the permission and stores the evidence. A file no member holds and one the caller may not read both answer 404 `File not found: <virtual>/<path>`; Read without Annotate answers 403; a remote member holds the files in its cache | The 404's text: captured for `prepare`. The rest: [I] |
| Create: refusals | 403 `Forbidden` before the file is looked up in a local or federated repository; 401 for the anonymous user. 403 `Evidence cannot be changed on an edge node` on an edge node, before anything else | [I] |
| Create: digest | 400 when the statement's `sha256` is not the file's, also when the file is overwritten while the request runs. A subject replaced by another file each of the three times the create reads it answers 409 | [I] |
| Create: 412 and 413 | 412 is never answered: attachments are always supported. 413 for a body over 16 MiB (R18) | Statuses: [deployEvidence](https://docs.jfrog.com/governance/reference/deployevidence). Limit: [I] |
| Create: file name taken | Two different documents with the same millisecond and the same first 8 hexadecimal characters: the later one is named with the next free millisecond. Its `created_at` is not changed | [I] |
| Attachment path | `attachments/<sha256>-<first 32 hex of it>-<file name>`. JFrog's example has this form and does not say what its 64 characters are; here they are the attachment's SHA-256, so a path names one content, and two documents of a subject that bring the same file share it | Form: [create evidence using REST APIs](https://docs.jfrog.com/governance/docs/create-evidence-using-rest-apis). The 64: [I] |
| Attachment name and type | Those of the statement's entry with the attachment's digest. A statement that lists attachments and none with that digest is 400. A statement that lists none gives the source file's name and no type. A statement that lists attachments while the request brings none is stored without them | [I] |
| Attachment refusals | One 400 text for a file that does not exist, one the caller may not read and one with another digest, so the answer discloses nothing about a file. More than one attachment is 400 | [I] |
| Verdict of several failing signatures | The reason and alias of the one that came furthest: `signature_mismatch`, then `unsupported_key`, `unknown_key`, `no_key_id`; the first in the document on a tie. An OpenPGP trusted key is `unsupported_key` | [I] |
| Bundle verdict | The table of [Sigstore bundles](#sigstore-bundles). `signing_key.alias` is the hint of a key-signed bundle and empty for a certificate-signed one. A record stored before signer rules existed keeps its reason `bundle_unchecked` and reads as unverified | [I] |
| Evidence file properties | `evidence.subject` (the subject's path), `evidence.record` and `evidence.verdict` (JSON) on the evidence file, and `evidence.subject` on an attachment: the facts the record is rebuilt from. `evidence.revocation` (JSON: who and when) is written by a revocation and removed by a reactivation, which also rewrites `evidence.verdict`; a record rebuilt from the file is revoked when the file carries it. No client writes them | [I] |
| Read by subject: no file | 200 with an empty list for a readable path with no file or a folder, for a file a remote repository has not cached, and for a virtual repository when no member holds the file or the caller may not read it there. 403 without Read on the path in a local, federated or remote repository, whether or not a file is there | The empty list: captured. The rest: [I] |
| Read by subject: path | A path that is no repository key and path is 400. `include_revoked` that is no boolean is 400 | [I] |
| Search: `path` and `name` | `path` is the subject's folder and matches the files directly in it; empty, `/` and `.` are the repository's root. `name` is the subject's file name in any folder. Each narrows the search alone, and both together name one file. `sha256` is compared in lower case | Parameters: [searchEvidence](https://docs.jfrog.com/governance/reference/searchevidence). Their meaning: [I] |
| Search: `limit` and `offset` | `limit` defaults to 100, which 0 also means, and is capped at 1000. `offset` counts the records the caller is shown. A negative value is 400 `limit and offset cannot be negative`; one that is no number is 400 | [I] |
| Search: next page | A `Link` header with `rel="next"`, sent only while a record the caller is shown follows; it repeats the query with `offset` moved. 7.x sends none. The body carries no total | Decision 0043; [I] |
| Search: order | Newest first, then by id | [I] |
| Search: repository | A repository that does not exist answers an empty list, as captured, and so does a virtual one, which holds no evidence records of its own. A remote repository's records are found under its key and under its cache's (`<key>-cache`). The search checks no permission on the repository: a caller sees the records whose subjects they may read, which may be none | The unknown repository: captured. The rest: [I] |
| Search and read by id: anonymous | Served to the anonymous user while anonymous access is on, with what that user may read; 401 without credentials otherwise | [I] |
| Read by id: 404 | `evidence not found: <id>` for an id that names no record, a record whose subject the caller may not read, a revoked one without `include_revoked=true`, and one about content its subject no longer holds: the answer does not say which. An id over 64 characters is 400 | The text: captured for an unknown id. The other cases: [I] |
| Read by id: `subject` | `name` and `version` are a build's name and number, read from the path of its document, or the package and version the record was stored with, else those of the one package version the package index links the file to. An entity keeps both empty. A file of no package version, or of several, keeps both empty, and so does every list | Filled by id and empty in lists: captured. Where they come from: [I] |
| `include` | A comma-separated list of `predicates` and `signatures`, on the search, the read by id and the read by subject. Any other value is 400 `include takes predicates and signatures`. A record whose file is gone is returned without the members | Values: [searchEvidence](https://docs.jfrog.com/governance/reference/searchevidence). The refusal and the missing file: [I] |
| `signatures` | Each signature of the document's envelope, a bundle's from the envelope inside it, with `sig` in standard base64 with padding | [I] |
| Overwritten content (ruling 62) | Decided when a record is read: it is shown only while the file at the subject's path has the record's subject digest. Nothing is stored to hide it, so it shows again the moment the same content is back | [I] |
| Copy and move: id | Evidence copied or moved with its subject is a new file at the new path, so its id, the SHA-256 of `<repository>:<path of the document>`, changes; the old id of moved evidence answers 404. Creator, creation time, verdict, revocation and attachment are the file's, unchanged (R17). A restore to the path the file was deleted from returns the same id | [I] |
| Copy and move: what goes | A copy takes the evidence of the content copied and leaves evidence of earlier content at the source; a move takes all of it (ruling 62). The files are written with the subject, in its transaction, and the index follows from an internal event (R14): between the two a read hides what is gone by the subject's current digest. A different file already at an evidence file's target path fails the whole operation with 409; the same bytes there are kept | [I] |
| Copy and move: rights and counts | The right to copy, move, delete or restore the subject covers its evidence: nothing is asked on a path below `.evidence`. Evidence is in no count an operation reports, asks no worker or format hook, and appears in no webhook or worker event | [I] |
| Copy and move: `.evidence` as a source | A copy, a move or a trash restore that names a path below `.evidence` is 403, as a write there is: evidence travels with its subject and never alone. [FND-03](https://github.com/weaveplatform/artifactweave/issues/2763) had allowed the copy as a read | [I] |
| Trash can (ruling 63) | A deleted file's evidence gets trash entries with the file's deletion time and user, and is restored and purged with that deletion of the file: of two deletions of a path, a restore returns the evidence of the one it restores. Only files get entries, not their folders. Evidence in the trash can whose file is not there is purged by a clean or empty that selects it | [I] |
| Docker tag overwrite | A push of another image to a tag is an overwrite of each file the tag held (ruling 62): the evidence about the replaced manifest and layers stays and is hidden, and shows again when the same image is pushed back. With Tag Retention at 2 or more the retained version has a copy of it, as evidence about its own files, whether the tag folder moved to the digest folder or that folder was already there | [I] |
| Evidence of files that are gone | A delete or a move of a folder takes the evidence about every path at or below it, also where no file is: a later push need not write the paths the image before it had. The match is by whole path segments, so `app/1` never takes `app/10`. It is trashed with the folder's time and user, a restore of the folder returns it, and a clean of the path purges it. A move takes it only when the whole folder went | [I] |
| Format clean-up | A file its package format removes itself takes its evidence with it, for good and with no trash entry, as the file goes. In a remote repository's cache the evidence stays, as for every removal the cache makes on its own | [I] |
| Remote repository: subject (decision 71) | The subject is the file in the cache, named by `<key>` or `<key>-cache`; records, paths and ids use `<key>`, and Read, Annotate and Delete are asked on the remote repository. Nothing is fetched for evidence: a file that is not cached is 404 on a create, an empty list on a read and no subject for a prepare, and the client downloads it first. A virtual repository resolves to its local and federated members first and then to the caches of its remote ones | Remote subjects: [evidence deployment workflow](https://docs.jfrog.com/governance/docs/evidence-deployment-workflow), from 7.160.1. The rest: [I] |
| Remote repository: storage | Evidence files are items of the cache below `.evidence/`, with no retrieval entry. The folder is the server's there as in a local repository: a client's write below it is 403, and searches, AQL and lead files pass it over | [I] |
| Remote repository: the upstream's `.evidence` | Never read. A download below `.evidence/` is answered from the cache or is 404, under either key and through a virtual repository, without a request to the upstream and without revalidation, also when the upstream is an Artifactory with evidence of its own. Pull replication neither fetches a path below `.evidence/` nor removes one. A remote repository passes no upstream evidence on | [I] |
| Remote repository: evidence outlives the cache (R16) | Expiry, zap, the unused clean-up, a unique snapshot clean-up, a format's own removal, a refetch of other content and pull replication's removals remove no evidence: it is hidden, because the content it is about is gone or different, and shows again under the same id with the same verdict when the same content is cached again. The unused clean-up passes evidence files over, which by age would always be unused | [I] |
| Remote repository: client deletion (R16) | A client's deletion of a cached file or folder removes the evidence about every path it names, hidden evidence included, at once: a cache has no trash can. A deletion of a path whose file was evicted removes the evidence about it and answers 204, since the path is the only name that evidence has; a path with no file and no evidence stays 404. Deleting the repository removes everything | [I] |
| Remote repository: copy | A copy of a cached file to a local or federated repository takes the evidence of the content copied, as between local repositories. A move out of a cache is refused, as before | [I] |
| Archive | Evidence is archived, restored and expired with its subject and is in no count, archive search or restore selection; restored elsewhere it has new ids, as after a move. A run's reported size excludes evidence | Run size: the ticket's reading of the 7.x guide, not captured. The rest: [I] |
| Entity placement | Evidence about an entity is indexed only at `.entities/<type>/<shard>/<id>` of that type and id, and evidence about a file never below `.entities/`. Copied or moved anywhere else it stays a file and is on no read; moved back, it is indexed again | [I] |
| Entity scope | A record's project or application scope holds only in the repository `<scope>-<type>-entity`; in any other repository the rebuilt record has none. An unscoped entity's repository is `<type>-entity` | The two names: [deployEvidenceByEntity](https://docs.jfrog.com/governance/reference/deployevidencebyentity.md). Dropping the scope elsewhere: [I] |
| Entity: type and id | A free type has 1 to 64 of the characters `-_.A-Za-z0-9`, an id one or more; neither is `.` or `..`. `sha256` is refused as a type, because its statement would read as one about a file. Anything else is 400 | Characters of the id: [deployEvidenceByEntity](https://docs.jfrog.com/governance/reference/deployevidencebyentity.md). The rest: [I] |
| Entity: scope | More than one of `repo`, `project` and `application` is 400. `artifact` and `package-version` need `repo`; `build-version` takes `project` or none | At most one: [deployEvidenceByEntity](https://docs.jfrog.com/governance/reference/deployevidencebyentity.md). The rest: [I] |
| Entity: repository | Local or federated; a free entity in a remote or virtual repository is 400. One that does not exist is 404 `Repository <key> not found` on every route, before the permission | 404: [deployEvidenceByEntity](https://docs.jfrog.com/governance/reference/deployevidencebyentity.md). The rest: [I] |
| Entity: permissions | Those of the subject route on the placeholder's path, or on the file a reserved type names: Read and Annotate to create, Read to read, Read and Delete to revoke. The placeholder is stored with the create, in its transaction, and needs no Deploy | [I] |
| Entity: overwritten placeholder | `.entities/` is an ordinary folder, so a client with the rights may overwrite the file. While it does not hold the id, a create and a prepare answer 409 naming the file, and the reads show nothing; after a deletion the next create stores it again | [I] |
| Entity: by the placeholder's path | The subject route attaches evidence to a stored placeholder as evidence about the entity, with the entity's statement. The record has no project or application, which only the entity route knows. A file below `.entities/` that is no placeholder is 400 | [I] |
| Entity: `package-version` and `build-version` ids | `<name>/versions/<version>`, split at the last `/versions/`; `<name>/<number>` or `<name>/<number>/<timestamp>`, where the last segment is a timestamp when it is ten or more digits and two segments precede it. Without a timestamp the latest run is meant | [I] |
| Entity: package or build without a file | One that does not exist and one the caller may not read are answered alike: an empty list on a read, 404 `subject not found` on a create and a prepare, 403 on a revocation | [I] |
| Entity: revocation path | The last segment is always the evidence file's name; every one between it and the type is the id | [I] |
| Federated repository: what is sent | The evidence and attachment files with their properties, without `evidence.verdict`; a change to that property alone is not sent. A member applies them without format hooks or artifact and property events and publishes the index's own event | Evidence reaches every member: [evidence propagation to federation members](https://docs.jfrog.com/release-info/changelog/2025-08-29-artifactory-evidence-propagation-to-federation-membe). The rest: [I] |
| Federated repository: the verdict | Each member decides it with its own trusted keys, trust root and signer rules when the document arrives, and never again (decisions 64 and 72): a verdict in a member's change is ignored, and the member's own stays through later changes of the file. `DecidedAt` is the member's time; the creator, provider and creation time are the sender's (ruling R13). Until it is decided no read returns the evidence | Verified only where the public key exists: the same changelog entry. The rest: [I] |
| Federated repository: a verdict the member holds | A document without a verdict takes the verdict of a record the member holds with the same document SHA-256 and subject SHA-256, so a copy or a move on another member decides nothing again (ruling R17). The new place is tested against the type, entity type and id of the record held, not against what the file claims; where the test fails the file has no record. A file that gives another predicate type, stage or attachment than that record is judged instead | [I] |
| Federated repository: judging | Otherwise a job of kind `evidence.judge` reads the document, checks that its statement names the content of the folder it lies in (an entity's `{"<type>":"<id>"}` below `.entities/`, the folder's SHA-256 elsewhere, never a claimed entity outside `.entities/`) and that the file's predicate type, stage and attachments are the statement's, judges it and writes the verdict and the record in one transaction. A file that is gone ends the job; one that has a verdict only has its record made to agree; one that is not the evidence it claims to be gets no record and one log line naming its path; a read or store failure is retried and then parked | [I] |
| Federated repository: revocation | Travels as the file's `evidence.revocation`. A cleared revocation means the document was uploaded again: the member judges it again with its trust of that moment, and the record stays revoked until it has | Revocation reaches the members from 7.181.0: the same changelog entry. The rest: [I] |
| Federated repository: restore on another member | Arrives as a new file. A member whose own record went with the deletion and that holds no other record of the document judges it again; the member that restores its own trashed copy keeps its verdict | [I] |
| Federated repository: a missed move | An exception to ruling R17. A member that missed a move and learns of it from a full synchronisation may judge the evidence of the moved file again and not reuse the verdict it held. The first walk applies the old path's tombstone as a deletion, which puts the evidence about that path into the trash can with its file, so that a restore of the file returns both, and the member's record of it goes too. The evidence at the new path arrives in the second walk and finds no record to take a verdict from, unless the member holds another record of the same document about the same content. Leaving the old evidence until then would leave it out of the file's trash entry. A normal run past the tombstone's retention keeps the old file with its evidence, and a forced one discards the file and leaves the evidence until the last walk: both reuse the verdict | [I] |
| Federated repository: evidence that stays | A removal that left its evidence in place, a push over a Docker tag, is sent and stamped as such, and a member that repeats it, from the stream or from a full sync, leaves the evidence too | [I] |
| Federated repository: order | Subjects before their evidence and a move's new files before its removed ones in the stream; three walks in a full sync, evidence the sender holds before evidence it does not ([decision 0022](decisions/0022-federated-repositories.md)) | [I] |
| Pull replication | Lists no path of the peer's evidence folder, before the page limit is counted, and fetches none (ruling R1) | [I] |
| Revoke: selector | The first segment is the repository key, the last the evidence file's name and what lies between the subject's path. Fewer than three segments is 400 `the selector is not a repository key, a subject path and an evidence file name` | Form: [deleteEvidence](https://docs.jfrog.com/governance/reference/deleteevidence.md). The refusal: [I] |
| Revoke: what is revoked | Every active record with that file name among the evidence of the path, whatever content it is about: evidence of overwritten content too, or it would come back active with that content. A record whose evidence file is gone is revoked without the property | [I] |
| Revoke: refusals | 404 for an unknown repository, before the permission; then 403 `Forbidden` without Read and Delete on the subject's path, 401 for the anonymous user, the same whether or not the file or the evidence exists. A remote repository is judged as a local one, under its key or its cache's. A build's document is judged in the build section. 403 `Evidence cannot be changed on an edge node` before anything else | Permissions: [deleteEvidence](https://docs.jfrog.com/governance/reference/deleteevidence.md). The rest: [I] |
| Revoke: virtual repository | The first member that holds a file at the path is asked for the permission and its records are revoked. A path no member holds a file at answers 403, for every caller: a 404 would tell a caller without rights which paths hold files; a remote member holds the files in its cache | [I] |
| Revoke: 503 | `REVOCATION_NOT_PROPAGATED` with the message `The revocation was not stored; try again.` and `Retry-After: 1`, for every failure inside the transaction that is not a refusal. Nothing is changed. A failure before the transaction, reading the repository or the permission, is a 500 | Code and status: [deleteEvidence](https://docs.jfrog.com/governance/reference/deleteevidence.md). Message, header and scope: [I] |
| Revoke: repeated | Evidence already revoked keeps the user and time of its first revocation, also when two revocations run at once: the file's property is written from the stored record | [I] |
| Revoked record in a read | `revoked: true`, `revoked_at` and `revoked_by`, only on a revoked record; `verified` stays what the last upload decided | Members: [searchEvidence](https://docs.jfrog.com/governance/reference/searchevidence). Absent on active evidence, and `verified`: [I] |
| Reactivation | The record keeps its id, file, `created_at`, `created_by`, provider and attachment; only the revocation is cleared and the verdict replaced by this upload's (R6). The caller needs what a create needs. The request's attachment is not read when the subject already holds the document, active or revoked: a client deletes the source after its first upload, so an active duplicate answers 409 and a revoked one 201 without it | Reactivation: [deleteEvidence](https://docs.jfrog.com/governance/reference/deleteevidence.md). What is kept and the attachment: [I] |
| Reactivation: the document changed under it | The revoked or active copy that the create found is looked for again under the subject's lock. Gone by then, the create answers 409 `The subject changed during the request; send it again` | [I] |
| Prepare: validator lines | One line for each missing member, joined by a line feed, in the order `Predicate`, `PredicateType`, then the subject's members as the reference lists them. Tags: `required`, `oneof` for an unknown `subject_type`, `required_if` for a member the subject type needs. A `predicate` of `null` is a missing one. Only the `oneof` line was captured | Line and `oneof`: captured. The rest: [I] |
| Prepare: later subjects | `application_version` 400 `Application version subjects are not supported yet (planned for P25)`; the entity type `application-version` answers the same. Decided after the missing members, before any lookup or permission | R5; the texts: [I] |
| Prepare: entity | A reserved type is prepared as its file: the statement names the `sha256` and `post_url` is the file's route. A free entity's placeholder need not exist. Its repository must, and a caller without Read on the placeholder's path is answered as if it did not: 404 `Repository <key> not found`. A placeholder that holds anything but the id is 409, since the create would be. An `artifact` whose `repo_path` is a placeholder gets the entity's statement | Text of the 404: captured. The rest: [I] |
| Prepare: artifact not found | One 404 `File not found: <repo>/<path>`, with the path as sent, for a file that does not exist, an unknown repository, a folder, a path below `.evidence`, a file a remote repository has not cached and a file the caller may not read. Through a virtual repository the first member that holds the file is the subject, a remote member by its cache | Text: captured. The cases it covers: [I] |
| Prepare: package and build not found | One 404 `subject not found` for a build, a number, a start time or a project that names no run, and for a package version without a lead file: unknown repository, package or version, a type without lead files. The same answer when the caller may not read the file. A lead a remote repository's cache holds is a subject as any other | Text for a build: captured. For a package, and the cases: [I] |
| Prepare: permission | Read on the file that stands for the subject, in the build section for a build's document. Annotate is not asked: the create that follows asks it. A file the caller may not read is answered byte for byte as one that does not exist. The anonymous user is served while anonymous access is on, like any user | [I] |
| Prepare: build number and time | `build_number` is the published number; `LATEST` is no alias. Without `build_timestamp` the most recently started run with the number that the caller may read. With it, the run started in that second for up to ten digits and at that millisecond for more; anything but digits is 400 `build_timestamp is not a number of seconds or milliseconds` | "Numeric only" and the ten-digit example: [prepareEvidence](https://docs.jfrog.com/governance/reference/prepareevidence.md). The rest: [I] |
| Prepare: statement | `_type` `https://in-toto.io/Statement/v1`; one subject with `digest.sha256` and no `name`; `predicateType` and `predicate` as sent, without insignificant white space and without HTML escaping; `createdAt` the server's time in jf's layout; `createdBy` the caller; `markdown` as sent; `attachments[{name,sha256}]`. No `stage`. The statement must pass the create's own reading, so a `predicate` that is no JSON object, a `predicate_type` that is not ASCII and a repeated member are 400 with the create's text | Members: `evidence/intoto/intoto_statement_v1.go`. The choices: [I] |
| Prepare: `post_url` | Root-relative: `/evidence/api/v1/subject/<repository>/<path>` of the repository that stores the file, never a virtual one, each segment percent-encoded, with `?providerId=<provider_id>` when the request names a provider | The package's `post_url` names its lead file: captured. The rest: [I] |
| Prepare: attachments | At most one, or 400 `the request has more than one attachment`. `sha256` may be left out; the answer and the statement carry the file's. One 400 `the attachment is not a file the caller can read with the sha256 the request gives` for a file that does not exist, one the caller may not read and one with another digest, as on a create | [I] |
| Prepare: `include_pae` | `true` adds `pre_authentication_encoding`, the standard base64 of the DSSE pre-authentication encoding of the payload and `application/vnd.in-toto+json`. `false` or absent leaves the member out. Any other value is 400 `include_pae is not a boolean` | Parameter and member: [prepareEvidence](https://docs.jfrog.com/governance/reference/prepareevidence.md). Encoding and refusal: [I] |
| Prepare: edge node | Served: it stores nothing. The create that follows is refused there | [I] |
| Prepare: `subject_sha256` | Compared without regard to case, after the permission: a caller without Read gets the 404 whatever digest it sends | [I] |
| `config/` without credentials | 401, with anonymous access on or off. Only the answer without credentials was captured | [I] |
| Trusted key fingerprint | For a PEM key (RSA, ECDSA, Ed25519): the SHA-256, in hexadecimal, of its DER SubjectPublicKeyInfo. 7.x's was hidden by the licence | [I] |
| Trusted key `type` | `GPG`, `RSA`, `ECDSA` or `Ed25519`, the spellings of the key pair API. 7.x's values were hidden by the licence; only the member name is known | Member: `jfrog-client-go` `artifactory/services/trustedkeys.go`. Values: [I] |
| Trusted key kinds | One PEM `PUBLIC KEY` that is RSA, ECDSA on P-256, P-384 or P-521, or Ed25519, or one OpenPGP key. A certificate, another curve and several keys are refused | Types: [create a key pair](https://docs.jfrog.com/governance/docs/create-a-key-pair-for-evidence). Curves and refusals: [I] |
| Bundle signatures | A bundle's envelope has exactly one signature | [I], with the Sigstore library |
| Bundle trust roots | Applied one at a time in file order, never merged. A root with no certificate authority, or with neither a transparency log nor a timestamp authority, refuses the start | [I] |
| Root digest | The SHA-256, in hexadecimal, of the root document as written in the file, without surrounding white space | [I] |
| Lead file: several candidates | The bytewise smallest path the caller may read. A type whose cleanup takes a single lead keeps that one, and a version folder of a generic repository with several files gives the first | [I] |
| Lead file: `bazelmodules` | The version's `MODULE.bazel` | [I] |
| Lead file: error bodies | `{"errors":[{"status":…,"message":"…"}]}`. Only the status and the message were captured. An empty or missing field answers 400 | [I] |
| Lead file: 501 | Decided from `package_type`, in any case, before the repository is looked up | [I] |
| Lead file: 404 | The one answer for an unknown repository, package or version, a `package_type` that is not the repository's, `releasebundles`, `buildinfo` and `distribution`, and a lead the caller may not read | [I] |
| Lead file: virtual repository | The members of its package type (or of the Maven or OCI group it shares) in download order. One without a lead the caller may read is passed over, and the answer names the member | [I] |
| Lead file: remote repository | From the cache alone, asked for under `<key>` or `<key>-cache`. The answer names `<key>` | [I] |
| Lead file: names | A PyPI name is found in any spelling PEP 503 takes for the same project, and a NuGet id in any case. Every other type's name is compared with the package index exactly, and so is every version | [I] |
| GraphQL: schema | The types above, and those of [release bundles](47-release-lifecycle.md#graphql). `Query` has the fields `evidence` and `releaseBundleVersion`, there is no mutation, and the fields of the other services come with P25 and P26 | [I] |
| GraphQL: who may ask | Any user. The anonymous user is answered 401 even while anonymous access is on: the reference asks for "any authenticated principal" | [I] |
| GraphQL: `totalCount` | The matching evidence the caller may read, as the list shows it. JFrog documents a count that includes what the caller cannot read, which would disclose that it exists ([DV-226](../implementation/deviations.md)) | [I] |
| GraphQL: subject scope | A file or `artifact` and a `package-version` need `repositoryKey` and take no other scope; a `build-version` and a `release-bundle-version` take `projectKey` or none; any other type takes at most one of the three keys. The message for a missing `repositoryKey` names the type: `repositoryKey must be provided for a package-version subject`. Another scope, and an `entityId` without an `entityType`, are refused. `application-version` is refused naming P25. The texts that refuse a scope or an id of a `release-bundle-version` are captured on JFrog 7.184.0: another scope, `use project= (or omit for default); repo and application are not allowed for entity type "release-bundle-version"`; an empty `entityId`, `entity id must not be empty`; one that is not two segments, `release-bundle-version entity id must be {name}/{version}`; and a caller without Read on the version, `subject not found` with `data` null, whether or not it exists | [I] |
| GraphQL: entity types | With an `entityId`, a reserved type selects the evidence of the file the id names, whichever route created it, and nothing when it names none or is malformed. Without one, `artifact` selects the evidence of every artifact and package file in the repository, `package-version` that stored as a package's, `build-version` that of every build of the project, or of the default one, and `release-bundle-version` that of every version of the project, or of the global repository. A free type is compared with the record: `projectKey` and `applicationKey` find only evidence created under that scope, not through `repo` or the placeholder's path, and without a key every repository is searched, while the REST route then means `<type>-entity` | [I] |
| GraphQL: subject filters | An absent `path` is any folder; an empty one and `.` are the root. An empty string in any other filter is no filter. A `Sha256` that is not 64 lower-case hexadecimal characters, a `Date` without a time zone and a NUL character are refused | [I] |
| GraphQL: `getEvidence` | `path` is the subject's full path in the repository, `name` the evidence file's name and `sha256` that file's digest. It and `getEvidenceById` answer `null` for evidence that does not exist and for evidence the caller may not read, alike | [I] |
| GraphQL: paging | `hasPreviousPage` is true when `after` was given. `startCursor` and `endCursor` are the cursors of the page's first and last edge, `null` on an empty page. A cursor of another order is refused with `after is not a cursor of this list` | [I] |
| GraphQL: `evidenceConnection` | The evidence about the same content at the same path. Refused inside another `evidenceConnection`, since it costs one search for each record. `createdBefore` includes the whole millisecond it names, because a `Date` is answered to the millisecond | [I] |
| GraphQL: `signingKey` | `null` when the document names no key. `publicKey` is the trusted key now stored under the alias, and `null` when there is none or when another key than the one that verified the evidence is there now: `jf` then falls back to `verified` instead of failing against the wrong key. A server key pair is never looked up | [I] |
| GraphQL: empty values | A value the record does not hold is `null`, except `subject.path`, which is empty at the root. `entityType` and `entityId` are `null` for a file. `systemEvidence` is always `false` | [I] |
| GraphQL: errors | Every refusal has `extensions.code` `DOWNSTREAM_SERVICE_ERROR` and `extensions.serviceName` `jfevd`, whatever was wrong, as captured on JFrog 7.184.0. A fault answers `internal error` with the same `serviceName` and no code, and its cause is only logged [I]. An unknown field's error carries `locations` and no `path`, which 7.x also sends [I] | **Captured** |
| GraphQL: limits | A body of 1 MiB, a query of 64 KiB, fifteen fields deep, with 500 selections once fragments are expanded, and 250 reads in one request: searches, counts, reads by id and those of [release bundles](47-release-lifecycle.md#artifactweave-choices). A body over its limit is 413; a query over one of the others is a GraphQL error | [I] |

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
