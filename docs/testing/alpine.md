# Alpine repository client and qualification

Phase 9c issue [#757](https://github.com/weaveplatform/artifactweave/issues/757)
implements native APK v2 repositories for the inventory's local, remote,
virtual and one-node federated classes. The current source contract is the
[JFrog Alpine repository guide](https://docs.jfrog.com/artifactory/docs/alpine-linux-repositories)
and the [versioned class matrix](../implementation/package-format-matrix.md),
reviewed 2026-10-24. Cross-peer federation remains in P13.

## Connect apk

Create a local or federated repository with `packageType: alpine` and an RSA
`primaryKeyPairRef`. A virtual repository lists Alpine members in resolution
order and supplies its own RSA `keyPair`. The repository index lives at
`<branch>/<component>/<arch>/APKINDEX.tar.gz`. For branch `v3.20` and component
`main`, apk's repository URL ends before the architecture:

```text
https://<host>/artifactory/<repo>/v3.20/main
```

Download the repository's public key from
`GET /artifactory/api/security/keypair/public/repositories/<repo>` and install
it as `<key-alias>.rsa.pub` in apk's trusted key directory. The endpoint
returns the configured primary key for local and federated repositories and
the `keyPair` for an Alpine virtual repository. For a remote repository, trust
the upstream package signer; the remote repository has no local signing key.
If a virtual repository includes remote packages, trust those upstream package
keys as well as the virtual index key. Use an authorized bearer token or Basic
credentials over HTTPS for private repository reads; keep credentials outside
shared repository files where possible. Then add the URL above to apk's
repositories file and run `apk update` and `apk add <package>`.

Deploy an APK v2 package to
`PUT /artifactory/<repo>/<branch>/<component>/<arch>/<name>-<version>.apk`.
The server checks its control and data streams, `.PKGINFO` identity,
compressed-data SHA-256 and per-file hashes before accepting it. Local and
one-node federated indexes are rebuilt asynchronously and signed with the
repository's RSA pair. `POST /artifactory/api/alpine/<repo>/reindex` queues a
full local index rebuild. Delete and trash restore queue the same metadata
reconciliation. A remote repository validates upstream index and package
structure before caching. A virtual index walks its members as the package
handlers do (decision 0008): nested virtual repositories are flattened in
7.x's order, a cycle is skipped, and a member of another type, one that
misses, one the caller may not read and one whose upstream fails are passed
over, so the index lists the rest. Records are merged first member first and
signed with the
virtual repository's own `keyPair`; members' keys are ignored and a virtual
repository with no `keyPair` serves an unsigned index. A caller who may read
only the members reads the index and packages through the virtual repository;
while it hides unauthorized resources a refusal is 404 `Resource not found`.
The merged index is kept for the virtual repository's
`virtualRetrievalCachePeriodSecs` (-1 builds it on every read), one entry per
set of members the caller can read. Read on the index's path decides the
index of a local, remote or virtual repository: it may name packages that the
caller may not download, and only their GET is refused, as captured on JFrog
7.184.0 (#2878). Put packages whose names are secret in a repository of their
own.

A GET of an `APKINDEX.tar.gz` or a package takes the query parameters Artifactory documents for any
file, such as `skipUpdateStats`, and matrix parameters, matched against the
file's properties as on any other GET, once the caller's read permission is
settled (#1350). A virtual repository's composed index carries no properties,
so only a mandatory key (`;key+=value`) refuses it, and a virtual package GET
passes over a member whose file does not match for the next member that lists
the package. A remote repository passes the matrix parameters to its upstream
after the path, and the query only when its Propagate Query Params is set; a
copy its cache already holds is matched first.

A local, remote or cache repository answers a GET or HEAD of an `APKINDEX.tar.gz` or a package as 7.x's
download answers any file (#1599): a file it does not hold with 404
`File not found.; Path: '<key>:<path>'`, a caller without Read with 403
`Download request for repo:path '<key>:<path>' is forbidden for user:
'<user>'.; Path: '<key>:<path>'`, naming a remote's `-cache` key as the
checked path, or 401 `Unauthorized` with the Basic challenge when anonymous,
and a file the matrix parameters do not match with 404 `File '<key>:<path>'
was found, but mandatory properties do not match.; Path: '<key>:<path>'`. A
remote's upstream miss answers 404 `Not Found; Path: '<key>:<path>'`. A
virtual repository answers 404 `Could not find resource`. `?trace` traces
that resolution, a cold fetch from the upstream included (#1595).

## Evidence

[`@alpine` acceptance](../../test/acceptance/features/alpine.feature) uses a
[pinned Alpine image with apk-tools](ci-client-images.md) and a fresh installation root.
The container runs as the host user, so `apk --initdb` uses `--usermode` to
create its database without root privileges; signature checks remain enabled.
It proves real `apk add` through local, remote, virtual and one-node federated
repositories; first-member selection for duplicate packages, a local and a
remote member through one signed virtual index, offline cache reuse, same-origin redirects, index signing,
delete/restore/reindex, malformed local and upstream bytes, and narrow read
and deploy permissions. The controlled APK fixture follows Alpine's
[APK v2 specification](https://wiki.alpinelinux.org/wiki/Apk_spec): signed
control stream, final data stream with explicit directories and per-file
checksums, and an advertised data hash. Keep these client requirements in the
fixture even when they reveal a server validation gap.
