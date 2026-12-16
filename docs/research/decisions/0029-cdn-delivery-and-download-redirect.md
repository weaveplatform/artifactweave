# 0029: CDN delivery and download redirect

Checked against: Artifactory 7.161.32; audited against KB, Jira and client sources on 2026-10-18 (#378)

Status: Proposed

Implementation status (2026-12-15): **implemented in P4b and P6 (Done 2026-10-16)** ([build status](../../implementation/plan.md#build-status)). Signed download redirects and CDN delivery are available. P19 owns wire confirmation.

## Context

Artifactory can answer a download with a 302 instead of streaming the bytes, in two ways
([research 19](../19-cdn-and-download-redirect.md) section 1):

- **Direct cloud storage download.** A repository with `downloadRedirect` sends the client
  to a signed URL on the object store. Self-hosted, Enterprise+ or Edge, on S3, GCS and
  Azure, enabled on the binary provider, 30-second URLs by default, files under 1 MB
  served directly. On the S3 provider a CloudFront distribution can front the bucket, and
  then direct download goes to CloudFront by default.
- **CDN distribution.** A repository with `cdnRedirect` sends the client to CloudFront. JFrog
  SaaS only, AWS only, Enterprise X or Enterprise+.

A client can steer the choice with `X-JFrog-Download-Redirect-To: None | S3 | CF`.

Checked against 7.x: all of the above stands in 7.161.32
([research 19](../19-cdn-and-download-redirect.md#artifactory-7x-check)). The header dates
from 7.19.4, and signed URLs from 7.5.0. One change applies to self-hosted S3 only: from
7.84.10, direct download no longer works with the `eventual` and cluster providers, and
JFrog points to the `s3-storage-v3-direct` template. 7.84.10 also fixed redirect URLs that
had dropped a `+` from the media type (RTDEV-40507), and artifactweave's signed URLs must
keep it ([release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-78410-self-managed)).

Two fixes in the 7.90 line bear on direct download:
- 7.90.8 fixed S3 redirects that Artifactory served itself instead of the bucket, and
  CloudFront redirects that failed (RTDEV-46659,
  [release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7908-self-managed)).
- 7.90.9 fixed signed URL redirects with the cluster-sharding provider over a cloud provider:
  `cluster-s3-storage-v3`, `cluster-google-storage-v2` and `cluster-azure-blob-storage-v2`
  (RTDEV-46858,
  [release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7909-self-managed)).
  So the 7.84.10 limit no longer holds for those cluster templates. The self-managed notes
  record no later change for the `eventual` provider.

The audit of KB, Jira and client sources (#378) added three facts, which the decision
follows:
- A file over 50 GB requested from a store with CloudFront downloads; it got a 400 before
  7.104.5 (RTDEV-49674,
  [release notes](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed);
  SaaS 7.104.2). CloudFront caches GET responses of at most 50 GB (research 19 section 3.1).
- A Docker manifest at or above the minimum size is redirected like a layer: with the
  minimum at 0 MB "Pulling from a local works fine", and a remote repository that refused
  the 302 was fixed ([RTFACT-29705](https://jfrog.atlassian.net/browse/RTFACT-29705), affects
  7.59.9, Done).
- The minimum size is a system setting, "Minimum Direct Cloud Storage Download Size" in
  General settings
  ([general settings](https://docs.jfrog.com/administration/docs/general-settings)), stored
  in the descriptor as `<downloadRedirectConfig><fileMinimumSize>`, a whole number of MB,
  default 1 ([configuration XSD](https://docs.jfrog.com/installation/docs/artifactory-configuration-xsd)).

Where this design differs from 7.x (audit #378):
- 7.x differs: `downloadRedirect` on a remote repository with `storeArtifactsLocally=false`
  "generates an error"
  ([direct download, step 2](https://docs.jfrog.com/installation/docs/step-2-specify-repositories-for-direct-download)),
  where artifactweave accepts it; left to P9 (remote repositories), with no issue yet.

artifactweave already redirects `downloadRedirect` GETs to a presigned URL on any store that
can sign (research 19 section 5). The YAML descriptor sets the flag as
`downloadRedirect: {enabled: <bool>}` on local and remote repositories
([repositories in YAML](https://docs.jfrog.com/installation/docs/repositories-configurations-in-artifactory-yaml)),
and artifactweave also takes the JSON API's flat boolean there. Teams leaving Artifactory
run on all three clouds and want CDN delivery there too, on their own instances.

The clients set hard limits. The JFrog CLI sends a HEAD, following redirects and requiring
200, before any download over 5,120,000 bytes, and a URL signed for GET answers HEAD with
403 on S3 and GCS. Go's client forwards `Authorization` to a redirect target on the same
host or a subdomain of it, comparing host names without the port. The CLI skips its header
checksum check after a redirect (research 19 section 2).

## Decision

**Which requests redirect.**
- A GET of a file on `/artifactory/{repo}/{path}` in a local, federated or remote repository,
  or through a virtual repository using the flags of the repository that serves the file.
  Ranged GETs redirect too: each part of a split download is its own GET, and the signed
  URL serves ranges.
- A Docker or OCI blob or manifest GET (`/v2/<name>/blobs/<digest>`,
  `/v2/<name>/manifests/<reference>`) through the same policy. A manifest's signed URL
  carries the media type it was pushed with as the response's `Content-Type`: Docker parses
  the body by it, go-containerregistry compares it exactly, and every client hashes the body,
  so none needs `Docker-Content-Digest` from storage. Manifests are small, so at the 1 MB
  default they stream. A redirected manifest is not counted as a download, as a streamed one
  is not.
- Never HEAD, which is answered locally with the length, `Accept-Ranges` and the checksum
  headers; for a manifest, with its media type and digest, which containerd and oras resolve
  a tag by. Never a checksum sidecar, an archive entry (`!/`), a folder download or a remote
  repository's cache miss.

**Policy.** One function, `internal/artifacts/adapters/http/itemkit/redirect.go`, decides for every caller, in this
order:

1. A conditional request whose validators decide the answer (304) is answered locally from
   the item's metadata, as 7.x's download decides it for a file (decision
   [0004](0004-storage-sql-metadata-and-blobs.md),
   [#1469](https://github.com/weaveplatform/artifactweave/issues/1469)). A file download and a registry manifest ignore `If-Match` and
   `If-Unmodified-Since`, as Artifactory's download does, so each is answered as the plain
   request would be ([#1314](https://github.com/weaveplatform/artifactweave/issues/1314),
   [#1437](https://github.com/weaveplatform/artifactweave/issues/1437)).
2. A repository with neither `downloadRedirect` nor `cdnRedirect` streams.
3. A file smaller than the minimum size streams. The minimum is the descriptor's
   `downloadRedirectConfig.fileMinimumSize`, in MB of 1,048,576 bytes, once a descriptor has
   applied one, and `download.redirect.min_size` until then. The stored value is read on
   each redirect, so a PATCH applies at once on every instance sharing the store. **[I]**
   JFrog documents the setting's XML form only; the YAML key follows the element names, as
   the descriptor's other sections do, and the MB is 6.20's `StorageUnit.MB`
   (`DownloadRedirectHelper`).
4. `X-JFrog-Download-Redirect-To: None` streams.
5. Unless the header is `S3`, a store with a CDN answers 302 to the CDN. `downloadRedirect`
   or `cdnRedirect` is enough, as on self-hosted Artifactory, where CloudFront is part of
   direct download. A file larger than the CDN caches skips this rule: on a store with
   CloudFront, or a mirror with a CloudFront member, that is over 50 GB, read as
   50,000,000,000 bytes, the smaller reading of AWS's limit.
6. Otherwise, with `downloadRedirect` and a store that signs, answer 302 to the object
   store. `S3` means "the object store, not the CDN" on every cloud. `CF` changes nothing:
   the CDN is already preferred.
7. Otherwise stream.

Anything that can refuse or reroute a download runs before the policy: the permission
check, `BEFORE_DOWNLOAD` workers ([0026](0026-workers-runtime.md)) and archived items
([0024](0024-cold-storage-tier.md)).

**The 302.**
- It carries `Location`, the `X-Checksum-*` headers, `X-Artifactory-Filename` and
  `Cache-Control: private, no-store`. It carries no artifact `Content-Type`,
  `Content-Disposition` or `ETag`; those describe the body, which the 302 has none of.
- The signed URL carries the item's name and media type as response overrides:
  `response-content-disposition` and `response-content-type` on S3 and GCS, `rscd` and
  `rsct` on Azure.
- The name override is `attachment;filename="<name>"` on every backend and the CDN, with no
  space after the semicolon and no `filename*` part, the name as it is (amended 2026-11-15,
  [#1577](https://github.com/weaveplatform/artifactweave/issues/1577)). Every 7.x signed URL
  in a capture asks for that form: CloudFront on 7.4.3 (RTFACT-23307) and in 2021
  (sbt/sbt#6614), S3 in 2020 (RTFACT-24153) and on 7.71.1 (adoptium/adoptium-support#923); a
  store answered a `+` in the name raw (adoptium/installer#766). The signer is not in 7.x's OSS
  sources and no capture shows a name outside printable ASCII or holding a quote: such a name
  is asked for by `attachment;filename*=UTF-8''<name>` alone, every byte but RFC 3986's
  unreserved characters percent-encoded, as a streamed download names it, and a quote or a
  backslash is escaped as a quoted pair [I] (#216). A streamed download keeps its own form
  (decision [0032](0032-package-format-handlers.md)).
- A redirected download is counted under the same rule as a streamed one: a whole file, or
  a range starting at byte 0, unless `skipUpdateStats=true`.

**Signing contract.** `internal/platform/blob` replaces `Presigner` with:

```go
type Via int // ViaStorage or ViaCDN

type SignOptions struct {
	Via         Via
	TTL         time.Duration
	Filename    string
	ContentType string
}

type Signer interface {
	Signs(via Via) bool
	SignURL(ctx context.Context, sha256 string, o SignOptions) (string, error)
}
```

- `Signs` is fixed when the store is built, from its configuration and credentials:
  - s3 signs for storage when it has a presign client, and for the CDN with a CloudFront
    configuration;
  - gcs signs for storage when its credentials can sign or `google_access_id` is set, and
    for the CDN with a Cloud CDN key;
  - azure signs for both unless it runs on a pre-issued SAS token;
  - fs signs nothing;
  - a mirror signs for a route when any member does.
- A repository whose flags ask for a redirect its store cannot sign is logged once at
  start. A signing failure at request time is logged at WARN at most once a minute and the
  download streams.
- The CDN signers live in `internal/platform/cdn`, one per provider, and are injected
  through each backend's `Options`, so `Signs` is known at construction. Front Door is the
  exception in kind: it checks no signature, so `internal/platform/cdn.FrontDoor` only
  places a SAS on the endpoint, and the azure store signs the SAS with its own
  credentials. A store is never wrapped in a CDN decorator, because a wrapper hides the
  store's other interfaces, `blob.PartSizer` in particular, which silently changes mirror
  chunk sizing (#39).
- s3, gcs and azure export `ObjectKey(sha256)`, the object name under the store's prefix,
  for the CDN signers.
- A mirror signs with the first member in read order that holds the blob and `Signs` the
  route. Signing never counts against a member's health.
- A signer whose signing is a network call caches the URLs it signs, per blob, overrides
  and expiry window: at most 4096 per store, the least recently used dropped first. That is
  a gcs store signing through IAM `signBlob`, one request per URL: no local key, and
  credentials that are impersonated, federated, the metadata server's, or named by
  `google_access_id` alone. Local signers cache nothing: s3, gcs with a key, and azure,
  whose user delegation SAS is signed locally with a key fetched about once a week.

**Lifetime.**
- `download.redirect.ttl` sets the minimum time a URL stays valid when handed out:
  5 minutes by default, at most 7 days (the V4 limit).
- Storage URLs expire at issue time plus the TTL, except from a store that caches: those
  expire on windows like CDN URLs, so one signature serves a window. A cached URL is handed
  out only in its own window, so it always has at least the TTL left. A TTL over half the
  V4 limit (3.5 days) is not windowed, so no URL outlives 7 days.
- CDN URLs expire at the end of the current window plus the TTL, where a window is TTL long
  and starts on a multiple of it. Where the signature is deterministic (CloudFront with an
  RSA key, Cloud CDN, and the window-aligned SAS on Front Door), every client in a window
  gets the same URL for a blob, so edge caches keyed on the full URL still hit. An ECDSA
  signature differs on each call, so CloudFront with an ECDSA key does not repeat its URLs.

**Configuration.**

| Key | Meaning |
|---|---|
| `download.redirect.min_size` | Smallest file that redirects; default 1 MiB, matching Artifactory's self-hosted 1 MB. A descriptor's `downloadRedirectConfig.fileMinimumSize` takes its place once applied |
| `download.redirect.ttl` | As above |
| `<backend>.cdn.cloudfront.{domain, key_pair_id, private_key_file, hash}` | On an s3 store: the distribution host, the public key ID in a trusted key group, the PEM key (PKCS#1 or PKCS#8, RSA or ECDSA), and `sha1` (default) or `sha256` |
| `<backend>.cdn.cloud_cdn.{domain, key_name, key_file}` | On a gcs store: the load balancer host, the backend bucket key name, and the base64url key |
| `<backend>.cdn.front_door.endpoint` | On an azure store: the Front Door endpoint host |
| `<backend>.cdn.*.path_prefix` | The origin path, if the CDN's origin is not the bucket root; empty by default |

- The `cdn` block is accepted under `blob.<backend>` and `blob.stores.<name>.<backend>`, and
  refused under `cold_blob`: archived content is not served from an edge.
- The server refuses to start when a CDN host equals the `base_url` host or is a subdomain
  of it, because Go clients would send their `Authorization` header to the CDN.
- Key files are read and parsed at start. Secrets come from files or the environment, never
  the configuration file's values.

**Per CDN.**
- **CloudFront:** a canned policy signed with `aws-sdk-go-v2/feature/cloudfront/sign`.
  The distribution's cache policy keys on the path plus `response-content-disposition`
  and `response-content-type` only, so the signature never fragments the cache.
- **Cloud CDN:** `Expires`, `KeyName` and `Signature` per Google's algorithm, over the
  whole URL with its overrides, so an edited filename fails the signature. Each URL is
  signed whole, never by `URLPrefix`: a prefix signature would open every blob under the
  prefix to whoever holds one URL, and windows already make URLs repeat for the cache. The
  bucket is private, readable only by the `cloud-cdn-fill` account, so an unsigned request
  fails at the origin.
- **Front Door:** SAS passthrough. artifactweave signs a user delegation SAS (or a service
  SAS under a shared key) with `st` and `se` fixed per window, `rscd` and `rsct`, and
  `rscc: public, max-age=<TTL>`. It then replaces the storage host with the Front Door
  endpoint, keeping the path `/<container>/<object key>`.
  - `max-age` is the TTL, not the time left in the window: a value that changed between
    requests would make every SAS in the window a different string and defeat the
    cache. It bounds an edge copy even where the route's cap is missing, since without a
    `Cache-Control` Front Door keeps an object for one to three days.
  - The route must cache with `UseQueryString` and cap cache expiry at the window with a
    rules-engine override.
  - A URL minted in a window is accepted by storage until the window ends plus the TTL.
    An edge copy cached just before then can be served to holders of the same URL for up
    to the cache cap after that. With the defaults, that is at most 15 minutes from minting.

**No licence gate.** Both flags work on every instance and every cloud.

**No invalidation.** Blobs are content-addressed and never change. Deleting an item does
not purge edges:
- CloudFront checks a signature on every request.
- Cloud CDN caches signed and unsigned responses separately.
- Front Door serves a cached copy only for its exact URL, SAS included.

Holders of a URL issued before a delete can fetch the blob until the exposure above ends.

## Rationale

**Fidelity first.** Self-hosted Artifactory sends `downloadRedirect` downloads to CloudFront
when the store has one, and SaaS uses `cdnRedirect` for the CDN. Accepting either flag for
the CDN means a repository migrated from either keeps its delivery path, and the header
keeps its meaning.

**HEAD and conditional requests never leave the registry,** so the CLI's split-download
probe works on every backend and revalidation never fetches a whole file from storage. This
matches Artifactory rather than improving on it, because JFrog treats a HEAD answered with a
redirect signed for GET as a bug:
- [RTFACT-21799](https://jfrog.atlassian.net/browse/RTFACT-21799) ("Download service returns
  a 'GET' signedUrl redirect for 'HEAD' request") was fixed in 7.5.0.
- [RTFACT-31121](https://jfrog.atlassian.net/browse/RTFACT-31121) (SaaS, 2025, Done) records a
  HEAD that Artifactory redirected to S3 and that failed because "the signature is for GET,
  not HEAD".

Artifactory 6.20 also answers HEAD and a 304 locally, before any redirect
(`DownloadServiceImpl.respond`); no 7.x source covers conditional requests. Whether 7.161.32
still redirects a HEAD is on #216.

**Where it improves on Artifactory** (see the
[deviations register](../../implementation/deviations.md#delivery)):
- **CDNs on every cloud and on self-hosted instances,** with no licence tier. Artifactory
  offers CloudFront only, as a SaaS feature or on the S3 provider.
- **A 5-minute default lifetime instead of 30 seconds.** Artifactory's expiry is checked
  when the request arrives, so a client that retries a dropped connection, or fetches a
  later range of a split download, after 30 seconds fails without coming back to the
  registry. Five minutes covers those retries. A leaked link still expires quickly, and on
  CloudFront, where every request is checked, it expires exactly.

**Alternatives considered:**
- *Only `cdnRedirect` selects the CDN* (separate flags for CDN and storage): clearer per
  repository, but a repository migrated from self-hosted Artifactory with CloudFront would
  silently bypass the CDN.
- *Presign HEAD separately*, as CNCF distribution's S3 driver does: a second signature per
  probe and a storage round trip, where the registry already holds the answer.
- *Redirect only whole files and first ranges:* the later parts of a split download would
  stream through the registry, two thirds of the bytes at the CLI's defaults.
- *Signed cookies:* package clients do not keep cookies across hosts.
- *Front Door managed identity to the origin:* no viewer authorisation at all, so private
  content would be public. Rules-engine token checks can only compare a static secret.
- *A CDN decorator around the store:* hides `PartSizer` and other optional interfaces (#39).
- *Invalidating on delete:* a cost per path on CloudFront, an API call per edge network,
  and nothing to protect once signatures are short-lived.

## Constraints

- **Front Door validates nothing.** The exposure bound depends on the route's
  `UseQueryString` and cache cap, which artifactweave cannot check at runtime. The
  reference deployment asserts them. Front Door may also serve an expired cached copy while
  the origin returns errors, so the bound is a design target, not a guarantee.
- **The CloudFront cache policy** must not key on the signature parameters, and must key on
  the override parameters, or downloads either miss the cache or get another item's
  filename. AWS does not document whether signature parameters enter a policy that keys on
  every query string.
- **Cloud CDN overrides:** Cloud Storage honours `response-content-disposition` and
  `response-content-type` on authenticated reads, but Google does not document that Cloud
  CDN passes them on a cache fill. The `gcp/cdn` proof settled it on 2026-10-16 (run
  38897773729, research 19 §3.2): a fresh fill returned the requested `Content-Disposition`
  and `Content-Type`. The behaviour is undocumented, so `test/platform` checks it on every
  `gcp/cdn` proof, and the scenario keys its cache on both parameters explicitly. Were
  Google to drop them, the stored object's headers would be served; package clients name
  files from the request, not the header.
- **Cloud CDN does not block unsigned requests.** A bucket that stays public, or "private
  bucket access", makes every blob public through the CDN.
- **Temporary credentials** end a storage URL's validity when the session ends, so the TTL
  must stay below the shortest session lifetime of the store's credentials.
- **Clients:** curl before 7.58.0, wget before 1.20.3 and Gradle before 5.6 fail on redirects
  to storage. `X-JFrog-Art-Api` is not a header Go treats as sensitive, so it reaches the
  redirect target.
- **The CLI's header checksum check** is skipped after a redirect. `jf rt dl` still verifies
  against its AQL checksums.
- **Presigned URLs bypass mirror health** once handed out, as [0028](0028-blob-mirroring.md)
  records.
- **A user delegation SAS cannot outlive its key,** which the service issues for at most
  7 days. A Front Door URL lasts up to twice the TTL, so with Entra ID the TTL must keep
  that under 7 days less the hour a key is renewed early; a longer SAS is refused at
  signing.

## Verification

- `test/server/artifacts` tests for every policy rule:
  - the threshold, from the configuration and from the descriptor;
  - the CDN's size limit;
  - a manifest redirected with its media type, its HEAD answered locally;
  - the three header values;
  - the fall-through order;
  - HEAD and conditional requests answered locally;
  - the headers of the 302;
  - download counts.
- `blobtest` covers `Signs` and `SignURL` with overrides on fs, s3 (fake and MinIO), gcs
  (fake and emulator), azure (fake and Azurite) and the mirror.
- `internal/platform/cdn` tests sign with generated keys and verify with the public key
  (CloudFront) and Google's documented algorithm (Cloud CDN), and check that a Front Door
  URL carries the storage SAS unchanged. The azure store's tests check that its Front Door
  URL repeats within a window, and Azurite checks the SAS through the fake edge.
- `internal/platform/cdn/cdntest`, a chi fake edge, validates CloudFront and Cloud CDN
  signatures and proxies to a blob store. As Front Door it checks no signature: it
  forwards to a storage origin, which checks the SAS, and caches on the full URL.
  Acceptance serves artifactweave on `127.0.0.1` and the edge on `localhost`, so Go strips
  `Authorization`, and runs `jf rt dl` of a file above 5 MiB through it, and `crane pull`
  of an image whose manifest and layers redirect to it.
- The reference deployments' CDN scenarios check the real edges: signed downloads,
  unsigned and expired requests refused, and the Front Door cache cap.

## References

- [Research 19](../19-cdn-and-download-redirect.md), with sources for every fact above.
- [Research 18 section 1.4](../18-cloud-blob-storage.md#14-signed-urls-and-authentication)
  and [2.5](../18-cloud-blob-storage.md#25-sas-authentication-and-transport): GCS and Azure
  signing.
- Decisions [0004](0004-storage-sql-metadata-and-blobs.md) (the blob contract),
  [0027](0027-cloud-blob-backends.md) (the cloud backends) and
  [0028](0028-blob-mirroring.md) (the mirror).
- `internal/artifacts/adapters/http/itemkit/redirect.go` and `internal/artifacts/adapters/http/itemkit/items.go` (`ServeFile`).
- `github.com/aws/aws-sdk-go-v2/feature/cloudfront/sign@v1.12.5`.
