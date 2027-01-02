# Swift Package Registry

SwiftPM uses `/artifactory/api/swift/<repository>` for local, remote, virtual and one-node federated Swift repositories. Local and federated publication stores an immutable source archive at `<scope>/<name>/<name>-<version>.zip`; the registry derives version lists, release metadata and manifests from that archive. Remote repositories cache validated registry responses and checksum-pinned ZIPs. A virtual repository merges its members' release lists and serves each release from the first member that has it, local members before remote ones, nested virtual repositories included; a member that misses, fails or that you may not read is passed over, a failing one with a warning in the server log. Read on the members is enough to resolve through it.

## Connect SwiftPM

From a Swift package directory, configure the HTTPS URL of the repository used for resolution. A virtual repository is useful when packages come from both local and remote members:

```sh
swift package-registry set "https://registry.example/artifactory/api/swift/swift-virtual"
```

Give SwiftPM an Artifactory user and token through a mode-0600 `~/.netrc` entry:

```text
machine registry.example login USERNAME password TOKEN
```

Alternatively, use `swift package-registry login` with the same HTTPS repository URL. SwiftPM's normal registry protocol requires TLS. The local test harness alone opts into loopback HTTP with `--allow-insecure-http`.

To publish from a package root to a **local or federated** repository:

```sh
swift package-registry publish acme.Widget 1.0.0 \
  --url https://registry.example/artifactory/api/swift/swift-local
```

A publish to a **virtual** repository lands in its default deployment repository, where you need Write; a virtual repository without one answers 405.

To resolve from a project that declares `.package(id: "acme.Widget", from: "1.0.0")`:

```sh
swift package resolve
```

For Git URL dependencies that you want SwiftPM to replace with registry identities, use `swift package --replace-scm-with-registry resolve`. It works for packages published with their repository URLs, as [Find a package by its repository URL](#find-a-package-by-its-repository-url) describes. Direct `.package(id:from:)` dependencies resolve through the configured registry already. Xcode's Git URL dependencies need to be changed to registry IDs in the project.

## Native operations

The registry serves `GET /<scope>/<name>` (release list), `GET /<scope>/<name>/<version>` (metadata and SHA-256 source checksum), `GET /<scope>/<name>/<version>/Package.swift` (manifest), and `GET /<scope>/<name>/<version>.zip` (source archive). `PUT /<scope>/<name>/<version>` accepts SwiftPM's multipart publication with a `source-archive` part. Release metadata, sent as the `metadata` part, is stored in at most 900 characters, as captured on JFrog 7.184.0: a longer document has its `description` cut to fit, and one that is too long without its description is refused with 400. The length is that of the compact JSON, in UTF-16 code units [I], and a cut description ends without a mark [I]. A release that an earlier version stored with cut metadata answers an empty `metadata` object [I]. A second publication of the same version is refused with 409. The generic item DELETE and trash restore paths remove and restore indexed releases. Administrators can queue a local or federated index rebuild with:

```sh
curl -u USERNAME:TOKEN -X POST \
  https://registry.example/artifactory/api/swift/swift-local/reindex
```

The archive validator checks one package root, the manifest, every ZIP member's path and CRC, and compressed and expanded size limits. A source archive over 512 MiB is refused with 413; any other archive that is not a valid package, an empty one included, is refused with 422. Remote release lists filter versions against exact archive-path read permission. Cached remote bytes remain usable in offline mode after the source has been fetched.

Signed publication is refused until archive signature validation is implemented; unsigned SwiftPM releases are accepted.

Every error under `/artifactory/api/swift/<repository>/`, whether the registry, authentication or the request limiter refuses the request, is RFC 7807 problem JSON with `Content-Version: 1`. SwiftPM shows an error's `detail` only when that header is present, for example `failed publishing: server error 409: Swift release 1.0.0 already exists with different content`; without it SwiftPM prints its own text for the status. The `reindex` operation answers in Artifactory's error format instead.

## Find a package by its repository URL

`GET /identifiers?url=<repository URL>` answers the identifiers of the packages a repository URL stands for, as `{"identifiers":["acme.Widget"]}`. SwiftPM asks it for every Git dependency under `--replace-scm-with-registry`. To make a package findable, publish it with a metadata file that names its URLs, such as `{"repositoryURLs":["https://git.example/acme/widget.git"]}`:

```sh
swift package-registry publish acme.Widget 1.0.0 \
  --url https://registry.example/artifactory/api/swift/swift-local \
  --metadata-path package-metadata.json
```

- URLs compare exactly, as captured on JFrog 7.184.0 for an exact match. A URL with and without `.git`, with a trailing slash or in another letter case is another URL, so list each form your projects use. Nothing else was captured, and the registry specification names no rule [I].
- A URL is what the publisher declares. Neither artifactweave nor JFrog 7.184.0 checks that the publisher owns it [I], so give Write on a Swift repository only to people you trust with that.
- Each identifier is answered once, sorted [I]. One answer names at most 100 packages, and a release is found under the first 100 URLs it declares, each of at most 2400 characters [I]. A lookup reads at most 10,000 releases that declare the URL.
- You see only packages with a release you may read. Any other lookup answers 404, the same for an unknown URL as for a package you may not read. An anonymous caller who may read nothing in the repository gets 401, but 404 through a virtual repository.
- The server keeps the URLs in the property `swift.repository.url` of the release's archive, so they go with the release when it is deleted, restored, copied or moved. Only the server decides that property: a value you set is replaced with what the metadata says. Editing `swift.metadata` changes the lookup at the next reindex.
- Releases published before artifactweave kept the URLs are found after a reindex. A release deployed as a plain file has no metadata, so no URL finds it, unless the deploy sets `swift.metadata` itself.
- A virtual repository joins its members' answers in their order. A remote repository asks its upstream and caches the answer, a 404 included, as it caches a release list. It drops anything that is no valid identifier, and names only packages whose folder you may read [I].

## Evidence

- [`swift.feature`](../../test/acceptance/features/swift.feature) exercises native metadata, reindex, the lookup by repository URL and an error's `Content-Version` against the full server.
- [`TestAccSwiftPMAnonymousPublish` and `TestAccSwiftPMRemoteVirtualAndOffline`](../../internal/artifacts/ecosystem/swift/http/swift_test.go) run a real SwiftPM client against local, federated, remote and virtual repositories, with redirect and offline cache checks. [`TestAccSwiftPMVirtualLocalRemoteAndPublish`](../../internal/artifacts/ecosystem/swift/http/remote_test.go) publishes through a virtual repository into its deployment repository and resolves releases from its local and remote members as a caller who may read only the members, one of them from a Git URL whose host does not exist. [`TestAccSwiftIdentifiersLocal`, `TestAccSwiftIdentifiersPermissions`, `TestAccSwiftIdentifiersVirtual` and `TestAccSwiftIdentifiersRemote`](../../internal/artifacts/ecosystem/swift/http/identifiers_test.go) check the lookup by repository URL. CI uses the [digest-pinned Swift image](ci-client-images.md); local opt-in runs the installed SwiftPM client.
- [`TestAccSwiftPMPrintsProblemDetails`](../../internal/artifacts/ecosystem/swift/http/problem_test.go) runs SwiftPM, configured as the client recipe configures it, against the production router and checks that it prints the server's detail for a 401, a 403 and a 409. `TestAccSwiftErrorsCarryContentVersion` in the same file checks the header on the handlers', the authentication middleware's and the request limiter's errors.
- [JFrog Swift repository guide](https://docs.jfrog.com/artifactory/docs/swift-repositories) and the [Swift Package Registry specification](https://github.com/swiftlang/swift-package-manager/blob/main/Documentation/PackageRegistry/Registry.md) provide the client and protocol contracts.

Guide and specification checked on 2026-10-25. The local real-client evidence used SwiftPM 6.4; the Linux CI image at that time pinned SwiftPM 6.0.3. The error handling was checked on 2026-11-12 against the specification's sections 3.3 to 3.5 and `RegistryClient.unexpectedStatusError` in SwiftPM 6.4.2.
