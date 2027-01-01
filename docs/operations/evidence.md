# Evidence

This guide shows an operator how to decide whose signatures artifactweave trusts, how to
attach evidence to a file, a package, a build or an entity and check it, and what happens
to evidence when its subject is copied, moved, deleted or replicated.

## What it is

Evidence is a signed statement about one subject, such as "this build passed its tests".
A client signs the statement and uploads it. artifactweave stores it beside the subject,
decides once whether the signature is one you trust, and answers that as `verified`.

- The API is under `<base>/evidence/api/v1`. `<base>` is the public address of
  artifactweave, such as `https://artifacts.example.com`.
- Evidence is always on. It has no enable switch and no licence tier.
- It has two settings, `evidence.trusted_root_file` and `evidence.trusted_signers`, both
  for Sigstore bundles.
- A subject is a file. A package version stands for its lead file, a build for its
  build-info document, and a release bundle v2 version for its signed statement,
  `release-bundle.json.evd`. An entity that is no file, such as a Git commit, gets a small
  placeholder file.
- Evidence files live in the folder `.evidence/` at the root of the subject's repository.
  That folder is the server's: a client's write there answers 403.

The contract, with the source of each answer, is in
[research 46](../research/46-evidence.md).

## Setting up trust

There are two ways to `verified: true`, and no third.

### Trusted keys

Evidence signed with a key is verified when a trusted key has the alias that the
signature names, and the signature is that key's. Only an administrator can add one. A
change needs no restart, and applies to evidence uploaded after it.

`jf` makes an ECDSA P-256 pair and uploads the public half:

```sh
jf evd generate-key-pair --key-alias evidence-signer --upload-public-key=true \
  --key-file-path keys --key-file-name evidence
```

`jf` exits 0 even when the upload fails, so check that
`GET <base>/artifactory/api/security/keys/trusted` lists the key. To upload a key you
made yourself, post its PEM text. The answer is 201 with the key's `kid`, `fingerprint`
and `type`:

```sh
curl -X POST "<base>/artifactory/api/security/keys/trusted" \
  -H "Authorization: Bearer <administrator token>" \
  -H "Content-Type: application/json" \
  -d '{"alias":"evidence-signer","key":"<PEM public key>"}'
```

The key is one PEM `PUBLIC KEY`: RSA, ECDSA on P-256, P-384 or P-521, or Ed25519.
`DELETE .../keys/trusted/<kid>` removes it. A key pair the server holds for signing
(`/artifactory/api/security/keypair`) is not a trusted key, whatever its name.

### Sigstore trust roots and signers

A Sigstore bundle signed with a certificate is verified when both of these hold:

1. A root in `evidence.trusted_root_file` verifies the certificate, its log entry and its
   signing time.
2. A rule in `evidence.trusted_signers` matches who signed. A certificate proves who
   signed, not that you trust them: anyone can get one from a public authority.

```yaml
evidence:
  trusted_root_file: /etc/artifactweave/trusted-roots.jsonl
  trusted_signers:
    - name: release
      issuer: https://oidc.example.com
      subject: https://git.example.com/acme/app/.github/workflows/release.yml@refs/heads/main
    - name: release-tags
      issuer: https://oidc.example.com
      subject_regexp: https://git\.example\.com/acme/app/\.github/workflows/release\.yml@refs/tags/v.*
```

- The file holds one Sigstore trusted root document, or several with one on each line,
  as `gh attestation trusted-root` prints them. Each root is tried alone, in the file's
  order, so the public Sigstore root and a private one can share the file.
- A rule has a `name`, an `issuer`, and either `subject` or `subject_regexp`. The issuer
  and `subject` are compared exactly. `subject_regexp` is an RE2 expression that must
  match the whole subject. The first rule that matches is recorded with the verdict.
- Write the narrowest rule that works. `subject_regexp: .*` trusts every signer the
  issuer knows.
- Both settings are read at start. A change needs a restart, and changes no evidence
  already stored. They have no REST route.
- The server makes no outbound call to check a signature and never fetches a root. To
  refresh a root, replace the file and restart.
- A file that is missing, empty or invalid stops the start, and so does a bad rule, or
  any rule while `evidence.trusted_root_file` is empty. The error names the key.

Flags, environment variables and every refusal are in the
[configuration reference](configuration-reference.md#application-configuration-keys).

## Creating evidence

The caller needs Read and Annotate on the subject. Every `jf evd` command needs an
access token: `jf` refuses a password before it sends anything.

```sh
jf config add example --url <base> --artifactory-url <base>/artifactory \
  --access-token <token> --interactive=false
jf evd create --predicate predicate.json \
  --predicate-type https://example.com/approval/v1 \
  --subject-repo-path example-local/libs/app/app.txt \
  --key keys/evidence.key --key-alias evidence-signer
```

Replace `--subject-repo-path` to name another kind of subject:

| Subject | Flags |
|---|---|
| Package version | `--package-name <name> --package-version <version> --package-repo-name <repo>` |
| Build | `--build-name <name> --build-number <number>` |
| Release bundle version | `--release-bundle <name> --release-bundle-version <version>` |
| Entity | `--entity-type gitCommit --entity-id <id>` |

- Add `--attach-artifactory-path <repo>/<path>` to attach one stored file. It is copied,
  so it outlives the file it came from.
- Upload a Sigstore bundle with `--sigstore-bundle bundle.sigstore.json` in place of the
  predicate and key flags.
- An entity's placeholder is stored in a repository named `<type>-entity`, or
  `<project>-<type>-entity` with a project. Create that repository first: a create in a
  repository that does not exist answers 404.

Over REST, ask the server for the statement, sign it, and post the envelope:

```sh
curl -X POST "<base>/evidence/api/v1/evidence/prepare?include_pae=true" \
  -H "Authorization: Bearer <token>" -H "Content-Type: application/json" \
  -d '{"subject":{"subject_type":"artifact","repo_path":"example-local/libs/app/app.txt"},"predicate_type":"https://example.com/approval/v1","predicate":{"decision":"approved"}}' \
  -o prepared.json
jq -r .pre_authentication_encoding prepared.json | base64 -d > pae.bin
openssl dgst -sha256 -sign evidence.key -out sig.bin pae.bin
jq -n --arg payload "$(jq -r .dsse_payload prepared.json)" \
  --arg sig "$(base64 < sig.bin | tr -d '\n')" \
  '{payload: $payload, payloadType: "application/vnd.in-toto+json", signatures: [{keyid: "evidence-signer", sig: $sig}]}' \
  > envelope.json
curl -X POST "<base>$(jq -r .post_url prepared.json)" \
  -H "Authorization: Bearer <token>" -H "Content-Type: application/json" \
  -d @envelope.json
```

`subject_type` is `artifact`, `package` (with `package_repo`, `package_name` and
`package_version`), `build` (with `build_name` and `build_number`), `release_bundle` (with
`release_bundle_name` and `release_bundle_version`) or `entity` (with `entity_type` and
`entity_id`). `post_url` is the route to post to. The create answers
201. These are some of its members:

```json
{
  "id": "7d85b3d92508ef9714d6cd8d3d5f7f50be61344cb4ad54211a77aa106a86513c",
  "name": "approval-1798641717242-d37e38e9.json",
  "repository": "example-local",
  "path": "libs/app/app.txt",
  "created_by": "admin",
  "created_at": "2026-12-30T14:41:57.242454Z",
  "uri": "example-local/.evidence/250237124cb68f00f93a3506b6b3b2071cda2cf0594cf9383a1f1143b49026d9/18f609b60495cf8a925d8d21a95bed53accf1fa33ac894cce38b142f00c0ef82/approval-1798641717242-d37e38e9.json",
  "verified": true
}
```

`uri` is the evidence file, and `name` is what a revocation names. A statement about
another file's content answers 400.

## Reading and verifying

The caller needs Read on the subject.

```sh
jf evd get --subject-repo-path example-local/libs/app/app.txt \
  --include-predicate --format json --output evidence.json
jf evd verify --subject-repo-path example-local/libs/app/app.txt --use-artifactory-keys
```

- `jf evd verify` checks each signature itself, with the trusted key the server returns
  or with `--public-keys keys/evidence.pub`. Success prints
  `Verification passed for 1 out of 1 evidence`.
- It fails with `no evidence found for the given subject` when there is none, with
  `no subject found for <path>` when the file is gone or the caller may not read it,
  and with `no public key available` when the server has no key for the alias.
- `jf evd get` takes the entity flags, and none for a package or a build: read those by
  the path of the lead file or of the build's document. `jf evd verify` takes the
  entity and build flags, and the package flags for a Docker image.
- Do not use `jf evd verify` for a Sigstore bundle. It fetches the public trust root
  over the network and does not ask who signed. Read `verified` instead.

Over REST there are four reads, each a `GET` below `<base>/evidence/api/v1`. Every
record carries `verified`:

```
subject/example-local/libs/app/app.txt
evidence-search?repository_key=example-local&path=libs/app&name=app.txt
evidence-by-id/<id>
entity/gitCommit/<id>
```

- A subject with no evidence answers 200 with `{"evidence":[]}`.
- `include=predicates,signatures` adds the predicate and the signatures.
- A search returns 100 records unless `limit` says otherwise, and at most 1000. The next
  page is in a `Link` header. No answer carries a total.
- A package version, a build and a release bundle version are also read as entities:
  `entity/package-version/<name>/versions/<version>?repo=<repo>`,
  `entity/build-version/<name>/<number>` and
  `entity/release-bundle-version/<name>/<version>`, each of the last two with
  `?project=<key>` in a project.

## Revoking

The caller needs Read and Delete on the subject. Name the subject and the evidence
file's `name`:

```sh
curl -X DELETE \
  "<base>/evidence/api/v1/evidence/example-local/libs/app/app.txt/<name>" \
  -H "Authorization: Bearer <token>"
```

For an entity it is `DELETE <base>/evidence/api/v1/entity/<type>/<id>/<name>`.

- The answer is 204, also when the evidence was already revoked or never existed.
- Nothing is deleted. The reads stop showing the evidence. With `include_revoked=true`
  they show it with `revoked`, `revoked_at` and `revoked_by`.
- A 503 with the code `REVOCATION_NOT_PROPAGATED` means nothing changed. Send it again.

## What verified means

`verified: true` means the server checked the signature at upload against a trusted key,
or against a trust root and a signer rule. Anything else is stored with `verified: false`
and a reason. An upload is never refused because its signature does not verify.

The reason is not in the API answers. It is in the property `evidence.verdict` of the
evidence file, which needs Read on that file:

```sh
curl "<base>/artifactory/api/storage/<uri>?properties=evidence.verdict" \
  -H "Authorization: Bearer <token>"
```

```json
{"signature":"invalid","key_alias":"evidence-signer","reason":"signature_mismatch","decided_at":"2026-12-30T14:31:41.22539Z"}
```

| Reason | `signature` | Meaning | What to do |
|---|---|---|---|
| `no_key_id` | `unchecked` | The signature names no key | Sign with a key alias |
| `unknown_key` | `unchecked` | No trusted key has that alias. A server key pair of that name does not count | Upload the public key under the alias |
| `unsupported_key` | `unchecked` | The trusted key under the alias cannot check evidence, such as an OpenPGP key | Upload a PEM key |
| `signature_mismatch` | `invalid` | The signature is not that key's, or the payload changed after signing | Sign again with the right key |
| `no_trust_root` | `unchecked` | A certificate-signed bundle, and `evidence.trusted_root_file` is not set | Set the file and restart |
| `certificate_untrusted` | `invalid` | No root vouches for the certificate, its log entry or its signing time | Add the signer's root |
| `signer_not_trusted` | `valid` | A root verified the certificate, and no rule in `evidence.trusted_signers` matches the signer | Add a rule and restart |

When several signatures fail, the reason is that of the one that came furthest. A
Sigstore bundle signed with a key is judged by the trusted key its hint names, not by
the roots and rules. The rule is stricter than 7.x:
[DV-225](../implementation/deviations.md).

## A verdict never changes

The verdict is decided once, at upload. Adding a key, removing a key, changing a rule or
a root, and restarting change no stored verdict. There is no re-check command.

So evidence uploaded before its key was trusted stays `verified: false`, and evidence
signed with a key you later removed stays `verified: true`. If a signing key is stolen,
remove the trusted key and revoke the evidence it signed.

To get a new verdict:

- **Sign again.** A new document is new evidence and is judged with today's trust.
- **Or revoke, then post the same document.** Posting the identical document while it is
  active answers 409. After a revocation it answers 201: the evidence is active again
  under its old id and is judged again.

## Files cached in a remote repository

Evidence can be attached to a file in a remote repository's cache. Name the repository
by its key or by `<key>-cache`.

- The file must be cached first. Nothing is fetched for evidence: before the download, a
  create answers 404 and a read answers an empty list.
- The evidence outlives the cache. When the file is evicted, expires or is replaced by
  other content, the evidence is hidden. It shows again, with the same id and verdict,
  when the same content is cached again.
- A client's deletion of the cached file removes the evidence at once. A cache has no
  trash can.
- The upstream's own `.evidence` folder is never read.

## Permissions

Evidence has no permissions of its own. It uses the subject's.

| Action | Needs, on the subject's path |
|---|---|
| Create | Read and Annotate |
| Read, search and prepare | Read |
| Revoke | Read and Delete |

- A build's evidence is judged in the build section of a permission, and a release
  bundle's in its release bundle section, on the storing repository. Permissions on
  artifacts give no right to it.
- A caller sees only evidence whose subject it may read. A search passes over the rest
  without counting it. A read by id answers the same 404 for evidence that does not
  exist and evidence the caller may not read.
- A permission target limited to `libs/**` lets its users read the evidence of
  `libs/app/app.txt`, predicate and signatures included. It does not let them download
  the raw file under `.evidence/`, or read the `evidence.verdict` property: those need
  Read on the `.evidence/` path. Add `.evidence/**` to the target to allow them.
- The right to copy, move, delete or restore a file covers its evidence.

## Lifecycle

Evidence follows its subject. Its id is made from the evidence file's repository and
path, so the id changes when the path does. The creator, creation time, verdict,
revocation and attachment stay. After a copy, move or restore the evidence may take a
moment to show at the new place.

| Event | What happens to the evidence |
|---|---|
| Copy | The copy gets the evidence of the content copied, under new ids. The source keeps its own |
| Move | All of it moves, under new ids. The old ids answer 404 |
| Overwrite with other content | Hidden, not deleted. It shows again if the same content returns to the path |
| Delete | Goes into the trash can with the file. With the trash can off it is removed at once |
| Restore from the trash can | Returns with the file. Restored to the original path, it has its old ids |
| Trash can emptied or expired | Removed for good |
| Cleanup policy | As a delete |
| Docker tag overwrite | A push of another image to a tag hides the old image's evidence. It shows again when the same image is pushed back |
| Docker Tag Retention of 2 or more | The retained version keeps a copy of that evidence |
| Remote cache eviction | Hidden. See [Files cached in a remote repository](#files-cached-in-a-remote-repository) |
| Archive | Archived, restored and expired with the file. A run's reported size and count exclude evidence. See the [cold storage guide](cold-storage.md#evidence-of-archived-files) |
| Build rename | Removed for good. The build's document is rewritten with the new name, so its content changes. Sign the renamed build again |
| Folder delete or move | Takes the evidence about every path below the folder |
| Repository deletion | Removed with everything else |

Evidence is in no count that an operation reports and in no webhook. It cannot be
copied, moved or restored alone: a request that names a path under `.evidence/` answers
403. No search and no AQL query finds an evidence file.

## Federation

A federated repository's members exchange evidence files, attachments and revocations.
Push and pull replication carry none.

- **Each member decides its own verdict**, with its own trusted keys, roots and rules,
  when the document arrives. A verdict is never sent. So put the keys and the trust
  settings on every member before the first evidence is uploaded. A member without the
  key stores the evidence as `verified: false`, and adding the key later does not change
  that.
- A member shows the evidence only after it has judged it.
- **A copy or a move decides nothing again.** A member that already holds a verdict for
  the same document about the same content reuses it.
- A member checks that the document is about the file it lies beside, and that its
  predicate type, slug, category, stage and attachments are those of the signed
  statement. The creator, the creation time and the provider are the sending member's
  word.
- A revocation reaches every member. A reactivation is judged again by each member.
- One exception to "decides nothing again": a member that missed a move and learns of it
  from a full synchronisation may judge the moved file's evidence again. It applies the
  deletion of the old path first, which puts the old evidence in the trash can with its
  file, so no verdict is left to reuse. Check `verified` on that member afterwards.

## Evidence of a promotion

Each completed promotion of a release bundle v2 version leaves one evidence on the version,
`promotion-<milliseconds>.json`. artifactweave writes and signs it itself, with the key pair
the promotion named or `default-lifecycle-key`.

- It answers `verified: false`, and adding the pair's public key to the trusted keys does
  not change that: the server does not vouch for itself. To check it, verify the envelope
  with the public key of the pair in `signing_key.alias`.
- Deleting or rolling back the promotion removes its evidence. A promotion that fails
  leaves none.
- Deleting the version removes all evidence about it, attached evidence included. A
  restored version has none.

## Native signatures

Package formats have signature data of their own. It is not evidence and is not judged
by the rules above: [npm attestations](npm-remote.md), the
[Go checksum database](remote-repositories.md#go-virtual-repositories) and
[PyPI provenance](pypi-remote.md#provenance).

## Limits

- A request body is at most 16 MiB. A larger one answers 413.
- One attachment. More answers 400.
- An OCI evidence bundle (`"type":"oci.bundle"`) answers 400. Its format is not
  published.
- A Sigstore bundle holds one signature over a statement.
- A draft of a release bundle takes no evidence, and no other file of a storing
  repository does. Application versions are refused until P25.
- An edge node refuses creates and revocations with 403.

## How this is tested

The `jf` commands here are the ones `evidence_jf.feature` and
`evidence_sigstore.feature` run in CI with the pinned JFrog CLI, on SQLite and
PostgreSQL ([CI guide](../testing/ci.md)). The Sigstore scenario uses a certificate
authority of its own. No bundle from the public Sigstore service has been uploaded.
