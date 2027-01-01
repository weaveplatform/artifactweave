# Python remote repositories

P9 issue [#627](https://github.com/weaveplatform/artifactweave/issues/627) implements
remote Python simple indexes, Warehouse JSON metadata, wheels, source distributions,
PEP 658/714 metadata sidecars and explicitly advertised detached `.asc` signatures.
Uploads remain refused. Existing local and federated upload and lifecycle behavior is
unchanged. Virtual behavior is described in the section below.

Configure a remote repository with `packageType: "pypi"`. `pyPIRegistryUrl` is the
registry API base (default `https://pypi.org`); `pyPIRepositorySuffix` is appended to
that base for simple-index requests (default `simple`, including custom values such
as `+simple` or `python/simple`). The normal `url` still defines the configured
artifact origin and its credential scope. Repository credentials are never copied to
an unrelated origin discovered in metadata.

Clients use `/artifactory/api/pypi/<repo>/simple/` as their only index. Project names
are normalized according to PEP 503. The global `pypi.simple_json` setting controls
JSON negotiation; HTML remains available. `pypi.core_metadata` controls advertising
and serving sidecars. Full raw upstream HTML/JSON is retained independently of the
cached package index. Downloading or reindexing a subset of distributions cannot
remove uncached releases from the upstream listing.

The proxy rewrites relative and absolute distribution links to its public base URL
and canonical `<project>/<version>/<filename>` paths. It preserves hash fragments,
requires-python, yanked values and metadata hashes. Warehouse project/release JSON
keeps upstream metadata and filters and rewrites distribution URLs. Response ETags
identify the emitted bytes. Repository patterns for a distribution apply to its
advertised upstream file path, which for pypi.org is `<a>/<b>/<hash>/<file>` without the
`packages/` its URL starts with, while the item remains at its canonical protocol path. An
exclude is also tried at pypi.org's whole path, so `packages/**` goes on refusing its files,
and on the item routes, such as `GET /artifactory/<repository>-cache/<path>`. An include is
not: one of `packages/**` admits none of pypi.org's files. Filling the cache asks Deploy at
any of these paths or at the canonical one. Cold stored publication uses the same validated policy namespace as no-store
and warm reads; it does not grant permissions on that file. See
[the shared cache-policy contract](../research/cache-policy-path.md). Different
callers and public URLs cannot contaminate
the raw metadata cache. Current caller, source, credentials and each disclosed file's
Read permission are checked before delivery. Project-list responses require a readable
real distribution and use bounded project discovery, with a maximum of 256 extra project lookups; exceeding the
bound fails explicitly rather than returning a falsely complete list.

Complete indexes are schema-validated before cache admission, independently of the
first caller's permissions. Parsing is bounded at 64 MiB and one million entries.
HTML and JSON accept Simple API major version 1; an absent HTML version means 1.0,
and malformed or conflicting HTML version declarations are rejected. HTML/JSON
conversion preserves boolean detached-signature declarations.
Archive identity and advertised MD5/SHA1/SHA224/SHA256/SHA384/SHA512 or Warehouse
BLAKE2b-256 digests are checked before publication, including no-store responses.
Digests absent from stored checksum columns are rechecked against cached bytes.
Remote admission also reads every archive entry and compression trailer, checks ZIP
entry CRCs, and bounds complete expansion at 16 GiB and one million entries. ZIP
directory parsing is separately bounded at 64 MiB; cancellation stops validation.
Metadata sidecars and signatures are bounded at 1 MiB; malformed content cannot
replace a valid cache entry. Detached signature bytes are preserved; signature trust
and cryptographic verification remain the consumer's policy.

Distributions may live on other origins, as the Python simple API permits. Every
fetch still uses the shared DNS/SSRF, redirect and credential-origin checks. Unsafe
schemes, embedded credentials, downgrade links and encoded traversal are rejected.
Caller query strings never select upstream download URLs. Shared refresh, negative
cache, outage and offline behavior follows the [retrieval contract](../implementation/remote-retrieval-contract.md).
With the referenced metadata and distributions cached, pip and uv can install into
fresh environments with their client caches disabled while the upstream is offline.

Private-index XML-RPC search and attestations uploaded to a local repository remain
assigned to P28. These capabilities remain in scope in the
[capability roadmap](../implementation/capability-roadmap.md).

The controlled upstream and real pip/uv scenarios establish this implementation's
behavior. They are not observed Artifactory parity evidence; decision
[0037](../research/decisions/0037-pypi.md) remains Proposed and capture questions remain
tracked by [#216](https://github.com/weaveplatform/artifactweave/issues/216).

Relative index links use the actual response URL after redirects. The private raw
cache records its sanitized scheme, host and path so cold, refreshed, no-store and
offline reads resolve links identically. An HTML `base` element before links may
select another safe base; ambiguous multiple or late bases are rejected. Admission
validates links against that same base before publication, including an unchanged
body returned with a 304 at a new redirect destination. Rewritten client responses
never expose this internal base or upstream signed query parameters.

The native fixture includes a yanked newer release and a release requiring Python
`>=99`, so pip and uv choose the usable older wheel. It uses a lower-bound
incompatibility because [uv intentionally ignores dependency Requires-Python upper
bounds](https://docs.astral.sh/uv/concepts/resolution/); the proxy preserves the
advertised constraint and leaves client resolver policy to the client.

Warehouse source archives can use the nonstandard `binary/octet-stream` label.
It is not on the block list of 7.x's remote MIME check
([#1316](https://github.com/weaveplatform/artifactweave/issues/1316)), so the
remote cache accepts it for any file and does not check it against the bytes.
Full archive, trailer and hash validation still precedes stored or no-store
delivery; the controlled pip/uv source fixture uses this observed header too.
The label was first tracked by
[#697](https://github.com/weaveplatform/artifactweave/issues/697), found by the
public conformance work in #638 rather than a vendor parity capture.

## Provenance

A remote passes on the provenance its upstream names for a file
([PEP 740](https://peps.python.org/pep-0740/), [DV-223](../implementation/deviations.md)).
The project page gives that file an absolute link on this server, as `provenance` in
JSON and `data-provenance` in HTML, and the link answers the upstream's document:

```text
/artifactory/api/pypi/<repo>/integrity/<project>/<version>/<filename>/provenance
```

- A page with such a link declares version 1.3 of the simple API, or the upstream's
  when that is higher. A page without one is unchanged.
- A file whose upstream link is absent, null, relative, malformed or unsafe is listed
  without one, and its document answers 404.
- The document is relayed byte for byte as `application/vnd.pypi.integrity.v1+json`.
  It must be a JSON object with an `attestation_bundles` array, of at most 16 MiB;
  anything else answers 502 and is not cached. An upstream's 404 answers 404, and
  its failure that failure.
- It is cached for the repository's retrieval period and served offline once read.
- It needs Read on the file, and takes the file's include and exclude patterns. As for
  the file, filling the cache needs Deploy/Cache.
- The document may be on another host than the registry. The repository's credentials
  are not sent there, and a host on a private network must be listed in
  `remote.allowed_private_origins`.
- A virtual links and serves the document of the member that supplies the file. When
  that member has none, the virtual answers 404 even if a later member has one, as it
  may be about other bytes. Local and federated repositories have no provenance yet.

artifactweave does not verify the document, and it is not evidence, which the server
does judge ([evidence guide](evidence.md)). A client verifies it, with the
[`pypi-attestations`](https://pypi.org/project/pypi-attestations/) tool and the
repository the file is meant to be published from:

```sh
curl -u "$USER:$PASSWORD" -o provenance.json \
  "$SERVER/artifactory/api/pypi/pypi-remote/integrity/sampleproject/4.0.0/sampleproject-4.0.0-py3-none-any.whl/provenance"
pypi-attestations verify pypi --repository https://github.com/pypa/sampleproject \
  --provenance-file provenance.json sampleproject-4.0.0-py3-none-any.whl
```

It prints `OK: sampleproject-4.0.0-py3-none-any.whl`, and fails for any other file. It
reads Sigstore's public roots from `tuf-repo-cdn.sigstore.dev`.

## Virtual repositories

Virtual PyPI repositories now serve reads over local and remote members;
the detailed protocol and compatibility rules are recorded in
[decision 0037](../research/decisions/0037-pypi.md#p10-virtual-python-reads-pyp-01).
Virtual publication uses a configured local or federated `defaultDeploymentRepo` and
the target's Write permissions. Twine/uv publish to the virtual's base URL, while
pip/uv install from `/simple/`; see [the publication contract](../research/decisions/0037-pypi.md#p10-virtual-python-publication-pyp-02).

HTML/JSON simple indexes and Warehouse documents merge
readable members per request, retaining a version's winning distribution and
rewritten virtual URLs; JSON capability and wheel metadata rules are unchanged.
The [native scenarios](../../test/acceptance/features/pypi_virtual.feature)
cover mixed transitive installs, cold client state and both publishers.

The [shared virtual rules](virtual-repositories.md) describe own/nested patterns and no-target refusal.
Cold stored publication now retains the trusted upstream pattern subject while
keeping the canonical item/cache identity, as no-store and warm reads do
([merged #1694](https://github.com/weaveplatform/artifactweave/pull/1694), #1670).
The [shared cache-policy contract](../research/cache-policy-path.md) retains
current authority and validation rather than granting new permission. Closed response
choices remain [I] in the [read entry](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-6955912161)
and [publication entry](https://github.com/weaveplatform/artifactweave/issues/216#issuecomment-6959812942).
