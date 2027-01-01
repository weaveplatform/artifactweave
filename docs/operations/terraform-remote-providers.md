# Terraform remote providers

The provider adapter uses authoritative upstream metadata and preserves the
publisher's original ZIP, SHA256SUMS, detached signature and GPG public-key
identity. Remote repositories do not need a local signing key. No local private
key signs or replaces an upstream package.

## Configuration and endpoints

Configure a remote `terraform` repository with `terraformRegistryUrl` for the
registry API and `terraformProvidersUrl` for provider storage. `url` remains the
module storage setting. `terraformType` applies to local repositories and is not
set on a remote repository.

A host-root registry URL uses `providers.v1` discovery. Only an absent discovery
document (404) falls back to `/v1/providers/`. An API prefix such as
`https://peer.example/artifactory/api/terraform/upstream` uses the repository-scoped
`v1/providers/` endpoints. Relative package URLs resolve against the actual
metadata response URL after redirects.

The downstream registry routes are:

- `/artifactory/api/terraform/<repo>/v1/providers/<namespace>/<type>/versions`
- `/artifactory/api/terraform/<repo>/v1/providers/<namespace>/<type>/<version>/download/<os>/<arch>`
- The host discovery form uses `<repo>-rt-ns-<namespace>` as for local providers.

A downstream network mirror uses
`https://<server>/artifactory/api/terraform/<repo>/providers/` in Terraform's
`provider_installation.network_mirror` configuration. Its `index.json` and
`<version>.json` identify a provider by registry hostname, namespace and type.
The requested hostname never becomes a network destination.

For a configured host-root origin registry, mirror requests name that registry's
host (the configured service port may be omitted from the provider identity).
Registry metadata supplies the versions/platforms and the server verifies the
upstream signature before producing mirror package URLs and `h1`/`zh` hashes.
For a configured Smart Remote API prefix, the adapter consumes that peer's
`providers/<hostname>/<namespace>/<type>/index.json` and version JSON directly.
This preserves the mirror's per-host identity and original hashes. A raw mirror
has no GPG-signature fields; the adapter does not invent a signer for it.

## Integrity and cache visibility

Discovery, versions and platform metadata are validated as complete bounded JSON
before cache admission. Malformed documents, platform mismatches, duplicate
versions/platforms, unsafe URLs and public keys whose advertised key ID disagrees
with their actual key are rejected. Raw upstream metadata is retained separately
from request-specific rewritten responses and the local package index.

Before a registry package response is emitted, all three components must be
available and agree: the package SHA-256 and its SHA256SUMS entry, a detached
signature verified by an advertised public key, and a completely validated ZIP.
Individual validated cache representations may exist while a companion is
missing, but they are not advertised as a complete installable package. Invalid
bytes are never published; corrected upstream bytes can be retried immediately.
A metadata/key or checksum-document revision changes the companion validation
identity, preventing a mixed old/new bundle from being treated as valid.

One listing is made without the ZIP: through a virtual repository, the mirror's
version JSON names the platforms that only a later remote member holds from
their verified checksum documents, with the `zh` hash alone until the archive is
cached. The ZIP is fetched and checked when the client downloads it.

Mirror archives are fully validated and checked using the strongest supported
advertised hash (`h1` before `zh`); a weaker match cannot rescue a stronger
mismatch. Multiple valid alternatives for that algorithm are allowed. Unknown-only
hash sets fail. When an upstream mirror omits hashes, the server computes an `h1`
for downstream corruption detection; this does not establish an upstream signer.
Every raw mirror version response uses one admitted metadata document for all
archive checks, advertised hashes and signed metadata identities. Rotation cannot
pair an earlier hash with a later archive; an issued link rejects a changed
metadata revision and a new descriptor obtains the corrected coherent bundle.

Native Terraform verifies GPG for the registry protocol. The mirror protocol
verifies package hashes; the pinned Terraform client reports `verified checksum`
for the advertised `h1`. Its wire contract has no signer identity. When mirror data is projected
from a configured origin registry, the server still verifies that registry's
original GPG signature before exposing the archive.

Versions are upstream-authoritative. Supplied version/platform combinations
establish the canonical archive identities and are filtered using current Read
permission without fetching a package descriptor per combination. If upstream
versions omit optional platform hints, the adapter probes permitted client
platforms only until one actual package descriptor proves the version readable;
it retains the omitted platform list. These fallback lookups share a 256-request
budget and fail explicitly when it is exhausted. Unobserved candidate platforms
are never advertised or used as proof of readability.
A versions index describes upstream availability and does not prefetch every
candidate archive. A cached index can remain readable while its package bundle is
absent, invalid or unavailable offline. That index never authorizes a successful
installable descriptor: package-download metadata and mirror-version archive
responses are emitted only after complete bundle validation, including no-store
and offline requests.

## Authorization, origins and refresh

Archive and companion URLs are short-lived signed links bound to the original
credential reference, source identity, metadata revision and exact bytes. Their
anonymous HTTP transport does not become anonymous authority: delivery restores
and rechecks the original token scope/expiry/revocation, password revision or
anonymous-access policy, plus current Read permission. Metadata and each disclosed
file are checked again immediately before delivery.

Each file is cached where Artifactory 7.x caches it, so include and exclude
patterns and permission targets written for 7.x apply unchanged (#1260). A file
whose URL is below the repository's Providers URL is cached at the rest of its URL
path: with the default `https://releases.hashicorp.com`, the archive
`terraform-provider-null/3.2.1/terraform-provider-null_3.2.1_linux_amd64.zip` and
its SHA256SUMS and signature beside it. Any other file is cached at
`external/<host>/<path>`, such as
`external/github.com/<owner>/terraform-provider-<type>/releases/download/...`.
These are the paths JFrog's include pattern examples name
(`**/terraform-provider-<type>/**` and
`**/external/github.com/<owner>/terraform-provider-<type>/**`), and RTFACT-30802
roots them at the cache's top. Registry documents are checked at their
`.terraform/providers/<namespace>/<type>/...` paths, so an include list needs
`.terraform/**` as well, which is JFrog's fix for RTFACT-30802. An upstream
network mirror's archives follow the same rule. Permissions must cover the
selected archive and, for registry bundles, both companions, at these paths; the
version list and mirror documents still check Read at
`<namespace>/<type>/<version>/...`.

A cache filled before #1260 keeps its files at the earlier paths
(`<namespace>/<type>/<version>/...` and `provider-mirrors/<hostname>/...`). They
are not moved: the next request fetches each file again under the new paths, and
the `<key>-cache` storage listing then shows those. The earlier files can be
deleted from the cache.

Configured registry/storage origin and path prefixes constrain initial targets
and every redirect. Other advertised hosts require external-dependency allow
patterns. DNS/private-address rules and credential-origin policy apply
independently; an allowed artifact host does not receive registry credentials
merely because it was named in metadata. Query credentials and raw upstream URLs
are not exposed in rewritten package links. Configured username/password or bearer
credentials follow the shared `url` origin by default. Selecting a different
registry/storage endpoint grants network access without granting credential forwarding;
only the explicit `allowAnyHostAuth` HTTPS policy widens that credential scope.

Repository freshness and negative-cache settings govern metadata. Checksum and
signature artifacts are refreshable, with validation bound to the current package
metadata. Offline mode serves only a complete validated cached bundle; it cannot
manufacture a missing archive or companion. Repository no-store retains the same
verification and delivery checks using transient bytes. An upstream
`Cache-Control: no-store` answer is cached like any other, as the
[retrieval contract](../implementation/remote-retrieval-contract.md) explains. A
no-store component that cannot be fetched during an outage makes its bundle
unavailable. Rejections identify the failing metadata, checksum,
signature or archive stage using server-owned descriptions; upstream response text,
URLs and credentials remain private.

## Virtual provider repositories

A virtual combines PROVIDER local/federated and remote members, including nested
virtuals. MODULE members contribute nothing. Its own `terraformType` may remain
MODULE: provider reads select the member type. Use the same registry source
`<host>/<virtual>-rt-ns-<namespace>/<type>` or mirror base
`https://<host>/artifactory/api/terraform/<virtual>/providers/`. Native provider API writes remain unsupported. Generic item deployments keep
the normal default-deployment target and its own admission; the publication
recipe uses a concrete PROVIDER repository.

Versions are a sorted union. A duplicate version's protocols/platforms come
whole from the first eligible member. Registry exact downloads walk members
again until the requested version and platform exist; mirror version JSON uses
only the first version owner's visible archive map. Complementary platforms
from later members are not mixed into that mirror answer. These duplicate-owner
choices remain explicit inferences pending #216 vendor comparison.

The virtual's and nested virtuals' patterns filter visible content before
ownership. Read and download policy apply to the real serving member. Remote
metadata keeps its `.terraform/...` policy paths and files keep the actual cache
paths above; listing paths cannot replace those file policy paths. A denied,
missing, offline-unavailable or blacked-out member is passed over, while real
storage faults retain 500. Terraform ignores the R7 remote-fetch flag.

All three registry bundle URLs name the virtual and carry a 90-second member
capability. The bytes and publisher's keys remain that member's. Metadata
construction checks the incoming principal and scope again before issuing URLs.
Hosted signed delivery retains the established signer/current-Read contract;
remote signed delivery also restores its credential/source claims. Delivery
requires current effective membership, patterns and signer Read. Removal,
expiry or unreadability yields 403 `Invalid or expired Terraform download URL`.
Identity, permission or source-store failures remain 500.

Virtual responses are not stored in a merged cache. Local index changes appear
on the next read, and remote source caching/refresh/offline rules are unchanged.
The native fixture installs separate hosted and private remote publishers through
both a nested virtual registry and an HTTPS virtual network mirror with fresh
client caches, without a direct mirror fallback.

The [combined virtual scenario](../../test/acceptance/features/terraform_providers.feature)
uses one virtual for a local member's module and an authenticated private remote
member's signed provider. The applied `null_resource` takes its trigger from the
module output. Each of two `init` runs starts with no `.terraform` installation
and an empty, scenario-owned `TF_PLUGIN_CACHE_DIR`; state and the lockfile survive
the repeat. Command-local access logs must show module versions, download and
archive plus provider versions, package metadata, checksum, signature and archive
requests through that virtual. Separate checks compare installed module/provider
bytes and the selected publisher with the controlled origin. These checks run
after the log audit, so they cannot substitute for native client requests.

## Evidence and remaining ownership

The native content qualification uses Terraform 1.17.1 and the pinned null 3.3.2
provider archive against a controlled publisher. It covers origin-registry GPG
verification, registry-derived mirrors and raw upstream mirrors, initial tampering
or signature failure, corrected-upstream retry, apply, and reinstallation with
an empty provider installation cache while the server is offline. It is separate from JFrog
Terraform-provider repository CRUD acceptance. Controlled upstream tests do not
establish an observed Artifactory response: P19/#216 owns vendor comparison and
ADR0040 retains its existing status. P10 #1564 implements virtual provider resolution; P21/#262 owns
browser login approval. Additional Terraform source-getter qualification remains
P28/#668 and does not change provider signature requirements.

Protocol references: [provider registry](https://developer.hashicorp.com/terraform/internals/provider-registry-protocol),
[network mirror](https://developer.hashicorp.com/terraform/internals/provider-network-mirror-protocol),
and [JFrog repository settings](https://docs.jfrog.com/artifactory/docs/terraform-opentofu-and-terraform-backend-repositories#remote-terraform-repository).

The [shared virtual rules](virtual-repositories.md) cover common order, hiding,
patterns and member policy. Native Terraform publication is not implied by module
or provider resolution; the delivered generic item/DDR path remains separate.
