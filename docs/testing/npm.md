# npm registry signatures

An npm local or federated repository whose `primaryKeyPairRef` names an ECDSA key
pair signs each version's `dist.signatures` and lists its keys at
`/artifactory/api/npm/<repo>/-/npm/v1/keys`, as 7.x does from 7.83.1
([decision 0034, "Signatures"](../research/decisions/0034-npm.md#signatures), #362).
The [native scenario](../../test/acceptance/features/npm_signatures.feature) runs
`npm audit signatures` with both pinned npm clients, npm 11 on Node 26
([node.Dockerfile](../../test/acceptance/clients/node.Dockerfile)) and npm 12.2.1 on
Node 24 ([node-npm12](../../test/acceptance/clients/node-npm12/Dockerfile)).

## Sign a repository

Create the pair, then name it as the repository's primary pair. Naming it queues the
reindex that signs every version the repository already holds; later publishes are
signed as they are indexed.

```sh
curl --fail --user "admin:$ARTIFACTWEAVE_PASSWORD" -H 'Content-Type: application/json' \
  -X POST "$ARTIFACTWEAVE_URL/artifactory/api/security/keypair" -d @- <<EOF
{"pairName": "npm-signing", "pairType": "ECDSA", "alias": "npm",
 "privateKey": $(jq -Rs . private.pgp), "publicKey": $(jq -Rs . public.pgp)}
EOF
curl --fail --user "admin:$ARTIFACTWEAVE_PASSWORD" -H 'Content-Type: application/json' \
  -X POST "$ARTIFACTWEAVE_URL/artifactory/api/repositories/npm-local" \
  -d '{"primaryKeyPairRef": "npm-signing"}'
npm audit signatures
```

`private.pgp` and `public.pgp` are gpg's armored exports of an ECDSA key, as the 7.x
documentation makes them (`gpg --expert --full-generate-key`, then
`gpg --armor --export-secret-key` and `gpg --armor --export`). A PEM pair works as
well: a PKCS#8 or SEC 1 private key and a `PUBLIC KEY` block, on P-256, P-384 or P-521.

To rotate, create the next pair and name it primary; the old pair may be named
secondary until the queued reindex finishes, so the keys document lists both
meanwhile. The key pair operations rotate a pair staged as secondary, which clients
can fetch before anything is signed with it:

```sh
keypairs="$ARTIFACTWEAVE_URL/artifactory/api/v2/repositories/npm-local/keyPairs"
curl --fail --user "admin:$ARTIFACTWEAVE_PASSWORD" -H 'Content-Type: text/plain' \
  -X POST "$keypairs/secondary" -d 'npm-next'
curl --fail --user "admin:$ARTIFACTWEAVE_PASSWORD" -X POST "$keypairs/promote"
```

Promoting clears the secondary slot and queues the same reindex. Until it finishes, the
versions still signed with the old pair fail the audit unless that pair is then named
secondary. Deleting a pair queues nothing: run
`POST /artifactory/api/npm/<repo>/reindex` to remove its signatures.

## Through a remote repository

An npm remote repository relays its upstream's `dist.signatures` and answers
`/-/npm/v1/keys` with the upstream's own keys document, so `npm audit signatures`
verifies packages installed through a remote of a signing upstream, such as
registry.npmjs.org (#1318, decision 0034, "Signatures"). The remote fetches the document
through the [remote retrieval contract](../implementation/remote-retrieval-contract.md)
and caches it at `.npm/keys.json`, so a caller needs read permission there, and an
include pattern must name that path, as on a local repository. An upstream without the
document answers 404, and npm then has no keys to verify the relayed signatures with.

The [remote scenario](../../test/acceptance/features/npm_remote_signatures.feature)
installs a scoped and an unscoped package through a remote of the fake upstream, which
signs each version with a key it lists, and runs `npm audit signatures` with both
pinned clients.

## Through a virtual repository

A virtual's `/-/npm/v1/keys` combines eligible signing members in effective
member order, once per `keyid`. Grant Read and include `.npm/keys.json` on the
real repositories and allow that path through virtual/nested patterns. Local
key configuration is live; remote documents use their own retrieval cache and
credentials. A virtual has no signing keypair of its own.

The [virtual scenarios](../../test/acceptance/features/npm_virtual.feature)
(tag `@npm_virtual_keys`) install packages signed by a local repository and a
private remote through a nested virtual and verify both with npm 11 and 12.
They then add an unsigned local member: audit must report its package as missing
a registry signature, rather than treating the whole registry as unsupported.
An absent upstream keys document contributes nothing; genuine source errors
retain the direct remote answer. See [research](../research/p10-npm-keys.md).

## Attestations

`npm audit signatures` also verifies each installed version's attestations, which it reads
at `/-/npm/v1/attestations/<name>@<version>` below the registry
([decision 0034, "Attestations"](../research/decisions/0034-npm.md#attestations), #2775).
npm trusts only Sigstore's public roots, so no bundle a test makes would verify. The
[attestations scenarios](../../test/acceptance/features/npm_attestations.feature)
(tag `@npm_attestations`) therefore use a genuine package, `abbrev` 3.0.0, with npm's
publish attestation and its SLSA provenance bundle, kept in
[testdata/npm-attested](../../test/acceptance/testdata/npm-attested/README.md):

- the fake upstream serves the package, and npm verifies it through a remote and through a
  virtual;
- npm publishes the tarball with `--provenance-file` to a local repository and verifies it
  there;
- a second local repository gets the same package with one bit of the bundle's signature
  changed, by a direct `PUT` since npm refuses to send one, and npm reports an invalid
  attestation.

`npm publish --provenance-file` verifies the bundle before it sends it, so that step needs
the Sigstore host too. npm must be 11.11 or later
([npm remote repositories](../operations/npm-remote.md)).

## The Sigstore dependency

Before it asks the registry, `npm audit signatures` initialises npm's Sigstore TUF
client, which refreshes its metadata from `https://tuf-repo-cdn.sigstore.dev`. Only
when that repository has no keys for the registry, as for any private registry, does
npm fetch `<registry>/-/npm/v1/keys` (npm/cli `lib/utils/verify-signatures.js`).

The refresh needs the network. Checked on 2026-11-12 with npm 11.20.0 and 12.2.1 in
the pinned images: with `--network none`, `npm audit signatures` fails with
`request to https://tuf-repo-cdn.sigstore.dev/<n>.root.json failed` (or
`fetch failed`) before it reaches the registry, with an empty TUF cache and with a warm
one alike. The scenario therefore needs that host, as any npm user's audit does; it
changes nothing in what npm does to avoid it. An outage of the Sigstore CDN fails the
scenario at its first `npm audit signatures` step.

## Run it

```sh
docker build -t artifactweave-accept-node \
  -f test/acceptance/clients/node.Dockerfile test/acceptance/clients
docker build -t artifactweave-accept-npm12 test/acceptance/clients/node-npm12
ARTIFACTWEAVE_NODE_IMAGE=artifactweave-accept-node \
ARTIFACTWEAVE_NPM12_IMAGE=artifactweave-accept-npm12 \
ARTIFACTWEAVE_REQUIRE_DOCKER=1 ARTIFACTWEAVE_ACCEPT_TAGS=@npm \
  go test ./test/acceptance -run '^TestAccFeatures$' -count=1
```

`@npm` runs the remote and attestations scenarios too. The npm clients reach the binary over the host
network, so the scenarios run on a Linux Docker host. The local scenario audits a
repository with no pair (npm finds no keys), then
after a PEM pair is named, then after a rotation to a pair given as gpg's armored
export, and last with one version's signature replaced in the store by another
package's, which npm reports as an invalid registry signature.
