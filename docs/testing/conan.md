# Conan native repository guide

Conan repositories use `/artifactory/api/conan/<repo-key>`. Conan 2 is the
current client; Conan 1 is retained for legacy projects with revisions
enabled. The adapter serves local, remote, virtual and one-node federated
repositories. A virtual repository reads its members in configured order and
publishes to its configured local default deployment repository.

## Connect a client

Create a local repository with `packageType: conan`, then configure a remote:

```sh
conan remote add aw https://registry.example/artifactory/api/conan/conan-local
conan remote login aw <username>
conan create .
conan upload 'my-package/1.0' -r aw --confirm
conan download 'my-package/1.0' -r aw
```

For Conan 1, set `CONAN_REVISIONS_ENABLED=1`, authenticate with
`conan user <username> -r aw`, and use Conan 1's `conan create`, `upload --all`
and `download` syntax. Use an access token or password at the login prompt.

The native API supports recipe and binary package revisions, file listings,
latest revision selection, search, client upload and download, and revision
deletion. `conanmanifest.txt` is the commit marker. Before committing a
revision, the server checks the manifest's MD5 entries against the uploaded
files or the safely unpacked archive. Incomplete revisions do not appear in
search or downloads. Reindex (`POST /artifactory/api/conan/<repo-key>/reindex`)
rebuilds the package index from committed manifests; deletion and restore use
the existing item lifecycle and rebuild it as needed. As in 7.x, the reindex is
for an administrator only, waits for the work to finish unless `async=true`, and
answers `Recalculating index for Conan repository <repo-key> scheduled to run.`
("Calculate Conan Repository Metadata": the current reference and the archived
7.x page, which carries the security line and the sample answer).

A repository with `forceConanAuthentication` answers a request without
credentials 401 with the Basic challenge, so the client sends the credentials it
holds. A Conan repository's v1 read reports `enableConanSupport: true` whatever
the create sent, because 7.x derives the flag from the package type, and every
other type's reports it false; the v2 read and the configurations list leave the
key out. A create without `packageType` that sends `enableConanSupport: true`
makes a Conan repository ([research 03](../research/03-repository-configuration-model.md#legacy-type-flags)).

Remote repositories use the shared source service for upstream access and
cache policy. Metadata is bounded and validated before disclosure; downloadable
files are pinned to the manifest digest, and archives are checked against the
manifest contents. Repository and member permission checks apply before names
or bytes are returned. A virtual upload requires a local default deployment
target and write permission on both the virtual repository and that target.

## Qualification

`TestAccConanClients` in `test/server/artifacts/conan/conan_client_test.go` uses
pinned [Conan 2 and Conan 1 clients](ci-native-client-inventory.md) to create, upload and download real recipe and
binary package revisions through local, one-node federated and virtual
repositories after clearing each client cache. The Linux acceptance job
installs both exact versions and runs `make conan-accept`, which writes
`cover-conan` Go coverage data into the same gate as unit and feature
coverage. `TestAccConanRemoteClient`
in `test/server/artifacts/conan/conan_client_remote_test.go` also downloads each client's published
recipe and binary package through a remote cache backed by the production
source policy. Local and remote/virtual protocol, uncommitted revision and
generic-upload boundary tests are in
`test/server/artifacts/conan/conan_test.go`. `TestAccConanReindexWaitsUnlessAsync`
(`reindex_test.go`), `TestAccConanForceAuthentication`
(`force_authentication_test.go`) and `TestAccConanEnableConanSupportReads`
(`configuration_test.go`) in the same package cover the reindex, the
authentication flag and the configuration reads. Unit
tests for paths, manifests, metadata and archive safety live in
`internal/artifacts/ecosystem/conan` and
`internal/artifacts/ecosystem/conan/http`. The production source/cache test
in `test/server/artifacts/conan/conan_remote_test.go` covers remote fetch, cache-only reads,
offline reads, integrity failures, cache exclusion and same-origin redirects.

The protocol and class map follow the [JFrog Conan repository guide](https://docs.jfrog.com/artifactory/docs/conan-repositories)
and [repository client support matrix](https://docs.jfrog.com/artifactory/docs/repository-support-for-package-clients).
Both current Artifactory 7.x pages were checked on 2026-10-25. That qualification used
Conan 2.33.0 and legacy Conan 1.66.0; the generated inventory records current pins.

## P10 shared virtual engine (#1554)

Virtual repositories use the shared effective member order and flatten nested
virtuals. Cycles, self-members and duplicate members are skipped. Unreadable,
excluded, offline and missing members pass over; upstream failures that qualify
as pass-over are logged as warnings. Member permissions govern reads and the
local/federated default deployment target governs writes, without requiring an
`ANY` permission target on the virtual key.

Conan caches merged revision and search metadata for
`virtualRetrievalCachePeriodSecs`; writes to a member do not invalidate it.
Bazel, Hex and Nix merge per request. Hex preserves the winning releases'
advisories and re-signs its registry; Nix preserves the serving member's signature.

**[I], P19/#216:** cache all merged Conan metadata, pass over qualifying upstream
faults with warnings, and route native Nix publication to the default deployment
target. These are controlled-fixture implementation choices, not live Artifactory
observations. Conan's native remove deletes from the default deployment repository,
and answers 400 without one, as captured on JFrog 7.184.0.

The P10 regression scenarios include `TestAccConanVirtualCacheAndMemberGrants`
(member-only Read/Deploy, nested cycles, age-based caching and virtual patterns),
`TestAccConanVirtualMemberOrderAndValidation` (nested/duplicate members), and
`TestAccConanRemoteClient` (both pinned Conan generations, cold remote reads
through a virtual over local plus remote members and deployment to its local target).

| Request | Before P10 | With #1554 |
|---|---|---|
| Nested or duplicate Conan member | 400 | Shared walk; first readable revision |
| Member-only Deploy through a virtual | Virtual-key permission required | Deployment-target permission |
| No usable deployment target | Adapter-specific errors | R6 405 with `Allow: GET` |
| Repeated revision/search metadata | Recomputed | Visibility-aware age-based cache |
| Qualifying upstream fault | Whole virtual fails | Member passed over with warning [I] |
