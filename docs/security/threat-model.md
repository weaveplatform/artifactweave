# Threat model

Status: The model covers boundaries and controls implemented through P17.
Each register row records a disposition. Later identity, governance, integration
and HA changes receive review in their own phases and at the P41 qualification
gate. See the [capability roadmap](../implementation/capability-roadmap.md).

## Assets

- Stored artifacts and their integrity (checksums, signatures, provenance files).
- Credentials: user passwords, access and reference tokens, remote repository
  and proxy passwords, webhook secrets, keypair private keys, OIDC configuration.
- Repository and permission configuration, which decides who can read and publish.
- Terraform state, which can contain infrastructure credentials and other secrets.
- Availability of the registry for builds that depend on it.
- The instance's Ed25519 private key and its public identifier, `instance_id`.
- Each peer record binds an instance ID to a public key, base URL, granted use cases,
  delivery mode and, for receiving-only repositories, the pairing direction.
- Pairing tokens and their one-time nonces. The issuer stores a hash of the nonce.
- Ordered outbox entries, each peer's acknowledged cursor, and each receiver's applied position.
- Public token-signing keys imported from Access Federation peers, federated identities,
  permission grants, password hashes and token records on the access stream.
- Worker source, saved state, worker and chain secrets, and each execution's short-lived
  `platformToken`.
- Worker execution history, including event payloads, results, errors and console output.
- The registry process's memory, CPU and credentials. Worker authors can delegate work
  to the registry through the script interface.

## Trust boundaries

Boundaries for phases after P18 remain planned.

| Boundary | Notes |
|---|---|
| Package clients → registry | Basic, Bearer and `X-JFrog-Art-Api` credentials, plus `X-NuGet-ApiKey` on NuGet routes, over TLS terminated at the reverse proxy; anonymous access when enabled and granted by repository permissions |
| Registry → upstream registries (P9) | Shared transport resolves sealed credentials, verifies TLS, isolates cookies and constrains destinations. Native adapters validate untrusted metadata and artifact bytes before atomic cache admission; final combined-tree evidence is tracked in the [P9 sign-off ledger](../testing/phase9-signoff.md) |
| Registry → webhook receivers | P11 provides subscription administration and P19a delivers events to the receivers a subscription names. A try reaches a private address only when `webhooks.allow_private_targets` is on, never follows a redirect ([DV-219](../implementation/deviations.md)), and is made at most `webhooks.retry_count` times. |
| Registry → database and blob store | Trusted infrastructure; sealed columns protect secrets at rest. Terraform backend state blobs are sealed when the repository's `encryptStates` is on, and stored plain once it is turned off; the master key is stored separately |
| Signed URLs → object stores and CDNs | A redirected download hands the client a time-limited URL to the object store or a CDN, signed after the permission check. Anyone holding the URL can fetch the blob until it expires; the registry cannot revoke it. Front Door validates nothing and serves its cached copy for the exact URL (decision 0029) |
| CI providers → token exchange | `POST /access/api/v1/oidc/token` needs no credentials: a provider's signed ID token is exchanged for an access token when an identity mapping's claims match. Only administrators register providers, so the keys fetched from `issuer_url` are trusted as far as the administrator trusts that issuer; a mapping with loose claims (or none) hands a token to every workload that provider signs for (decision 0005, research 21) |
| Operators → configuration | Strict YAML, descriptor PATCH, Terraform with admin tokens |
| Another instance → this registry (`/artifactweave/peer/v1`) | Anyone with network access can reach the peer guard. Decision 0021 requires TLS. Ed25519 signatures identify the caller, and each operation checks the peer's grant. Initial pairing uses the one-time invitation described below. |
| This registry → a paired instance | The signing client verifies the answering instance and the request it answered, including for status probes. For streamed blobs it verifies the signed response fields before reading, then checks the content before publication. |
| Administrator → pairing endpoints | A current administrator issues or redeems a pairing token for a particular use case. The issuer binds its invitation to the first redeeming identity. Trust lasts until unpairing. |
| Access Federation source → target | Public token-verification keys are exchanged at pairing. A configured source sends identities, permissions and token records one way to a target. |
| Distribution source → edge | Trusted public bundle-signing keys and release bundles cross the signed transport. This register covers trust operations. Bundle contents and signing follow [decision 0023](../research/decisions/0023-release-bundles-and-distribution.md). |
| Worker author → registry | Platform administrators can manage worker definitions across projects. Project administrators can manage workers in their named project, using actions that support projects. Changed source and saved-key tests require a platform administrator, or the recorded creator as a project administrator, acting with full execution scope (T-WRK-24). Either can execute a generic worker or rerun a recorded execution in their scope. Any signed-in user can do so for a shared worker, including one in a project. Matching hooks and schedules also trigger workers. |
| Worker script → helper process | A fresh goja runtime executes untrusted code in a `worker-host` process. The registry passes execution data and limits. The helper starts without registry configuration, the master key or a database credential. Its operating-system permissions are described in T-WRK-02. |
| Helper process → server | The server treats pipe frames as untrusted input. The decoder, execution loop and context services each enforce part of this boundary (T-WRK-07 and T-WRK-08). |
| Server → network on a worker's behalf | The server checks `clients.axios` destinations against its outbound allow-list and address policy. It routes `clients.platformHttp` to this instance's API in process under the worker's execution identity. |
| Human identity providers and provisioning clients → registry (LDAP implemented in P12; SAML, OIDC/OAuth, Crowd and HTTP-SSO in P21; SCIM in P22) | LDAP, SAML, human OIDC/OAuth, Crowd and trusted-proxy HTTP-SSO must bind the intended identity; SCIM changes accounts and group grants without a full web console. Workload token exchange does not cover these flows |
| Evidence signers and clients → registry (P23) | A client uploads a signed statement about a subject it may read and annotate. The server decides once, from trusted keys an administrator uploaded and from the trust roots and signer rules of its configuration, whether the signature is trusted, and makes no outbound call to do so. An untrusted signature is stored as unverified, never as verified. See [Evidence and provenance](#evidence-and-provenance) and the [operator guide](../operations/evidence.md) |
| Registry → policy and security services (planned P24–P27) | Approval decisions, vulnerability/license intelligence and quarantine results affect release or download authorization; failures must not silently grant access |
| Registry nodes → shared state (planned P35) | Failover, leases, upload staging, configuration and authentication throttling must remain consistent across nodes; mirrored blobs alone do not provide this guarantee |
| Operators → migration, external secrets and hosted services (planned P36/P38/P40) | Imports, key rotation, KMS/Vault/IAM, diagnostics and account integrations cross new trust boundaries; unavailable provider credentials do not justify simulating success |

Terraform's local signed URLs are a separate boundary from object-store/CDN redirects.
Module/provider download URLs expire after 90 seconds, bind the path and checksum, and
recheck the named user's current read access. Modern backend state-upload URLs bind the
workspace incarnation, state serial and MD5, expire within ten minutes or the issuing
token's earlier expiry, and preserve the issuing token's scope. Uploads recheck the
identity's current Deploy permission and the workspace lock; completed uploads cannot be
replayed. Treat both kinds of URL as credentials in logs and proxy configuration
(decisions 0040 and 0041).

Package archives remain untrusted input. In addition to the shared bounded archive
reader, NuGet symbol extraction limits actual decompressed PDB bytes to 64 MiB per file
and 256 MiB per package. Symbol downloads require Read permission on the canonical
`.symbols/<file>/<key>/<file>` path in their repository. The original `.snupkg` is
authoritative and reindex rebuilds the derived symbols (decision 0038).

NuGet remote reindex reads only retained cached packages. The queued worker restores
the caller's current credential reference and Manage grant, validates stored hashes,
ZIP entries and nuspecs, and checks source identity and package snapshots again before
publishing repaired index rows. The queue payload stores neither a password nor a
bearer token. Revoked authority or an obsolete source parks the job; concurrent cache
changes force a retry. See the [NuGet operations guide](../operations/nuget-remote.md#reindexing-cached-packages).

## Implemented P9 source controls and residual limits

The [source security contract](../implementation/remote-http-transport.md#resolved-source-security-618)
removes downstream auth/cookies before every request, scopes configured auth to its
origin unless HTTPS cross-origin auth is explicitly enabled, rejects TLS downgrades,
and applies the same DNS/IP policy to origin, redirect, metadata URL and token-realm
requests. Explicit private origins are supported; metadata cannot grant itself an
internal destination. Known metadata services and link-local addresses remain denied.
Validated addresses are pinned across direct/proxy connections. Proxy credentials and
TLS identity are separate from repository credentials and client certificates. The
explicit proxy `redirectedToHosts` list permits one challenged Basic target-auth retry
for an actual redirected GET/HEAD at the listed hostname and configured proxy port.
It grants no network reachability, cookies, repository headers or client certificate.
Repository Authorization and `NoCrossOriginAuth` retain precedence. The retry repeats
DNS checks and address pinning; malformed hosts/challenges and HTTPS downgrade fail
without protected credentials reaching the refused target.

Credentials and sensitive custom headers come from sealed store reads, never masked
API output. Pool/cookie replacement follows source-setting and referenced-secret HMAC
revisions. Errors expose classifications rather than raw URLs, signed queries, headers,
proxy passwords or certificate material. The cache publication layer must recheck the
revision and current policy/authorization after I/O; replacing a client alone does not
revoke an already running request or prevent stale publication.

Operators intentionally choosing a private source/proxy grant access to that authority;
application checks do not replace network egress controls. A malicious configured proxy
can disregard CONNECT targets, and unlisted provider-specific metadata services still
require network policy. The registry verifies certificate chains and hostnames and supports optional
[operator-supplied CRL files](../implementation/remote-http-transport.md#resolved-source-security-618) beyond 7.x. Online CRL/OCSP checking is unavailable. The register covers these limits under “Outbound trust: revocation and proxies”. DNS-named HTTP sources and HTTPS sources require CONNECT support; literal-IP HTTP
retains absolute-form forwarding. NTLM proxy credentials are confined to a bounded,
same-connection 407 exchange. CONNECT isolates origin credentials/client certificates;
a trusted HTTP forward proxy sees the separately configured origin Authorization
header as before, and must remove Proxy-Authorization before forwarding. Body-bearing
forward requests authenticate with HEAD before sending their body once; automatic
mutation replay remains disabled. The
implementation refuses NTLMv1, signing/sealing/key exchange, required MIC and channel
binding, and never falls back to Basic for a configured NTLM identity. NTLM itself
provides no proxy server authentication or transport encryption; HTTPS proxy TLS is
verified separately. A configured HTTP proxy remains a trusted network boundary.
Domain/workstation/password changes rotate the pool; stale publication still needs
the fences described above. Redirected Basic credentials are implemented for artifacts
upstream (#1836): they answer only a target challenge at an explicitly listed host and
the proxy port, never proxy authentication, so they are not a Basic fallback for an
NTLM proxy. Single-replication push (#1848) negotiates the same NTLMv2 identity on each
CONNECT tunnel before any target write, keeps target credentials inside the tunnel and
retires authenticated pools when the identity changes; its endpoint, write-replay and
redirect restrictions are unchanged, so a valid `redirectedToHosts` grants it nothing. Cookie
domain/path/secure semantics permit eligible cookies across ports within one source;
jars are isolated between repositories and source revisions. Response-body integrity,
authenticated cache partitioning and format metadata rewriting have separate adapter
and cache regressions. The transport tests alone do not establish native-adapter
completion; the [P9 sign-off ledger](../testing/phase9-signoff.md) tracks their combined
client, security and coverage evidence.

## Coverage

| Phase | Delivered scope | Sections |
|---|---|---|
| P0–P8 | Core registry, storage, permissions and package protocols | Assets, trust boundaries, credential theft, supply-chain substitution, authorization bypass, denial of service, signed URL and CDN leakage |
| P9 | Remote repositories, including the formats added in P9b | Implemented P9 source controls and residual limits, outbound trust, supply-chain substitution |
| P10 | Virtual repositories | Authorization bypass, denial of service |
| P11 | Projects, events, cleanup and single replication | Multi-tenancy, denial of service, outbound trust |
| P12 | Descriptor export, system configuration and LDAP | Credential theft, outbound trust |
| P13–P14 | Peer trust, federated repositories, platform federation and topology | Peer trust and federation, outbound trust |
| P15 | Release bundles v1 and Distribution | Peer trust and federation, supply-chain substitution |
| P16 | Cold storage archive and retention | Trust boundaries, authorization bypass, multi-tenancy |
| P17 | Workers | Workers sandbox, outbound trust |
| P23 | Evidence and provenance | Trust boundaries, evidence and provenance |

P9d moved code into modules without adding a trust boundary.


## Threat register

See [fuzz campaigns](fuzz-campaigns.md) for the parser evidence.

Each row records one threat at one trust boundary. The disposition is one of
`mitigated`, `accepted` or `to fix`. A mitigated row needs a control, its existing
code path and a named test that proves it. An accepted row needs a reason and an
owner (the maintainer's GitHub handle or the phase responsible for the area).
A row to fix names the fix pull request, or the tracking issue if work has yet to
start. Put code paths and test names in backticks, start paths at the repository
root, and keep the pipe character out of cells.

### Peer trust and federation

The administrator grants a use case when pairing. A peer can hold several grants.
Each peer signs with its instance key, including when it reads status or cancels
its own grant. The pairing token is a short-lived invitation. Give it to the
intended administrator over a confidential channel. Configure HTTPS on both
network endpoints and preserve the external host and request target at the proxy.
See [decision 0021](../research/decisions/0021-peer-trust-and-sync-protocol.md).

`federated-repo/*` grants two-way repository federation. Members exchange changes,
snapshots and referenced content on shared streams. A sender may also synchronize
federated repository configuration naming both sites, including creating a new
federated repository at the receiver.

`federated-repo/r` makes the issuer the sender and the redeemer the receiver.
The receiver may acquire shared content, events, snapshots and configuration.
A two-way repository grant takes precedence while present. Removing it restores
the original direction.

`platform-federation` lets a controller pair a follower and name it in a platform
federation connection group. The local controller manages that configuration.
Repository synchronization and identity synchronization each require their own
grants. P14 implements follower registration and configuration. Curation data
delivery belongs to P27.

`access-federation` trusts the peer as a potential source of identity changes.
The source registers active targets and selects the entities it sends. The target
authorizes receipt from a peer holding this grant. Token records travel without
the JWT. Passwords travel as hashes. Group filters select groups while permissions
retain their complete grants. Built-in users stay local, but a synchronized token
can refer to a local subject. See [decision 0025](../research/decisions/0025-platform-federation-and-topology.md).

`distribution` lets paired sites exchange edge role and location through signed
pairing and status operations. The source may supply public bundle-signing keys
and deliver release bundles to the edge under [decision 0023](../research/decisions/0023-release-bundles-and-distribution.md).
The peer transport authenticates the sending instance. The edge separately
verifies bundle signatures against its trusted keys.

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-PEER-01 | An unauthenticated caller reaches a peer operation. | The guard verifies before routing. Pairing alone uses a presented key and invitation (row 14). | `internal/app/peer.go`, `internal/federation/adapters/peer/server.go` | `TestAccPeerOperationsRefuseUnsignedAtStartUp`, `TestUnitMiddlewareRefusals`, `TestUnitPeerGuardWithoutStore`, `FuzzParseSignature`, `FuzzContentDigest`, `FuzzStructuredFields`, `FuzzParseVersion` | mitigated | — |
| T-PEER-02 | A request is forged or the method, target or body changes. | Verify Ed25519 over the method, absolute target and date. Require and check the signed content digest for a request carrying a body. | `internal/federation/core/peer/transport.go`, `internal/federation/core/peer/digest.go` | `TestUnitVerifyRequestRefusals`, `TestUnitContentDigest`, `TestUnitRFC9421Ed25519Vector` | mitigated | — |
| T-PEER-03 | A request is accepted twice, including across a restart or nodes sharing a database. | Atomically reserve the hash of caller ID and nonce through the end of the signed creation time's skew window. | `internal/federation/core/peer/transport.go`, `internal/federation/adapters/sql/peers.go` | `TestUnitReplayRefused`, `TestUnitReplayRace`, `TestAccRequestNoncesSurviveRestart` | mitigated | — |
| T-PEER-04 | Requests failing authentication consume persistent replay-cache entries. | Limit nonce length to 256 bytes. Insert its hash only after coverage, time, key, signature and digest checks succeed. | `internal/federation/core/peer/transport.go` | `TestUnitVerifyRequestRefusals` | mitigated | — |
| T-PEER-05 | The receiver admits a request outside its clock window. | Both signed creation time and HTTP Date must fall within five minutes of the receiver's clock. An explicit expiry must be in the future. | `internal/federation/core/peer/transport.go` | `TestUnitVerifyRequestRefusals` | mitigated | — |
| T-PEER-06 | A caller accepts a changed answer or one meant for another request. | Verify the expected peer's signature on status, date, digest and the original request's method, target and signature input. Check the response body against the signed digest. | `internal/federation/core/peer/transport.go`, `internal/federation/adapters/peer/client.go` | `TestUnitSignedResponse`, `TestUnitClientRejectsTamperedAnswer` | mitigated | — |
| T-PEER-07 | An HTTPS peer connection terminates at an untrusted endpoint. | Verify the TLS certificate chain and hostname. Separately verify peer message signatures. Row 37 covers the required URL scheme. | `internal/federation/adapters/peer/client.go`, `internal/platform/outbound/client.go` | `TestUnitClientTLSVerified`, `TestAccFixedOriginClientUsesLogicalTLSIdentityAndCopiedTrust` | mitigated | — |
| T-PEER-08 | Concurrent requests exhaust memory during peer authentication. | The listener applies the ingress limit before peer authentication. The peer guard also enforces its request-body cap. | `internal/app/router.go`, `internal/app/limits.go`, `internal/federation/adapters/peer/server.go` | `TestUnitMiddlewareRefusals`, `TestAccAPIUnauthenticatedBudget`, `TestAccAPILimitEveryOperationUnavailable`, `TestAccPeerIngressRefusesBeforeReading` | mitigated | — |
| T-PEER-09 | An unauthenticated caller changes a peer's compatibility status. | Record a major version only after verifying a non-bootstrap caller. On HTTPS, TLS protects the version header in transit. Row 37 tracks requiring HTTPS. | `internal/federation/adapters/peer/server.go`, `internal/federation/core/peer/transport.go` | `TestUnitMiddlewareVersionMismatch`, `TestUnitMiddlewareRefusals`, `TestUnitObserveVersion` | mitigated | — |
| T-PEER-10 | A verification error discloses secret material. | Map authentication refusals to fixed messages. The verifier and middleware omit signing material from those errors and responses. | `internal/federation/adapters/peer/server.go`, `internal/federation/core/peer/transport.go` | `TestUnitMiddlewareRefusals`, `TestUnitVerifyRequestRefusals` | mitigated | — |
| T-PEER-11 | A proxy rewrite causes the receiver to authenticate a different target. | Reconstruct the absolute external target including the request path and query. The peer signature must cover that target. Configure the proxy to preserve or set the external authority. | `internal/federation/adapters/peer/server.go`, `internal/federation/core/peer/transport.go` | `TestUnitTargetURI`, `TestUnitMiddlewareRefusals` | mitigated | — |
| T-PEER-12 | A spent or expired invitation establishes a second trust relationship. | Expire the token after 300 seconds. Store a nonce hash and claim it before calling the issuer. An issuer can repeat its answer for the same identity and key while the token is valid. | `internal/federation/core/pairing/service.go`, `internal/federation/core/pairing/token.go` | `TestUnitRedeemRefusals`, `TestUnitAccept`, `TestAccPairingSQLite`, `TestAccPairingPostgres` | mitigated | — |
| T-PEER-13 | A modified invitation or the wrong issuer establishes trust. | Check the issuer's identity, key fingerprint, token signature and use case against the signed answer. Refuse local trust on mismatch and request remote cleanup. | `internal/federation/core/pairing/token.go`, `internal/federation/core/pairing/service.go` | `TestUnitTokenParse`, `TestUnitRedeemChecksTheAnswer`, `FuzzPairingTokenParse` | mitigated | — |
| T-PEER-14 | Initial pairing grants trust on the strength of a self-presented key alone. | Verify possession of the presented key, bind the caller ID, then consume the issuer's valid invitation for the grant in the transaction that records the peer. | `internal/federation/adapters/peer/server.go`, `internal/federation/core/pairing/service.go` | `TestUnitMiddlewarePairBootstrap`, `TestUnitPairServerRefusals`, `TestUnitAccept` | mitigated | — |
| T-PEER-15 | A pairing destination reaches an unauthorized private service. | The pairing management operation requires a current administrator. The peer client applies the outbound destination policy and pins allowed addresses. Private origins require explicit configuration. Known metadata destinations remain denied. | `internal/federation/core/pairing/administrator.go`, `internal/federation/module_pairing.go`, `internal/app/peer.go`, `internal/federation/adapters/peer/client.go`, `internal/platform/outbound/policy.go` | `TestUnitPairingAdministrator` (`internal/federation/core/pairing`), `TestUnitDestinationPolicyRetainsPrivateAndMetadataBoundaries`, `TestAccFixedOriginClientPinsDNSAndNeverRedirectsWrites` | mitigated | — |
| T-PEER-16 | A peer sends or receives repository events outside its membership or grant direction. | Check use case, stream membership and direction. Re-read trust inside the apply transaction. The persistent receiving-only direction takes effect again when two-way trust ends. | `internal/federation/core/sync/engine.go`, `internal/federation/core/sync/receive.go`, `internal/federation/core/federated/receiver.go` | `TestUnitRefusals`, `TestUnitReceivingOnlyPairDirection`, `TestUnitReceiverPeerAuthorizationIgnoresMaliciousMode` | mitigated | — |
| T-PEER-17 | A peer reads unshared content by checksum. | Require a reference from a stream this registry is authorized to send that peer. Missing content and an ineligible reference give the same result. | `internal/federation/core/sync/blobs.go` | `TestUnitRefusals`, `TestUnitBlobServedPastAStreamRefusedInThatDirection` | mitigated | — |
| T-PEER-18 | A peer supplies different bytes or a different size for a pending artifact. | Verify the fetched digest and declared size before publishing the reference. A failed reference remains pending for recovery. | `internal/federation/core/sync/receive.go`, `internal/federation/core/sync/blobs.go` | `TestUnitStreamBlobFetch`, `TestUnitFullSyncChecksEveryDeclaredSize`, `TestAccBlobSizeReceiveSQLite`, `TestAccBlobSizeReceivePostgres` | mitigated | — |
| T-PEER-19 | Malformed repository entries publish invalid items. | Skip unreadable entries, blank paths and conflicts the stream recognizes. The artifact item service checks the item, and the SQL store validates paths before persisting. Other apply errors propagate. | `internal/federation/core/federated/stream.go`, `internal/artifacts/core/item/federated.go`, `internal/artifacts/adapters/sql/content_items.go`, `internal/kernel/path.go` | `TestUnitStreamApplySkips`, `TestUnitApplyFederated`, `TestUnitSplitItemPath` | mitigated | — |
| T-PEER-20 | A duplicate, out-of-order or oversized batch changes the stream position. | Require contiguous entries and at most 1,000 per batch. Lock the applied position and return the expected sequence on conflict. | `internal/federation/core/sync/engine.go`, `internal/federation/core/sync/receive.go` | `TestUnitPushGapRefusedAndSenderRecovers`, `TestUnitConcurrentAppliersApplyOnce`, `TestUnitInvalidBatches` | mitigated | — |
| T-PEER-21 | An implausible event time affects conflict resolution and subsequent local timestamps. | Reject a batch beyond the configured clock allowance before advancing the receiver. | `internal/federation/core/federated/stream.go`, `internal/federation/core/sync/receive.go`, `internal/federation/core/sync/engine.go` | `TestUnitStreamConflictRule`, `TestUnitPeerEventTimeAdmission` | mitigated | — |
| T-PEER-22 | A peer's missing acknowledgements keep old outbox entries indefinitely. | Prune fully acknowledged entries and entries beyond the retention window. Flag a peer left behind for a full sync. | `internal/federation/core/sync/prune.go` | `TestUnitPruneKeepsUnacknowledgedAndFlags`, `TestUnitPruneExpiresAcrossPages` | mitigated | — |
| T-PEER-23 | A snapshot cursor discloses a page to another caller or from another stream. | Authorize the stream and match the saved snapshot's receiver and stream to the request. Refuse mismatch. The client also validates the stream on the returned page. | `internal/federation/core/sync/snapshot.go`, `internal/federation/adapters/peer/streamremote.go` | `TestUnitSnapshotRefusals`, `TestUnitStreamSnapshot`, `TestUnitSnapshotCursorBoundToStream` | mitigated | — |
| T-PEER-24 | An imported token-signing key authorizes local records or records from another peer. | Require the access grant for import. Keep public keys under peer-specific aliases and require a token record of the verified issuer's origin. Local signing uses its own key set. | `internal/federation/core/pairing/token_keys.go`, `internal/access/core/token/federated.go` | `TestUnitShareTokenKeys`, `TestUnitPairAccessFederationSharesKeys`, `TestUnitFederatedTokenKeys` | mitigated | — |
| T-PEER-25 | An Access Federation source replaces a built-in user. | The identity applier keeps built-in user records local through updates, overrides and full synchronization. Token records have their own trust boundary. | `internal/federation/core/accessfed/stream.go`, `internal/access/core/identitysync/applier.go` | `TestUnitApplierKeepsBuiltinUsersLocal` | mitigated | — |
| T-PEER-26 | An incoming bundle key replaces a trusted key under the same alias. | Require the distribution grant. Import public keys in one transaction. An occupied alias with a different fingerprint returns a conflict and rolls back the batch. | `internal/federation/core/pairing/trusted_keys.go` | `TestUnitReceiveTrustedKeys`, `TestUnitTrustedKeyServerRefusals`, `TestAccDistributionKeyPropagationSQLite` | mitigated | — |
| T-PEER-27 | A peer changes repository configuration without authority. | Check the current grant and direction in the transaction, both members in the supplied configuration, and compatibility with any existing repository. | `internal/federation/core/federated/sync.go`, `internal/federation/core/federated/receiver.go` | `TestUnitReceiverRefusals`, `TestUnitReceiverLocalWritesAndAuthority`, `TestUnitRepositoryServerAnswers` | mitigated | — |
| T-PEER-28 | A reader of the registry's database obtains the instance signing key. | The server requires a master key at startup. Seal `instance.private_key` with the purpose and instance ID as authenticated data. Reading the sealed key requires that keyring. | `cmd/artifactweave/main.go`, `internal/platform/store/sql/instance.go` | `TestUnitRequireMasterKey`, `TestAccSealedColumnsComplete`, `TestAccInstanceIDDoesNotUnsealPrivateKey` | mitigated | — |
| T-PEER-29 | A peer cancels another peer's trust or unrelated grants. | Select the peer from the verified caller and remove only the named use case. Remove the peer when its last grant is gone. | `internal/federation/adapters/peer/pair.go`, `internal/federation/core/pairing/service.go` | `TestUnitUnpair`, `TestUnitPairServerRefusals` | mitigated | — |
| T-PEER-30 | A compromised two-way repository member issues authorized changes. | Grant only to a member trusted with writes and configuration in the federation. Authentication identifies the member making a change. | `internal/federation/core/federated/receiver.go`, `internal/federation/core/federated/sync.go` | `TestUnitReceiverTrustDirections` | accepted | P13. A two-way writer necessarily controls the changes it originates. |
| T-PEER-31 | A restored or cloned member resumes against incompatible peer history. | Check the stream checkpoint and refuse divergent restored or cloned histories. | `internal/federation/core/sync/receive.go`, `internal/federation/core/sync/identity.go` | `TestUnitCloneIsRefused`, `TestUnitRestoredSenderIsRefused` | mitigated | — |
| T-PEER-32 | A compromised receiving-only member discloses the repository content shared with it. | Persist the one-way grant and restrict content to authorized streams. | `internal/federation/core/federated/receiver.go`, `internal/federation/core/sync/blobs.go` | `TestUnitReceivingOnlyPairDirection` | accepted | P13. Delivering repository data necessarily gives the receiver a copy. |
| T-PEER-33 | A compromised platform follower supplies misleading status about itself. | Bind follower identity during pairing. The controller owns connection groups and selects their follower IDs. | `internal/federation/core/pairing/followers.go`, `internal/federation/adapters/peer/status.go` | `TestUnitAddFollower` | accepted | P14. The controller relies on a follower's own authenticated status. |
| T-PEER-34 | A compromised Access Federation source supplies identity changes within its grant. | Grant only to a peer trusted as an identity authority. Preserve origin on imported token records and keep built-in user records local. | `internal/federation/core/accessfed/stream.go`, `internal/access/core/token/federated.go` | `TestUnitFederatedTokenKeys`, `TestUnitAccessStreamConvergesEveryEntityType` | accepted | P14. The grant delegates authority over federated identities and tokens. |
| T-PEER-35 | A compromised Distribution source supplies an additional verification key. | The distribution grant authorizes new public keys and protects occupied aliases. The edge trusts the source to choose legitimate keys. | `internal/federation/core/pairing/trusted_keys.go` | `TestUnitReceiveTrustedKeys` | accepted | P15. Trusting a source to distribute signing keys includes its choice of new keys. |
| T-PEER-36 | Someone other than the intended recipient obtains an unused pairing invitation. | Use a confidential administrative channel. Short expiry and one-time redemption limit the window, and the issuer binds the first redemption to an identity and key. | `internal/federation/core/pairing/service.go`, `internal/federation/core/pairing/token.go` | `TestUnitAccept`, `TestUnitRedeemRefusals` | accepted | P13. The invitation authorizes its first holder for the specified use case. |
| T-PEER-37 | A network peer connection lacks confidentiality. | Require HTTPS and verify the identity of the peer. | `internal/federation/adapters/peer/client.go` | `TestUnitClientTLSVerified`, `TestUnitPeerDestinationRequiresHTTPS` | mitigated | — |

### Workers sandbox

Each helper runs one execution at a time in a fresh goja runtime. The server handles
every network call exposed to a script and uses its own authorization and destination
checks. The helper process’s operating-system permissions matter if the interpreter
boundary fails. The [Workers runtime decision](../research/decisions/0026-workers-runtime.md#decision)
gives the configurable defaults. The [operator guide](../operations/workers.md#operating-workers)
describes how to restrict outbound hosts, select project hooks and disable a worker.

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-WRK-01 | A script accesses files, environment variables, processes or modules through JavaScript. | Each execution gets fresh goja globals and the documented context. The runtime omits Node APIs and general-purpose timers. The transpiler refuses imports. | `internal/workers/adapters/sandbox/host/exec.go`, `internal/workers/adapters/sandbox/host/context.go`, `internal/workers/adapters/sandbox/transpile.go` | `TestUnitHostNoNodeGlobals`, `TestUnitContextMembers`, `TestUnitTranspileRefusesImports` | mitigated | — |
| T-WRK-02 | An interpreter escape gives a script the helper process’s operating-system permissions. | The helper starts in an empty temporary directory with a cleared environment (Windows retains SYSTEMROOT). It runs under the registry OS identity, with that identity’s file and network permissions. The startup test verifies environment handling. | `internal/workers/adapters/sandbox/pool.go` | `TestUnitPoolEmptiesEnvironment` | to fix | [#2408](https://github.com/weaveplatform/artifactweave/issues/2408) tracks OS-enforced helper confinement. |
| T-WRK-03 | A worker’s JavaScript heap consumes registry memory. | The heap belongs to the helper. A watchdog interrupts when it measures retained growth over 64 MiB. The pool can kill and replace an unresponsive helper. See T-WRK-22 for transient growth and T-WRK-25 for work in the registry. | `internal/workers/adapters/sandbox/host/watchdog.go`, `internal/workers/adapters/sandbox/pool.go` | `TestUnitHostMemoryLimit`, `TestUnitPoolServerHeapUnaffected`, `TestUnitPoolKillsAfterBreach` | mitigated | — |
| T-WRK-04 | A worker monopolizes CPU or keeps a helper busy indefinitely. | The helper measures process CPU (1 s), bounds each uninterrupted JavaScript call (5 s), and enforces an overall deadline (20 s). The server kills a helper still awaiting a result 100 ms after a breach or the deadline. | `internal/workers/adapters/sandbox/host/watchdog.go`, `internal/workers/adapters/sandbox/host/exec.go`, `internal/workers/adapters/sandbox/pool.go` | `TestUnitHostCPULimit`, `TestUnitHostCallTimeout`, `TestUnitHostDeadline`, `TestUnitPoolHelperFaults` | mitigated | — |
| T-WRK-05 | JavaScript recursion or workers triggering one another exhaust execution capacity. | goja caps the JavaScript stack at 1,000 frames. Platform calls carry the worker chain. The engine skips a worker already on it or beyond the default nesting depth of five. | `internal/workers/adapters/sandbox/host/exec.go`, `internal/workers/core/runctx/platform.go`, `internal/workers/core/execute/engine.go` | `TestUnitHostCallDepth`, `TestUnitChainCarriedOnPlatformCalls`, `TestUnitEngineCallChain` | mitigated | — |
| T-WRK-06 | Oversized event data, results or HTTP responses consume memory. | The pool checks the 100 KiB JSON payload limit before queueing and on the result value. Both HTTP clients cap response bodies at 8 MiB and also check the size of the encoded reply (DV-214). | `internal/workers/adapters/sandbox/pool.go`, `internal/workers/core/runctx/http.go`, `internal/workers/core/runctx/platform.go`, `internal/workers/core/runctx/services.go` | `TestUnitPoolPayloadLimits`, `TestUnitHostResultTooLarge`, `TestUnitPlatformHTTPInProcess`, `TestUnitAxiosStatusRejects` | mitigated | — |
| T-WRK-07 | Malformed or out-of-turn pipe messages are processed as part of the current execution. | The reader validates frame length (8 MiB maximum), JSON types and message type. The pool checks the execution ID, cache-miss order and hash, increasing call IDs, and the breach and result sequence before dispatch. It kills and replaces a helper that sends a malformed, out-of-order or idle frame. | `internal/workers/adapters/sandbox/protocol.go`, `internal/workers/adapters/sandbox/pool.go`, `internal/workers/adapters/sandbox/host/context.go` | `TestUnitProtocolRefusesMalformedFrames`, `TestUnitProtocolRefusesOversizedFrame`, `TestUnitHelperMessageLifecycle`, `TestUnitPoolHelperFaults`, `TestUnitPoolMessageFaultRecovery`, `TestUnitHostContextCallAtBreach`, `FuzzReadFrame` | mitigated | [#2409](https://github.com/weaveplatform/artifactweave/issues/2409) |
| T-WRK-08 | A helper asks the registry for a service its script could not legitimately use. | The server chooses the execution’s services, dispatches known service and method pairs, and enforces the destination, credential and test-mode checks there. T-WRK-07 covers frame association. | `internal/workers/adapters/sandbox/pool.go`, `internal/workers/core/runctx/services.go`, `internal/workers/core/runctx/axios.go`, `internal/workers/core/runctx/platform.go` | `TestUnitPoolAnswersContextCalls`, `TestUnitAxiosAllowList`, `TestUnitPlatformHTTPRefusesForeignOrigin`, `TestUnitPlatformHTTPTestRunRefusesWrites` | mitigated | — |
| T-WRK-09 | Concurrent executions occupy every helper and delay hooked requests. | The pool defaults to `min(4, GOMAXPROCS)` helpers. The per-instance single-worker slot and FIFO helper queue share a 30 s wait budget. Queue timeout fails the execution. A before-action logs the failure and lets the request continue to other checks. Ten counted failures in ten minutes trigger back-off. Queue timeouts and test runs do not count. | `internal/workers/adapters/sandbox/pool.go`, `internal/workers/core/execute/engine.go`, `internal/workers/core/gate/gate.go` | `TestUnitPoolConcurrencyAndQueueTimeout`, `TestUnitEngineSingleFlight`, `TestUnitEngineBackoff`, `TestUnitGateCombinesInKeyOrder` | mitigated | — |
| T-WRK-10 | Repeated helper startup failures cause a restart loop. | After three failed starts in a row, the pool fails waiting executions and reports unready. A new run or pool activation permits another round. An individual running helper that exits is replaced. | `internal/workers/adapters/sandbox/pool.go` | `TestUnitPoolStartFailures`, `TestUnitPoolReplacesExitedHelper` | mitigated | — |
| T-WRK-11 | An outbound HTTP request reaches a prohibited destination. | The allow-list starts empty. Only an exact origin can authorize a private address. The worker client refuses this instance’s base origin. Address checks refuse loopback, link-local and known metadata destinations, validate every DNS answer and dial a checked address. | `internal/workers/core/runctx/axios.go`, `internal/workers/core/runctx/runctx.go`, `internal/platform/outbound/policy.go`, `internal/platform/outbound/client.go` | `TestUnitAxiosAllowList`, `TestUnitAxiosRefusesLoopbackMetadataAndSelf`, `TestUnitDestinationPolicyRetainsPrivateAndMetadataBoundaries`, `TestAccFixedOriginClientPinsDNSAndNeverRedirectsWrites` | mitigated | — |
| T-WRK-12 | A redirect changes the destination authorized for a worker request. | The fixed-origin client follows GET and HEAD redirects only on the original origin, rechecking destination policy. It refuses write redirects. The transport test exercises a successful same-origin read and checks that the foreign destination receives no request. | `internal/workers/core/runctx/axios.go`, `internal/platform/outbound/client.go` | `TestAccFixedOriginClientPinsDNSAndNeverRedirectsWrites` | mitigated | — |
| T-WRK-13 | A platform call reaches another instance or inherits authority from its triggering request. | The service validates the URL against the local base origin and invokes this instance’s router in process. The inner request gets the worker token and a fresh routing context. | `internal/workers/core/runctx/platform.go` | `TestUnitPlatformHTTPRefusesForeignOrigin`, `TestUnitPlatformHTTPInProcess`, `TestUnitPlatformCallsDropTheOuterRequestsValues` | mitigated | — |
| T-WRK-14 | An execution token grants rights beyond its creator’s current platform permissions or outlives the run. | On first use, the server checks the creator’s account and issues an ordinary revocable token with `applied-permissions/user`. It expires by the execution deadline plus one minute. The server requests revocation when the execution closes. API authorization checks the creator’s current grants. | `internal/workers/core/runctx/services.go`, `internal/workers/core/runctx/platform.go` | `TestUnitPlatformTokenLazyAndRevoked`, `TestAccWorkerContextPlatformHTTP` | mitigated | — |
| T-WRK-15 | A user who can trigger approved worker code causes a write with its creator’s permissions. | An authorized repository operation can trigger a matching hook. Any signed-in user may supply the input to a shared generic worker or rerun a shared worker on a recorded payload. The script receives its creator’s authority. Its author must restrict which inputs may lead to privileged actions. | `internal/workers/core/runs/runs.go`, `internal/workers/core/runctx/services.go` | `TestUnitExecuteAuthorisation`, `TestUnitRerun`, `TestAccWorkerContextPlatformHTTP` | accepted | P18. Sharing delegates the actions the author chose to expose. Review caller-controlled inputs and the creator’s permissions. |
| T-WRK-16 | A test changes platform data through the platform client or persists worker state. | Test mode refuses every platformHttp method except GET, HEAD and OPTIONS, before dispatch. The engine skips saving staged state. Outbound integrations still receive ordinary allow-list checks during a test. | `internal/workers/core/runctx/platform.go`, `internal/workers/core/runctx/axios.go`, `internal/workers/core/execute/engine.go` | `TestUnitPlatformHTTPTestRunRefusesWrites`, `TestUnitEngineState` | mitigated | — |
| T-WRK-17 | A project worker runs a repository hook outside its project’s reach or registers for a token action. | Save-time checks and runtime selection restrict repository hooks to owned repositories and eligible local or remote repositories shared with the project. Project actions exclude token hooks. These checks govern selection of hooks. Platform API calls use T-WRK-14 and T-WRK-15. | `internal/workers/core/definitions/reach.go`, `internal/workers/core/definitions/definitions.go`, `internal/workers/core/execute/engine.go` | `TestUnitCreateRefusesReposOutsideProject`, `TestUnitEngineProjectReach`, `TestAccWorkersProjectReachOverStores`, `TestUnitProjectAdministrators` | mitigated | — |
| T-WRK-18 | Worker secret values appear in stored definitions, API reads, console output or recorded results and errors. | The store seals configured secrets under their purpose and row identity when a keyring is configured. Definition reads return names. The engine masks saved, staged and Chain secrets and the issued platform token in retained results, errors, debug logs and returned console lines. It includes values resolved during the run across rotation and omits script output when configured secrets cannot be read. T-WRK-20 covers input. | `internal/workers/adapters/sql/workers.go`, `internal/workers/core/runctx/services.go`, `internal/workers/core/execute/engine.go`, `internal/workers/core/execute/record.go` | `TestAccWorkerSecretsSealedAtRest`, `TestUnitDefinitionsV1RoundTrip`, `TestUnitAllAccessibleWorkerSecretsRedacted`, `TestUnitEngineRedactsSecrets`, `TestUnitEngineSecretsUnreadable` | mitigated | [#2410](https://github.com/weaveplatform/artifactweave/issues/2410) |
| T-WRK-19 | Worker or repository data reaches an external recipient. | The allow-list controls destinations. A listed recipient may receive any data the worker can read. Grant each destination with the worker authors, accessible secrets and repository data in mind. | `internal/workers/core/runctx/axios.go` | `TestUnitAxiosAllowList` | accepted | P18. The operator deliberately trusts listed recipients with the data that approved workers send. |
| T-WRK-20 | Sensitive event data persists in history or a history entry exceeds its configured budget. | History is off by default. SQL seals new retained inputs with the configured keyring. Without a keyring, operators protect the database and backups. Existing rows age out under normal retention (15 days and 100 entries per worker by default). History lists metadata and redacted diagnostics. Authorized reruns use the exact retained input. The 130 KiB default bounds the combined input, encoded result, encoded logs and error message on success and failure. | `internal/workers/core/execute/record.go`, `internal/workers/adapters/sql/workers.go`, `internal/workers/core/runs/runs.go`, `internal/workers/core/history/prune.go` | `TestUnitWorkerHistoryEntryBounds`, `TestUnitWorkerHistoryRetentionContract`, `TestAccWorkerHistoryInputAtRest`, `TestUnitHistoryWire`, `TestUnitPruneHistory` | mitigated | [#2410](https://github.com/weaveplatform/artifactweave/issues/2410) |
| T-WRK-21 | An authorized before-action stops every matching upload or download. | An administrator in the worker’s scope can save a before-action that returns STOP (DV-215). A successful STOP does not count toward back-off. Save the worker with `enabled: false` to restore service. | `internal/workers/core/gate/gate.go`, `internal/workers/core/execute/engine.go`, `internal/workers/core/definitions/definitions.go` | `test/acceptance/features/workers_hooks.feature`, `test/acceptance/features/workers_integrated.feature` | accepted | P18. Enforcing a before-action decision requires honoring an authorized STOP until an administrator disables or changes the worker. |
| T-WRK-22 | Retained heap growth exceeds the configured cap between measurements. | The watchdog samples every 10 ms. When it observes retained growth at twice the cap it exits the helper. This is a reaction threshold. The instantaneous peak also depends on allocation and collection between samples. | `internal/workers/adapters/sandbox/host/watchdog.go` | `TestUnitHostHardMemoryExit` | accepted | P18. Sampled enforcement permits transient growth. Size the deployment for that headroom across active helpers. |
| T-WRK-23 | A before-action intended as a required policy check fails to decide. | When a worker fails, times out or is blocked, the registry continues with the remaining checks and its normal authorization. Mandatory access restrictions belong in registry permissions. | `internal/workers/core/gate/gate.go`, `internal/workers/core/execute/engine.go` | `TestUnitGateCombinesInKeyOrder`, `TestUnitEngineSingleFlight` | accepted | P18. Continuing the operation preserves registry availability when the hook cannot decide. Registry permissions still apply. |
| T-WRK-24 | The authority of an execution exceeds that of the person who supplied its code. | Source revisions and tests supplying code for a saved key require existing administrator admission, full execution scope and, for a project administrator, the recorded creator. Any platform administrator may supply code, as 7.x's Update Worker asks only for Platform Admin ([#2505](https://github.com/weaveplatform/artifactweave/issues/2505)): the code runs with the creator's permissions, which cannot exceed a platform administrator's. Updates compare decoded-source hashes under the worker row lock. The platform handler checks the creator’s current permissions. | `internal/workers/core/definitions/definitions.go`, `internal/workers/core/runs/runs.go`, `internal/workers/core/runctx/services.go` | `TestUnitWorkerCodeUpdateAuthority`, `TestUnitWorkerKeyedTestAuthority`, `TestAccWorkerEffectiveCodeAuthority`, `TestAccWorkerContextPlatformHTTP` | mitigated | [#2411](https://github.com/weaveplatform/artifactweave/issues/2411). Shared invocation of approved code is covered by T-WRK-15. |
| T-WRK-25 | Concurrent context calls consume resources in the registry. | The pool admits eight service calls per execution and immediately refuses additional calls with `too many requests in flight`. Each admitted call retains its slot until service work returns, including after failure or cancellation. | `internal/workers/adapters/sandbox/pool.go`, `internal/workers/core/runctx/services.go` | `TestUnitWorkerContextCallBound`, `TestUnitWorkerContextCallCapacityRecovery` | mitigated | — |


### Evidence and provenance

Evidence is a signed statement stored beside its subject. The server decides once, at
upload, whether the signature is one the administrator trusts, and answers that as
`verified` ([research 46](../research/46-evidence.md),
[operator guide](../operations/evidence.md)).

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-EVD-01 | Forged evidence: a changed payload, a signature by a key or signer nobody trusted, or a statement about another file is uploaded to make a subject look approved. | Refuse a statement whose digest is not the subject's. Mark evidence verified only for a signature of an uploaded trusted key, or a bundle that a configured trust root verifies and a signer rule matches. Store everything else unverified with its reason. A server key pair is not a trusted key. | `internal/evidence/core/verify/verify.go`, `internal/evidence/core/service/create.go` | `TestUnitJudgeEnvelope`, `TestUnitJudgeBundle`, `TestAccEvidenceStoresUnverifiedWithReason`, `TestAccEvidenceRefusesBadStatement` | mitigated | — |
| T-EVD-02 | A stolen signing key signs evidence that verifies. | Removing the trusted key, or the signer rule, stops later uploads from verifying. A revocation hides evidence already stored. | `internal/evidence/core/service/revoke.go` | `TestAccEvidenceVerdictIsFixed`, `TestAccRevokeHidesAndKeeps` | accepted | A verdict is decided once and never again (owner decision 64), so evidence the key signed before its removal stays verified until someone revokes it. The server cannot tell which uploads the thief made. P23, @ShocOne |
| T-EVD-03 | A signer rule that matches too much trusts a signer the administrator did not mean. | Compare the issuer and a `subject` exactly. Anchor a `subject_regexp` so that it must match the whole subject. Refuse a start with a rule that is malformed, or with any rule and no trust root. | `internal/evidence/core/verify/signers.go`, `internal/app/config/evidence.go` | `TestUnitSignerRules`, `TestUnitEvidenceSignerRulesStart`, `TestUnitEvidenceTrustedSigners` | mitigated | An expression the administrator writes too widely, such as `.*`, is theirs: the guide says to write the narrowest rule. |
| T-EVD-04 | A dishonest federated member sends a verdict, or describes a document as something its signed statement does not say. | Each member decides its own verdict with its own trust and ignores one that arrives. It indexes a document only where the statement names the content beside it, and only when the predicate type, slug, category, stage and attachments are the statement's. | `internal/evidence/core/lifecycle/judge.go`, `internal/artifacts/core/item/federated.go` | `TestUnitJudgeJobOutcomes`, `TestUnitEvidenceUnjudged`, `TestAccFederatedEvidenceSQLite` | mitigated | The creator, the creation time and the provider are not in the signed statement and are the sending member's word (ruling R13). A paired member is trusted for them. |
| T-EVD-05 | Disclosure through ids and counts: a caller learns that evidence or a subject exists from an id, a total or a page length. | Show a record only to a caller who may read its subject. Answer one 404 by id for evidence that is unknown, unreadable, revoked or about replaced content. Pass over unreadable records in a search without counting them, and send no total. Count only readable evidence in GraphQL's `totalCount`, and answer a release bundle version the caller may not read the same whether or not it exists. | `internal/evidence/core/reader/reader.go`, `internal/gateway/onemodel`, `internal/releases/core/bundlev2/read.go` | `TestAccEvidenceByIDHidesTheReason`, `TestAccEvidenceSearchPagesByPermission`, `TestAccOneModelPermissions`, `TestAccOneModelReleaseBundlePermissions` | mitigated | An id is the SHA-256 of the evidence file's repository and path, so it is no secret; the permission check is the control. |

### Credential theft

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-CRED-01 | Logs disclose credentials. | Redact sensitive request fields before writing the access log. | `internal/platform/httpkit/middleware/middleware.go` | `TestUnitAccessLogNamesTheUserAndRedacts` | mitigated | — |
| T-CRED-02 | Upstream failures disclose passwords in error messages. | Return classified failures and discard private transport text. | `internal/platform/outbound/client.go` | `TestUnitFixedOriginBodyAndNetworkErrorsDiscardPrivateText`, `TestAccFixedOriginClientTimeoutAndBodyErrorsRemainSafe` | mitigated | — |
| T-CRED-03 | Repository views expose configured secrets. | Mask both repository views and descriptor output. | `internal/artifacts/api/repo/views.go`, `internal/artifacts/api/repo/descriptor.go` | `TestUnitMaskedAndRestoreSecrets`, `TestUnitDescriptorIsTheMaskedHTTPRepoDescriptor` | mitigated | — |
| T-CRED-04 | Database copies expose secret columns. | Seal sensitive values under the configured key and retain the column inventory. | `internal/app/adapters/sql/reseal.go` | `TestAccSealedColumnsComplete` | mitigated | — |
| T-CRED-05 | Terraform state exposes credentials. | Restrict access to state and its backups. | — | — | accepted | The operator controls the state backend and exported copies. @ShocOne |

### Supply-chain substitution

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-SUP-01 | Uploaded bytes differ from their checksum. | Check the calculated digest before publishing. | `internal/artifacts/core/item/item.go` | `TestUnitDeployChecksums`, `TestAccSearchBadChecksum` | mitigated | — |
| T-SUP-02 | Checksum deploy copies inaccessible content. | Recheck the source read grant at publication. | `internal/artifacts/core/item/item.go` | `TestAccChecksumDeployNeedsRead`, `TestUnitChecksumDeployRechecksSourceReadAtPublication` | mitigated | — |
| T-SUP-03 | An upstream poisons cached content. | Reject integrity or protocol failures. An upstream supplying plausible bytes with matching digests remains trusted. | `internal/artifacts/core/remote/fill.go` | `TestAccPolicyIntegrityAndProtocolFailuresNeverServeStale`, `TestAccRemoteArchiveAndHTMLRejectionDoNotPoisonCache` | mitigated | — |
| T-SUP-04 | Layout translation escapes the target path. | Validate layout rules and translated paths. | `internal/artifacts/core/layout/layout.go` | `FuzzLayoutCompile`, `FuzzLayoutTranslate` | mitigated | — |
| T-SUP-05 | Archive entries escape their destination. | Clean entry paths before extraction. | `internal/platform/archive/archive.go`, `internal/artifacts/core/item/archive.go` | `TestUnitClean`, `FuzzArchiveClean`, `FuzzExplode` | mitigated | — |
| T-SUP-06 | Archive inflation exhausts resources. | Limit expanded data during scans and extraction. | `internal/platform/archive/archive.go`, `internal/artifacts/core/item/archive.go` | `TestUnitExplodeLimits`, `TestUnitReadFileInflationBudget`, `FuzzArchiveScan` | mitigated | — |

### Authorization bypass

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-AUTHZ-01 | Include and exclude rules disagree. | Evaluate permission patterns on repository paths. | `internal/access/core/authz/authz.go` | `TestAccPermissionsViewEvaluatesPatterns`, `FuzzPatternMatch`, `FuzzPatternMatchAllBelow` | mitigated | — |
| T-AUTHZ-02 | A wildcard target grants the wrong repository class. | Evaluate ANY, ANY LOCAL and ANY REMOTE against repository type and compare visibility decisions. | `internal/access/core/authz/authz.go` | `TestUnitVisibleReposDescribesIsRepoVisible` | mitigated | — |
| T-AUTHZ-03 | A token widens its issuer’s grants. | Intersect grants with token scope and current project limits. | `internal/kernel/scope.go` | `FuzzParseScope`, `TestUnitScopeNarrows`, `TestAccProjectContentTokenCeilingsAndRevocation` | mitigated | — |
| T-AUTHZ-04 | A project key prefix confuses project identities. | Resolve membership against the selected project and check the exact project assignment. | `internal/access/core/project/assignments.go` | `TestUnitProjectAssignedRolesKeepMembershipAndProjectBoundaries`, `TestUnitProjectKey` | mitigated | — |
| T-AUTHZ-05 | Anonymous access exposes cached private items. | Apply repository authorization to reads, storage lists and search results. | `internal/artifacts/core/item/read.go` | `TestAccGenericRemoteAuthorizationAndRevocation`, `TestAccStorageListAnonymous`, `TestAccSearchAQLAnonymous` | mitigated | — |

### Denial of service

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-DOS-01 | Large request bodies consume memory. | Cap management reads and preserve protocol limits on content streams. | `internal/platform/httpkit/middleware/middleware.go` | `TestAccEveryBodyRouteIsBounded` | mitigated | — |
| T-DOS-02 | AQL consumes unbounded work. | Limit nesting and execution time. | `internal/artifacts/core/aql/parse.go` | `TestUnitNestBudget`, `TestAccSearchAQLTimeout`, `FuzzAQLParse` | mitigated | — |
| T-DOS-03 | Concurrent virtual requests repeat metadata work. | Coalesce concurrent cache fills for the same key. | `internal/artifacts/core/virtual/cache.go` | `TestUnitCacheSingleFlight` | mitigated | — |
| T-DOS-04 | Webhook retries amplify traffic. | A failed event gets a fixed number of tries (`webhooks.retry_count`, 5) with a fixed wait between them (`webhooks.retry_wait`, 10s), only for a 5xx answer or a request that could not be sent. A subscription sends one event at a time. | — | — | accepted | Delivered in P19a; the limits are an operator's setting. |
| T-DOS-05 | Slow bodies retain permits. | Apply one deadline from the first bounded read. Streaming uploads retain admission and protocol limits but have no whole-body deadline. | `internal/platform/httpkit/middleware/body_deadline.go`, `internal/app/limits.go` | `TestAccStalledBodyIsEnded`, `TestAccStalledBodyFreesItsPermit`, `TestAccStreamingUploadOutlivesTheBodyDeadline` | mitigated | — |
| T-DOS-06 | Traffic exhausts admission capacity. | Limit process concurrency, expensive operations and principal budgets while preserving probes and recovery. | `internal/app/limits.go` | `TestAccOverloadAnswersWhilePermitsAreHeld`, `TestAccOverloadExpensiveLane`, `TestAccExpensiveDeadlineFreesItsPermit`, `TestAccAdmissionCountsExactlyUnderConcurrentClients` | mitigated | — |

### Multi-tenancy

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-TEN-01 | Project roles expose another tenant’s content. | Require membership and honor token ceilings and revocation. | `internal/access/core/project/assignments.go` | `TestUnitProjectAssignedRolesKeepMembershipAndProjectBoundaries`, `TestAccProjectContentTokenCeilingsAndRevocation` | mitigated | — |
| T-TEN-02 | A share survives repository reassignment. | Resolve the current repository binding and explicit shares. | `internal/access/core/project/repositories.go` | `TestAccProjectRepositoryBindingsSharesAndRecreation` | mitigated | — |
| T-TEN-03 | Concurrent uploads bypass storage quotas. | Apply project and storage limits when committing changes. | `internal/access/core/project/quota.go` | `TestAccProjectQuotaHTTP`, `TestAccProjectQuotaCompetingMutations`, `TestAccStorageQuotaComposition` | mitigated | — |

### Signed URL and CDN leakage

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-URL-01 | Client logs, proxies or CI retain signed links. | Redact URLs outside the service. CDN links expire at window end plus the configured lifetime. | — | — | accepted | External logs are controlled by the operator. Anyone with the URL can reuse it during that period. @ShocOne |
| T-URL-02 | Front Door serves cached or stale objects beyond origin expiry. | Account for the signing window, lifetime, edge cache and stale responses during origin errors. | `internal/platform/cdn/cdntest/frontdoor_test.go` | `TestAccFrontDoorCachesOnTheFullURL` | accepted | Operators select the edge and its freshness policy. @ShocOne |
| T-URL-03 | An edge ignores signed parameters in its cache key. | Include the complete signed URL in the cache key. | `internal/platform/cdn/cdntest/frontdoor_test.go` | `TestAccFrontDoorCachesOnTheFullURL` | accepted | The operator controls deployed cache settings. @ShocOne |
| T-URL-04 | Unsigned reads reach a public Cloud CDN origin. | Restrict the bucket to the cache fill identity. | `internal/platform/cdn/cdntest/cdntest_test.go` | `TestAccCloudCDNEdgeRefusesBadSignatures` | accepted | The operator must configure bucket access independently of edge verification. @ShocOne |
| T-URL-05 | Redirects carry registry credentials to another host. | Strip credentials on outbound archive redirects. Clients following signed download redirects must drop registry credentials including X-JFrog-Art-Api. | `internal/artifacts/adapters/http/items.go` | `TestAccGalaxyCDNArchiveStripsCredentialsAndHonorsPatterns`, `TestAccRedirectResponse` | mitigated | — |

### Outbound trust: revocation and proxies

| ID | Threat | Control | Code | Test | Disposition | Reason, owner or issue |
|---|---|---|---|---|---|---|
| T-OUT-01 | Upstream connections accept a revoked server certificate. | Check issuer-signed local lists and retire pooled connections on reload. | `internal/artifacts/adapters/upstream/client.go`, `internal/platform/revocation/set.go` | `TestUnitCheck`, `TestUnitUpstreamRevocation` | mitigated | — |
| T-OUT-02 | LDAP connections accept a revoked server certificate. | Check issuer-signed local lists and retire pooled connections on reload. | `internal/access/adapters/ldap/client.go`, `internal/platform/revocation/set.go` | `TestUnitCheck`, `TestUnitLDAPRevocation` | mitigated | — |
| T-OUT-03 | Mail connections accept a revoked server certificate. | Check issuer-signed local lists and retire pooled connections on reload. | `internal/platform/mail/sender.go`, `internal/platform/revocation/set.go` | `TestUnitCheck`, `TestUnitSenderRevocation` | mitigated | — |
| T-OUT-04 | OIDC connections accept a revoked server certificate. | Check issuer-signed local lists and retire pooled connections on reload. | `internal/access/core/idtoken/idtoken.go`, `internal/platform/revocation/set.go` | `TestUnitCheck`, `TestUnitVerifierRevocation` | mitigated | — |
| T-OUT-05 | Peer and pairing connections accept a revoked server certificate. | Check issuer-signed local lists and retire pooled connections on reload. | `internal/federation/adapters/peer/client.go`, `internal/platform/revocation/set.go` | `TestUnitCheck`, `TestUnitPeerClientRevocation` | mitigated | — |
| T-OUT-06 | Push connections accept a revoked server certificate. | Check issuer-signed local lists and retire pooled connections on reload. | `internal/federation/adapters/pushhttp/factory.go`, `internal/platform/revocation/set.go` | `TestUnitCheck`, `TestUnitPushRevocation` | mitigated | — |
| T-OUT-07 | Worker connections accept a revoked server certificate. | Check issuer-signed local lists and retire pooled connections on reload. | `internal/workers/core/runctx/axios.go`, `internal/platform/revocation/set.go` | `TestUnitCheck`, `TestUnitAxiosRevocation` | mitigated | — |
| T-OUT-08 | A certificate has no applicable list. | Configure local lists per issuer. Trust anchors are excluded. | `internal/platform/revocation/set.go` | `TestUnitCheck` | accepted | The check is opt-in and an issuer with no list receives no revocation check. @ShocOne |
| T-OUT-09 | Public authorities lack a practical local list. | Plan list distribution independently of server connections. | `internal/platform/revocation/set.go` | `TestUnitCheck` | accepted | No online OCSP lookup or list download occurs. @ShocOne |
| T-OUT-10 | Other clients do not consult local lists. | Manage trust separately for cloud SDKs, KMS, S3-compatible stores and PostgreSQL. | — | — | accepted | Those clients own their transport configuration. @ShocOne |
| T-OUT-11 | New clients omit the check. | Check the outbound TLS inventory and service wiring. | `internal/layout/tls_clients_test.go` | `TestUnitOutboundTLSClients`, `TestAccRevocationConfigured` | mitigated | — |
| T-OUT-12 | A configured list expires. | Refuse affected connections until the operator supplies a current list. | `internal/platform/revocation/set.go` | `TestUnitCheck` | mitigated | — |
| T-OUT-13 | A proxy disregards the CONNECT target. | Use trusted proxies and verify destination identity. | `internal/platform/outbound/client.go` | `TestAccFixedOriginProxyPinsDestinationAndSeparatesAuthentication` | accepted | A proxy controls its onward connection. @ShocOne |
| T-OUT-14 | An HTTP proxy sees origin authorization. | Use a trusted proxy and encrypted origin transport. | `internal/platform/outbound/client.go` | `TestAccFixedOriginProxyRefusalsStaySeparateFromDestination` | accepted | A plaintext forward proxy sees origin headers. @ShocOne |
| T-OUT-15 | NTLM does not authenticate the proxy server. | Establish proxy identity independently. | — | — | accepted | NTLM alone provides no proxy identity guarantee. @ShocOne |
| T-OUT-16 | Unlisted provider metadata addresses remain reachable. | Restrict egress to permitted destinations. | `internal/platform/outbound/policy.go` | `TestUnitDestinationPolicyRetainsPrivateAndMetadataBoundaries` | accepted | Provider-specific networks require deployment controls. @ShocOne |

## Mitigations already decided

See decisions [0005](../research/decisions/0005-authentication-and-tokens.md),
[0006](../research/decisions/0006-authorization-native-permission-model.md),
[0017](../research/decisions/0017-sealed-columns-and-master-key.md),
[0029](../research/decisions/0029-cdn-delivery-and-download-redirect.md) and the body and
upload limits in [0004](../research/decisions/0004-storage-sql-metadata-and-blobs.md).

## Review

| Date | Reviewer | Scope | Outcome |
|---|---|---|---|
