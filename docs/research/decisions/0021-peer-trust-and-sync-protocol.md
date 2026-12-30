# 0021: Peer trust and sync protocol

Checked against: Artifactory 7.161.32 and the 7.161.26 source ([research 40](../40-federated-repositories-7x.md))

Status: Accepted

Implementation status (2026-11-30): **peer tasks delivered; P13 qualified on merged main** ([P13 qualification record](../../implementation/plan.md#p13-qualification-record)).
The decision below records the protocol contract. The peer API's wire contract is specified
([PEER-01](https://github.com/weaveplatform/artifactweave/issues/1925), **Wire contract**
below): `api/src/peer/` generates its server and client. The signed transport is
implemented ([PEER-03](https://github.com/weaveplatform/artifactweave/issues/1927),
**Transport** below): no request under the peer prefix reaches a handler without a paired
peer's valid signature, except `POST /pair`, verified with the key its body presents.
**Pairing** is implemented ([PEER-02](https://github.com/weaveplatform/artifactweave/issues/1926)):
the service_trust endpoints and the peer API's `POST` and `DELETE /pair`. **Ordered
outbox** delivery is implemented
([PEER-04](https://github.com/weaveplatform/artifactweave/issues/1928),
`internal/federation/core/sync`): push and pull of `streams/{stream}/events`,
acknowledged cursors, `GET /blobs/{sha256}`, failed binaries with back-off retry, and
pruning that flags a peer left behind for a full sync. **Full sync** is implemented
([PEER-05](https://github.com/weaveplatform/artifactweave/issues/1929)): `GET
streams/{stream}/snapshot`, the receiver's fallback and `full_sync_runs`. FED-02
([#1931](https://github.com/weaveplatform/artifactweave/issues/1931)) registers
`repo:<key>`, so a stream answers 404 unless it is a federated repository's and the
caller one of its members. FED-01 serves `PUT /repositories/{repoKey}`,
[#1949](https://github.com/weaveplatform/artifactweave/issues/1949) serves `GET /status`
and reads every paired peer's status periodically (**Wire contract** below), and FED-04
([#1932](https://github.com/weaveplatform/artifactweave/issues/1932)) adds `POST
streams/{stream}/resync`, through which a member's `fullSync` asks another to resynchronise
from it, completing those peer operations. The FED-07 extension below uses the coordinated-exclusion product choice
accepted on 2026-11-27; implementation and qualification remain in progress.
P37 owns cross-vendor synchronization and separate cold-instance contracts; P40 owns
Mission Control/bridge/estate integration. [0042](0042-capability-scope-and-supersession.md)
replaces permanent scope cuts; [research 10](../10-scope-and-tiers.md) records current
availability.

Qualification status (2026-11-27): feature delivery is distinct from independent
EPIC-PEER acceptance. PR #1979 is rejected. The [P13 qualification record](../../implementation/plan.md#p13-qualification-record)
maps the replacement's live process tests and pending merged-main evidence.

## Context

Federated repositories, Distribution to edges, Access Federation and the topology views
all need two or more artifactweave instances to trust each other and exchange changes in
order. JFrog's equivalents (the federation service stream, the Distribution-to-Edge
transfer, Access Federation and the Circle of Trust) are not documented, and the project
owner initially decided on 2026-10-13 that the first implementation peers only with artifactweave
([research 16](../16-enterprise-products.md#what-is-not-reproducible)). The management
APIs that create the relationships (`service_trust/pairing`, federated repository
`members`, Access Federation targets, follower JPDs, distribution targets) keep JFrog's
paths and shapes. What travels between instances is ours to define, and it must be
concrete enough that the stores can model it before any of it is built.

The 7.161.26 source shows the whole service-trust surface: `pairings`, `pairing`, `revoke`
and `exchange`, the use-case patterns, and the bearer master token the redeeming instance
keeps for a year ([research 40 §5](../40-federated-repositories-7x.md#5-service-trust-pairing)).
The federation engine and RTFS stay closed source.

## Decision

**Identity.** Every instance has a stable `instance_id` (the `jfrt@<uuid>` value already
served by `/artifactory/api/system/service_id`) and an Ed25519 key pair generated at first
start. The private key is a sealed column ([0017](0017-sealed-columns-and-master-key.md));
the public key is published to paired peers only. A peer record holds the peer's
`instance_id`, base URL, public key, protocol version, granted use cases, status and
last-seen time. The identity is replaced only by `artifactweave instance clone`, run on a
stopped restored copy before its first start (CLONE-01, #2395): the copy gets a new
`instance_id` and key pair, keeps the original's in `instance.cloned_from` with the time in
`cloned_at`, and loses every peer record, pairing and peer stream, so it pairs again as a
new instance and the original's peers never see it as the original.

**Pairing.** Pairing keeps 7.x's endpoints, bodies and messages
([research 40 §5](../40-federated-repositories-7x.md#endpoints)). Only the call between the
two instances is artifactweave's own:

1. An administrator on instance A calls `POST /artifactory/api/v1/service_trust/pairing/{usecase}`
   (or the Access equivalent). A returns `{pairing_token}`: a single-use token that expires
   after 300 seconds, 7.x's five minutes. It encodes A's base URL, `instance_id`,
   public-key fingerprint, the use case and a random nonce, and A signs it. For the
   federated-repository use cases the base URL is `federatedRepoUrlBase` without
   `/artifactory`, or `urlBase` when that is empty, as 7.x does. Until FED-01 adds
   `federatedRepoUrlBase`, it is the configured base URL without `/artifactory`, or the
   address the request reached when none is configured. A stores only the nonce's SHA-256.
2. An administrator on instance B calls `PUT .../pairing/{usecase}` with `{pairing_token}`.
   B refuses an expired token with 400 "Error while token pairing. Attempt to pair instances
   with an expired token", and otherwise calls A's peer endpoint
   `POST /artifactweave/peer/v1/pair` with the nonce, B's identity and B's public key,
   signed with B's key. This call takes the place of the 7.x redeemer's call to the issuer's
   `exchange`. B first claims the nonce in its own store, so a reused token, or the second of
   two concurrent redemptions, is refused with "The pairing token was already used"; the
   claim is released when the pairing fails.
3. A checks the nonce is unused and unexpired, records B, and answers with its own public
   key and protocol version, signed. B checks the key matches the fingerprint in the token
   and records A. Both now hold each other as peers for that use case. When B refuses A's
   answer (a key that does not match the fingerprint, a token A's key did not sign, another
   instance, use case or protocol major version), it tells A in a signed
   `DELETE /artifactweave/peer/v1/pair` to drop B, so a refused token leaves no peer record
   on either side; A's nonce stays spent. B answers
   `{"message":"Trust with service federated-repo was established successfully"}`, 7.x's
   message, which names the use case.
4. `GET .../pairings/{usecase}` lists the peers holding the use case as `[{"base_url"}]`.
5. `DELETE .../pairing/{usecase}` with `{"base_url"}` tells that peer, in a signed
   `DELETE /artifactweave/peer/v1/pair`, to drop the use case, then drops it locally. With
   `?force=true` the local record goes even when the peer cannot be reached. It answers
   `{"message":"Trust with service federated-repo was canceled successfully"}`. A peer with no
   use cases left is removed and its outbox cursors are dropped.
   If an existing record names an HTTP endpoint, outbound exchanges stop before connection.
   Configure each instance's advertised URL and private-origin grants for its verified HTTPS
   endpoint. As an administrator, remove the old grant on each side using the recorded
   base URL and `?force=true` for each use case, then issue and redeem fresh tokens
   through the pairing endpoints above. Verify the resulting URLs with `GET .../pairings/{usecase}`.
6. `DELETE .../revoke/{usecase}` revokes the caller's own credential in 7.x when its scope
   names the use case. artifactweave gives peers no bearer credential, so no caller's token
   carries the scope, and it answers 200 `{"message":"Token was successfully revoked"}`
   without a change, as 7.161.26 does for such a caller.
7. `POST .../exchange` is where a 7.x redeemer presents a pairing token, and later its
   master token, to get a token. artifactweave peers sign requests instead
   (**Transport**), so no artifactweave token can be exchanged: it answers 400
   `{"message":"Error while token exchange. <reason>"}`, 7.x's pattern for a refused
   exchange. This is [DV-205](../../implementation/deviations.md#api-behaviour).

**Use cases.** On the Artifactory endpoint they are 7.x's, as `ServiceTrustUseCase` matches
them:

- `federated-repo/*`: two-way federated-repository trust.
- `federated-repo/r`: receiving-only trust. The issuer (A) sends events on federated
  repository streams to the redeemer (B) and accepts none from it: A refuses B's event
  batches on those streams with 403, and B never sends on them. B still fetches blobs from
  A. This is 7.x's receiving-only master token, which keeps B's administrator from building
  federations that send back to A ([research 40 §6](../40-federated-repositories-7x.md#6-receiving-only-unidirectional-members)).
  When a pair holds both use cases, `federated-repo/*` applies.

`internal/federation/core/model` names them `UseFederatedRepo` (`federated-repo/*`) and
`UseFederatedRepoRead` (`federated-repo/r`). The Access endpoint
keeps `platform-federation` (P14). artifactweave adds its own `distribution` (P15) and
`access-federation` (P14); 7.161.26's `ServiceTrustUseCase` also matches `distribution` on the
Artifactory endpoint, which its documentation does not list. One peer relationship can
carry several use cases.

P13 issues and accepts `federated-repo/*` and `federated-repo/r`, and P14
([#2004](https://github.com/weaveplatform/artifactweave/issues/2004)) adds
`platform-federation` and `access-federation`, on both the Artifactory and the Access
pairing endpoints. Those two need peer protocol 1.1: an issuer refuses a 1.0 redeemer's
`POST /pair` with 400 and leaves the nonce unspent, and a redeemer refuses a 1.0 issuer's
answer and tells it to drop the record. An `access-federation` pairing's request and answer
each carry the sender's current and still-valid retired token keys (`kid`, RS256 public
PEM, validity), which the receiver stores under their own alias, never signs with, and
uses only for tokens whose record came from that peer
([0025](0025-platform-federation-and-topology.md)); a rotation re-shares them through
`PUT /token-keys`, and cancelling the use case drops them. P15
([#2084](https://github.com/weaveplatform/artifactweave/issues/2084)) adds `distribution`
on both endpoints, which needs peer protocol 1.2 and is refused to a 1.1 peer the same way.
Its pairing request and answer, and every signed status read between the two, carry the
sender's report of its own `distribution.edge_role`, `site_name` (by default its instance
id), `city_name` and `country_code`; the receiver records it on its peer record, a status
read only when it changed, and no operation sets it there
([0023](0023-release-bundles-and-distribution.md), "Edge role"). `mission-control` and `bridge` answer 501 and
`artifactory-cold`/`artifactory-cold/<namespace>` answer 404 `{"message":"Unknown use case"}`,
because P16 first uses an internal tier ([0024](0024-cold-storage-tier.md)). These are planned
transitional responses: P40 implements the Mission Control/bridge pairing contracts, and
P37 the separate cold-instance contract
([pairing](https://docs.jfrog.com/artifactory/reference/generatepairingtoken.md)).

7.x's master token (365 days, refreshed hourly within a 7-day grace) has no counterpart:
trust lasts until either side unpairs, and a peer whose signatures stop verifying shows as
`UNAUTHORIZED`.

**Receiving-only pairing direction (FED-03).**

The peer record persists `receives_federation_only`: true on the instance that
redeemed `federated-repo/r`, false on its issuer. The issuer sends and refuses the
redeemer's events with 403; the redeemer receives and never sends, including event
pulls, snapshots and configuration sync. A `federated-repo/*` grant overrides that
restriction while present; removing it restores the persisted `/r` direction.
The same direction is checked again inside each stream apply transaction.

Migration 0017 defaults older records to the issuer's restricted interpretation.
The pre-FED-03 server accepted `/r` pairing but refused receiver membership, so
no receiver delivery existed to preserve. After upgrading a preexisting `/r`
pair, cancel and establish it again from the intended sender to persist both
roles; bidirectional pairings need no action. The migration does not guess the
role from repository configuration or relax receiving authorization.


**Transport.** Peer traffic is HTTPS on the normal listener under the
`/artifactweave/peer/v1/` prefix, which is artifactweave's own API, specified in its own
OpenAPI document and versioned independently of the JFrog surfaces. Every peer request and every response to an authenticated request is signed with HTTP Message Signatures (RFC 9421) using the sender's
Ed25519 key over the method, target path, `Content-Digest`, `Date` and a nonce. The
receiver rejects unknown keys, a clock skew above five minutes and replayed nonces
(cached for the skew window). TLS certificates are verified normally; peer signatures are
an additional layer, not a substitute for TLS.

The owner's P13 clarification retains required `Signature` and `Signature-Input`
headers and protocol-required pairing responses. Private keys never appear in
responses, logs or evidence. Pairing secrets and signature material are redacted
from logs, public refusal bodies and exported evidence. Refusals before caller
authentication remain unsigned. This does not remove authentication headers from
successful peer responses or authenticated error responses.

As implemented (PEER-03, `internal/federation/core/peer` and
`internal/federation/adapters/peer`):

- A request carries one signature, labelled `peer`, with `created`, `keyid` (the
  sender's `instance_id`), `alg="ed25519"` and a `nonce` of 24 random bytes. It covers
  `@method`, `@target-uri`, `date` and, with a body, `content-digest` (RFC 9530,
  `sha-256` required, `sha-512` checked when present). A message that carries a
  configuration stamp field (Wire contract) has it covered too. Both `created` and `Date` must
  be within five minutes of the receiver's clock.
- The answer is signed with the same parameters over `@status`, `date`,
  `content-digest` and the request's `@method`, `@target-uri` and `signature-input`
  (each with `;req`), so an answer cannot be replayed onto another request. The client
  refuses an answer that does not verify, whatever its status, and refusals the
  middleware makes before it knows the caller are unsigned.
- The replay cache is the `peer_request_nonces` table: the SHA-256 of `keyid` and
  nonce, kept until `created` plus the skew. It survives a restart and is shared by
  nodes on one database, so a captured request cannot be replayed after a restart or to
  another node. The nonce is remembered only after every other check passes, so refused
  requests cannot fill it.
- The receiver rebuilds `@target-uri` from `X-Forwarded-Proto`, `X-Forwarded-Host` and
  `X-Forwarded-Port` when a proxy sets them, otherwise from the connection, and the
  request's path and query as received. A reverse proxy in front of an instance must
  therefore keep the path and query unchanged and either keep the `Host` or forward
  those headers; one that rewrites the path breaks verification. The peer's recorded
  base URL is what the sender signs, so it must be the URL the proxy serves.
- Every refusal is 401 in the flat envelope with a fixed message per cause (unknown key,
  bad signature, missing or wrong coverage, digest mismatch, skew, replay); none echoes
  a signature, nonce or key, and the transport logs none.
- The client retries only operations whose `x-idempotency` is safe or natural, after a
  connection failure, a timeout or 429, 502, 503 or 504, signing each attempt afresh.

**Wire contract.** `api/src/peer/` specifies the peer API in its own OpenAPI document,
version 1.3, served under `/artifactweave/peer/v1` and generated like the JFrog-facing
services into `internal/platform/gen/peer` and `pkg/client/peer`. It has no JFrog
counterpart, so its `info` carries `x-artifactweave-extension` and the parity oracle
leaves it out. Its operations:

| Operation | Use |
| --- | --- |
| `POST /pair` | Redeem a pairing nonce (step 2 above); natural on the nonce, so a lost answer can be fetched again until the token expires. |
| `DELETE /pair?use_case=` | Cancel a trust (step 5); 204 whether or not the caller held the use case. |
| `PUT /token-keys` | 1.1: replace the token keys the receiver holds from an `access-federation` caller with `{token_keys}`, at most 64; 204, 403 when the caller does not hold `access-federation`. Natural on the signature, since a repeat sets the same keys. |
| `PUT /trusted-keys` | 1.2: add a `distribution` caller's public bundle signing keys `{keys[{alias, public_key}]}`, 1 to 64 with distinct aliases, to the receiver's trusted keys ([0023](0023-release-bundles-and-distribution.md), KEY-04), all or none in one transaction; 204, 403 when the caller does not hold `distribution`, 409 naming the alias when another key is trusted under it. A key already trusted under its alias with the same fingerprint is kept, so the operation is natural on the body. |
| `POST /streams/{stream}/events` | A signed batch identifies its stream and previous entry, and each event has an `id`. An empty batch checks the position. A 200 returns `applied_seq`, `stream_id` and `applied_id`. Both 409 codes, `CONFLICT` and `DIVERGED`, report `expected_seq`, `stream_id` and `applied_id`. An empty `divergence_notice` requests confirmation that the peer recorded divergence. |
| `GET /streams/{stream}/events` | The signed query reports `after`, `stream_id`, `after_id` and an optional adoption `receipt`. The page identifies its stream, predecessor stream and preceding entry. A foreign position answers 409 `DIVERGED`. A pruned range or an operator-authorized reset answers 410, as does the position a completed reset replaced, which records nothing. |
| `GET /streams/{stream}/snapshot` | The first request reports the receiver’s `after`, `stream_id` and `after_id`. Later requests use the opaque page cursor. Every page names the same `stream_id`, `sequence` and `sequence_id`. Every authorized reset page also carries the one-time `receipt` and `reset_forced`. A refused or expired reset answers 409 `DIVERGED`. An expired ordinary snapshot answers 410. |
| `POST /streams/{stream}/resync` | Ask the receiver to start a full sync of the stream from the caller, `{forced}`; 204 once started, or when one is already running, which `forced` makes forced. The caller's operator ran `fullSync` or `forceFullSync` ([0022](0022-federated-repositories.md)). |
| `GET /blobs/{sha256}` | Pull one blob. |
| `PUT /repositories/{repoKey}` | configSync ([0022](0022-federated-repositories.md)): the member creates or updates its copy, unless the copy it holds is newer by the stamp in `Artifactweave-Config-Counter` and `Artifactweave-Config-Origin` (0022, Configuration order). `Artifactweave-Config-Force: true` marks the administrator's configSync; a member that declines it answers 204 with its own stamp in the first two headers. |
| `GET /status` | The signed liveness and version read behind a peer's status and clock skew. 1.2: a caller holding `distribution` sends its report of its distribution settings in the signed query, and the answer carries the receiver's. |

| `POST /repositories/{repoKey}/downloads` | FED-07 read-only observation of at most 64 logical versions. Current reciprocal membership and package type bind the fresh challenge and signed answer to repository lifetime, grant generation and recorded downloads; unavailable evidence retains content. |

| `POST /repositories/{repoKey}/cleanup-exclusions` | Prepare an exact durable participant barrier, query its coordinator outcome, or release after an irreversible abort/applied committed watermark. Idempotent for the exact operation binding; unavailable or ambiguous peers retain exclusion. |

The cleanup operations are authored under
[FED-07 #1798](https://github.com/weaveplatform/artifactweave/issues/1798), merged by
[#1990](https://github.com/weaveplatform/artifactweave/pull/1990) and qualified on merged main. Collection uses one bounded attempt per member.
Coordination persists per-file intent/outcome and participant barriers; signatures
prove request/answer binding and origin while durable barriers exclude subsequent
member downloads. No metadata transaction spans a peer call. A receiving-only
member can report reads and participate in exclusion without gaining reverse
event/configuration-write authority. The product owner selected prevention of
the download/delete race on 2026-11-27; the five-second observation window cannot
replace exclusion. Decision [0010](0010-retention-trash-and-gc.md) records recovery,
publication and member-redirect boundaries.

Every request declares `Artifactweave-Peer-Protocol`, `Date`, `Signature` and
`Signature-Input`, and `Content-Digest` when it has a body; the signature covers
`@method`, `@target-uri`, `date` and, with a body, `content-digest`, with the sender's
`instance_id` as `keyid`. The signature of a request or an answer also covers
`Artifactweave-Config-Counter`, `Artifactweave-Config-Origin` and `Artifactweave-Config-Force`
whenever the message carries them, and a message that carries one the signature does not
cover is refused (401 for a request; the caller refuses the answer): they decide which
configuration every member keeps and travel outside the body, so nothing on the path may
raise, lower, add or remove one. A receiver that predates them verifies whatever a
signature lists, so the added coverage refuses no request there. Responses are signed by the peer middleware (PEER-03), so no
response object declares those headers. User authentication skips the prefix: a peer
carries no user credential, and the signature is its authentication. Errors use
`/grid`'s flat envelope (`apierror.ProfileGrid`), `{code, message, details}` with
`expected_seq`, `stream_id` and `applied_id` on a stream conflict, because a peer branches on a symbolic code and
`/pfed`'s integer code only repeated the status (`/pfed` has carried a symbolic code
since [#2270](https://github.com/weaveplatform/artifactweave/issues/2270)). Event, snapshot entry and error
schemas are versioned with the protocol and only gain fields in a minor version.
Collections page by cursor, default 100 and at most 1000.

As implemented ([#1949](https://github.com/weaveplatform/artifactweave/issues/1949),
`pairing.Service.Describe` and `Probe`):

- `GET /status` answers the instance's `instance_id`, `protocol_version`, release
  `version`, `time` and the use cases the verified caller holds with it.
- Every `federation.peer_probe_interval` (five minutes by default), one node reads every
  paired peer's `/status` through the signing client, as the work queue's periodic
  `federation.peer-probe` item. A verified answer records the peer's `last_seen_at` and
  its clock skew (`clock_skew_ms`, its `time` minus the midpoint of the call on this
  clock). An answer carrying a signature the recorded key does not verify, or the
  peer's 401 refusing this instance's signature, records the peer `UNAUTHORIZED`: the
  trust no longer holds in one direction or the other. It stays so until an answer
  verifies again. No answer, or any other answer, leaves `last_seen_at` as it was, so
  the peer reads `OFFLINE` once unseen for two intervals (`model.Peer.DeriveStatus`).
- A peer recorded as `pulled` cannot be reached from this instance and is not read.
  Its own verified read of this instance's `/status` records it as seen instead.
- A read writes only the peer's status, last-seen time and skew. It never writes back a
  key or use case that pairing or an administrator changed meanwhile.

**Ordered outbox.** Each instance appends every change a use case must propagate to an
outbox, per stream: one stream per federated repository (`repo:<key>`), one for Access
Federation (`access`), one per distribution target job. An outbox entry carries the
origin `instance_id`, a stream-local sequence number assigned at commit time in the same
transaction as the change, a hybrid logical clock timestamp, the event type, a JSON
payload and, for content events, the blob sha256 and size. The stream and each entry
have independent random 128-bit identifiers. Each entry links to the id of its
predecessor. A withheld entry preserves both ids.

**Event time admission (SEC-07, approved 2026-12-09).** For each incoming push,
pull or full-sync catch-up batch and each remote snapshot page, the receiver
reads its wall clock once. Every HLC wall component in Unix milliseconds must
be at or before that time plus `federation.future_event_allowance` (default
`5m`). This includes tombstones, entries the diff would ignore and forced or
authorized reset pages. Older entries have no age limit. The signature checks
on `Date` and `created` retain their independent five-minute window.

The receiver refuses the entire batch or page if one timestamp exceeds the
limit. It fetches no blobs, applies no changes and leaves its logical clock
untouched. Earlier committed pages stand. Neither the applied
position nor the snapshot cursor moves. The receiver logs the reason and action
without event data. Push uses the existing signed 400 answer and sender cursor
error. Full sync records the refusal on its run. Correcting the clock leaves saved
timestamps intact. If they remain outside the allowance, use the
[operator recovery procedure](../../operations/configuration-reference.md#recovering-from-a-future-event)
from a known-good source checkpoint with the full-sync authorization below.
Admitted changes retain the timestamp and origin conflict rule.

- A batch names the stream id, its previous stream id after renewal, and the id preceding its first event. On each apply the receiver locks its marker and checks the next sequence, preceding id and stream id. A fresh receiver adopts the incoming id. A receiver on its predecessor adopts the new id when the entries still follow. A retry changes nothing.
- A receiver reports its durable position as the stream id, sequence and last entry id. The sender judges a reported conflict before moving its cursor. A diverged marker still allows a following entry from the consistent history.
- Content is pulled, not pushed: when an event references a blob the receiver does not
  hold, it fetches `GET /artifactweave/peer/v1/blobs/{sha256}` (signed) before applying
  the event. A failed fetch does not stop the stream: the item is recorded as a failed
  binary task, the cursor advances past the event and later events still apply. The item
  appears on that member only when a back-off retry or a replay (`binaries/failures/replay`)
  fetches the blob, and not at all if a later event has deleted or replaced it in the
  meantime.
- Every content reference must match both its SHA-256 and declared byte size, including
  when the digest is already stored. A cached size mismatch follows the failed-binary
  path: the item stays pending and the applied position advances. Existing valid bytes
  and other item references remain intact; downloading the same digest again cannot
  repair an incorrect declared size. A failure to read this instance's blob metadata
  instead stops the apply, so a local storage failure is not misreported as bad peer
  content. Full-sync pages track validation by `(SHA-256, declared size)`, so entries
  sharing a digest cannot borrow a different size's successful validation.
  Retry checks all distinct sizes still pending for a digest and publishes only paths
  matching its validated size. If other sizes remain, matching paths commit while the
  shared failed task, its original failure time and incremented attempt count remain.
  The retry reports unavailable content after that commit, allowing backoff for the
  remaining paths. A later correct event can replace an invalid pending declaration.
- Outbox entries are pruned once every subscribed peer has acknowledged them or once they
  are older than the retention window (seven days by default). A peer whose cursor falls
  behind the pruned range needs a full sync.

As implemented (PEER-04): each received entry applies in its own transaction, which reads
the applied position with a lock (`OutboxStore.LockApplied`, `FOR UPDATE` on PostgreSQL),
so concurrent or retried batches apply an entry once; a blob is fetched before that
transaction, never inside it. A peer record's `delivery` is `push` (the default), `pull`
(this instance pulls the peer's stream because the peer cannot reach it, and still pushes
its own) or `pulled` (the peer pulls; nothing is pushed to it). A pull's `after` acknowledges after the position is judged, and
ordinarily only raises the cursor. The sender checks a 409 against the current
head, which includes appends made while a snapshot or push was in flight (#2122).
For a successful push, the sender can still verify the last entry's exact
sequence, stream and entry ids against the batch if retention pruned the entry
in flight. A push that
fails after the peer acknowledged past its start, through a full sync's catch-up pull,
leaves that acknowledgement and records no failure on it. Retention is
`federation.outbox_retention`; a peer whose position falls below what was pruned is
recorded in `stream_resyncs` and its pull answers 410, for PEER-05 to resync. Pruning
walks every federated repository's stream from its memberships, so a repository whose
member's peer was unpaired is still pruned (#2148).

On a push conflict, a pull and the first snapshot request, the sender reads the
current head and judges the peer's reported position in this order.

| Reported position | Result |
| --- | --- |
| No stream id and sequence zero | Fresh receiver |
| Stream id outside the current and previous ids, or sequence past the head | Foreign |
| Entry still present, including the head | On this stream only if the entry ids match |
| Exact pruned checkpoint held for this peer's issued snapshot receipt | On this stream. Adoption requires the authorized, one-time receipt. |
| Pruned position beyond the last acknowledgement matching this peer's retained ordinary snapshot | On this stream if the stream id, sequence and entry id all match, even after the head advances. This grants no reset authority and cannot clear divergence. |
| Other pruned entry with an acknowledged cursor | On this stream only through the last acknowledged sequence |
| Pruned entry without an acknowledgement | Accepted, with the next entry still subject to the receiver's check |

A restarted sender checks each idle push peer once by sending an empty batch.
The sweep retries an unanswered check. Divergence persists on the sender's cursor
and the receiver's applied marker. The sender stops sending events, persists an
authenticated notice containing no events and retries until the peer confirms it
recorded divergence. Confirmation leaves the cursor at its previous position.
A pulling receiver continues to poll. Each side logs its first detection at WARN
under `artifactweave.federation`. Grid shows the sender's message, the repository
member row records `ERROR` internally, and a failed full-sync run records the receiver's message. Repository status projects durable divergence as `OUT_OF_SYNC` in v1 and `ERROR_OUT_OF_SYNC` in v2. Authorized recovery restores the existing healthy projection for that member's mode.

```text
stream %s has diverged from peer %s: the peer holds entry %d (%s) of stream id %s, which this instance never sent; run a full sync of the stream
stream %s from peer %s has diverged: this instance applied entry %d (%s) of stream id %s, which the peer does not hold; run a full sync of the stream
```

Distribution has no reconciler. Either message ends with
`; this stream cannot be resynchronised` for a distribution stream.

**Full sync.** A receiver that is behind the window, or that an operator asks to resync,
requests a snapshot of the stream: `GET /artifactweave/peer/v1/streams/{stream}/snapshot`
returns a paginated listing of the current state (for a repository: path, sha256, size,
properties, timestamps and tombstones) taken at a stated sequence. The receiver diffs,
fetches missing blobs, applies the differences and then resumes the event stream from the
snapshot's sequence.

As implemented (PEER-05): the sender copies the snapshot into `stream_snapshots` and
`stream_snapshot_entries` when the first page is asked for, a page at a time, so later
pages stay at its sequence while the stream moves on and memory holds one page. A
receiver has one snapshot of a stream: a new one replaces its earlier one, and one not
read for an hour is dropped, after which its cursor answers 410. A cursor issued for
another stream or caller answers 400, and a kind that takes no snapshots answers 404.
Taking a snapshot flags the receiver in `stream_resyncs` first, in a transaction of its
own, and a dispatcher reads that flag after its entries, so nothing pushed while the
receiver resynchronises is newer than the snapshot; the flag clears when the receiver
reads the events after the snapshot's sequence, which acknowledges them.

A receiver finds it is behind in two ways. A pull answered 410 starts its full sync. A
pushing sender cannot send a batch with a gap, so it pushes the first entry it still
holds; the receiver refuses it with 409 and asks, with a pull of one entry from its own
position, whether the entries in between are pruned, starting the full sync on a 410.
A re-added peer may already hold that first retained entry or a later one. Its
verified checkpoint then closes the gap and normal dispatch continues.
While it runs, the receiver's own `stream_resyncs` record names the run, the origin's
pushes on the stream answer 503 with `Retry-After`, and its pulls stop: the origin's
entries apply only through the run.

Each run is a `full_sync_runs` row with the stream, the peer, `forced`, the snapshot's
sequence, its phase and position, and a status: `IN_PROGRESS`, `COMPLETED`,
`COMPLETED_WITH_ERRORS` when content could not be fetched (a failed binary, retried as
any other), or `FAILED` when the peer stopped granting the stream. Each page is diffed
against the receiver's items in key order; its content is fetched outside any
transaction; and the page applies in one transaction with the run's position, so a run
stopped by a restart resumes at the next page and a page applied twice changes nothing.
In normal mode the conflict rule decides each item, so the receiver keeps what is newer
on its side; a forced run takes the snapshot's item and discards items the snapshot does
not hold. After the last page the receiver's applied position becomes the snapshot's
sequence and it pulls the entries after it until it has caught up; a 410 on the way
takes a new snapshot. A stream's kind may have a run walk the snapshot more than once,
applying on each walk the entries the kind gives that pass
([0022](0022-federated-repositories.md) walks a repository three times): a page then
carries `first_cursor`, the cursor of the snapshot's first page, the run's row records
the pass with its position, and a sender that leaves `first_cursor` out, one of an
earlier build, is walked once. A snapshot entry that is a tombstone may carry
`keep_evidence`, which the receiver passes to the kind. Both members were added within
1.3 and are optional, so absence is the earlier behaviour (LIFE-02,
[#2784](https://github.com/weaveplatform/artifactweave/issues/2784)). An operator starts runs through FED-04's `fullSync` and
`forceFullSync` on the sender, which asks each member with `POST
/streams/{stream}/resync` to start one from it (`Engine.FullSync` on the member); a
forced request restarts a normal run that is under way, since the pages it applied kept
what a forced run discards. On a stream whose sender selects each receiver's snapshot
(the access stream, [0025](0025-platform-federation-and-topology.md)), any request stops
the run under way (`STOPPED`) and starts a new one from a new snapshot: the sender asks
because the snapshot it would take now differs from the one being read, as when a target
is registered again with `force_override` (#2120). A request and the run's own
transactions lock the stream's applied position before they read the run, so neither
overwrites the other's change of it.

The first snapshot request identifies the receiver's position. A foreign position
requires a fresh operator request for this peer. The sender records divergence
and refuses an unauthorized snapshot before serving any items. With authorization
it renews the stream id, unless the reported id already names its predecessor.
An authorized reset also renews the stream id when the snapshot would reuse the
identity recorded in the peer's previous divergence notice. This retires a
notice that is still in flight after the peer has acknowledged its delivery.
All pages carry the same checkpoint. Before serving each reset page, the
sender checks the current operator request and its exact receipt and checkpoint.
If the sender restarts or the receipt expires between pages, it refuses the
remainder with `DIVERGED`. The receiver keeps earlier committed changes and
its divergence marker. The operator must start a new full sync.
Adoption sets the receiver's marker to that
checkpoint even when its sequence moves backwards. The receiver returns the
one-time receipt on its catch-up pull. In one transaction the sender verifies the
peer, receipt and checkpoint, records the acknowledgement and consumes the reset,
receipt and pending notice. A matching position alone leaves the divergence set.
An authorized pull-only member receives 410 and starts its own snapshot.

A request sent before the receiver adopted the snapshot can reach the sender
after that acknowledgement, still carrying the position the reset replaced
(#2810). The sender keeps that position, the stream id and sequence of the
divergence notice, on the recovered cursor. Nothing in such a request tells it
from a receiver that was restored to the same position after the reset, so the
sender records no divergence on it and passes the judgement to an exchange that
follows the reset:

- A pull answers 410 and sets no flag. A receiver whose applied position moved
  while the pull was in flight drops the answer and pulls again. A receiver
  still at that position starts a full sync, and its first snapshot request,
  which reports the position it holds when it is sent, is refused with
  `DIVERGED` and recorded on both sides as any foreign position is.
- A push answer is dropped when the cursor read before the push did not yet
  show that reset, and the push is sent again. The answer to a push prepared
  after the reset is judged as usual, so a receiver restored to the replaced
  position is recorded as diverged on both sides.

The first snapshot request has no later exchange to pass to. A copy of it
that arrives after the acknowledgement records divergence again, and telling
it from a restored receiver would need the request to name the reset it
belongs to, a protocol change.
The sender saves the operator's force flag with the request. A full member
uses that mode from the first reset page even if the sender cannot deliver
the resync request. Ordinary catch-up stays non-forced. A healthy peer can
follow the renewed stream on its next matching entry.

| Operator action | Result | Data lost |
| --- | --- | --- |
| All peers are full repository members. Run `fullSync` on a healthy member. | Other members, including the restored member, gain the files they lack. This source keeps its stream id. | None. |
| Run `fullSync` on the restored full member. | Its stream takes a new id. Peers adopt its position and keep their own files. Running both normal full syncs, in either order, restores files in both directions. Running only this one leaves the restored member without the peer-only files. | None. |
| Run `forceFullSync` on the restored full member. | Each peer takes the source's snapshot, including removals. | Every post-backup file the restored source has yet to recover. |
| Scope any of those actions to a `mirror`. | Only that member runs the sync. Other diverged peers still require a reset. | As for the selected action. |
| Run `fullSync` or `forceFullSync` on the restored sender of receiver-mode members. | A receiver cannot initiate sync. Both requests take the authoritative sender's snapshot. | Every later file unless first downloaded from a receiver and deployed again to the sender. |
| Run `full_broadcast` on the restored Access source for each target. | Target reconciliation is authoritative for the selected entities. | Later source users, groups, permissions and tokens unless recreated first. A replacement token has a different value. |
| A distribution is in progress. | This target's stream stays refused. Other new distributions can proceed. Run `UNLOCK_STUCK` on the source: it fails that job with `Distribution stream diverged` and forgets its stream. Redistribute the version to the edge afterwards. Untouched, the job fails as lost at the retention window, or twice the idle bound when the edge acknowledged every entry (decision 0023, #2414). | Nothing is deleted. The edge discards an unfinished job's staging at its idle bound. |
| Remove and re-add a diverged member. | Its saved divergence still requires an operator reset. | None. |
| Request a reset before the sender restarts or before the backup. | Automatic replay of that request receives `DIVERGED`. Repeat the operator request after restart. | None. |
| Restart the sender between reset pages. | The next page receives `DIVERGED`. Repeat the operator request after restart. | A forced run can already have discarded files on committed pages. |
| Take no action. | Each side retains its history and reports the error. The restored sender's new entries stay undelivered. | Nothing is deleted. |

Five limits apply to detection and reset.

1. After `federation.outbox_retention` expires the sender can compare a pruned entry's id only while the head or a checkpoint for this peer still identifies it. A lost acknowledgement followed by a long absence can make a healthy peer appear foreign. One operator full sync repairs it. Without a recorded acknowledgement the sender accepts the position. A backup predating pairing, or a peer removed and added again before detection, can therefore escape this check. Full repository members keep their files. Re-adding an authoritative receiver or Access target can trigger an automatic forced snapshot that discards post-backup files or entities absent from the sender.
2. Two copies of one instance become distinguishable only once a peer has seen conflicting entries. A copy that sends nothing stays undetected. A copy meant to run beside its original is first given its own identity with `artifactweave instance clone` (**Identity** above, [#2395](https://github.com/weaveplatform/artifactweave/issues/2395)); this limit then applies only to a replacement started while its original still runs.
3. Only the preceding stream id is retained. A healthy peer absent through two resets needs one operator full sync.
4. Reset authority compares the request time to the start of the single server process. Several processes sharing one database need the deployment-wide coordination owned by P35.
5. A restored host whose clock runs behind a request saved in its backup can honor that old request. Keep host clocks synchronized.

**Conflict rule.** Where a stream accepts writes on more than one instance (federated
repositories), each event carries its hybrid logical clock timestamp and origin. For the
same item, the event with the later timestamp wins and the higher `instance_id` breaks a
tie. Deletes are tombstones that win over older writes and are kept for the retention
window so a late event cannot resurrect a deleted item.

**Versioning.** The protocol version is exchanged at pairing and sent on every request as
`Artifactweave-Peer-Protocol: <major>.<minor>`. Version 1.3 requires stream and entry identity before any released version speaks the protocol. Requests missing required fields receive 400. Otherwise minor versions are additive and both sides
ignore unknown fields and event types they do not subscribe to. A major mismatch is
refused with 400 and recorded on the peer record, which surfaces as an unavailable member
or an offline JPD in the status APIs. The 400 is answered whether or not the request
verifies, but only a verified caller's version is recorded, so nobody can mark a peer
offline by sending its `keyid`; a later compatible request clears it.

## Rationale

Pairing through the existing endpoints keeps the operator workflow and the Terraform
shapes JFrog users already know, while the token carrying a key fingerprint means no
certificate authority is needed between instances. Signed requests on top of TLS give
mutual authentication without asking operators to provision client certificates, and
remove 7.x's long-lived bearer master token, its refresh job and the scoped-token
exchange; that is why `exchange` and `revoke` have nothing to act on. A per-stream outbox
written in the same transaction as the change is the simplest ordering guarantee that
survives crashes: nothing is propagated that did not commit, and nothing that committed is
lost. Pulling blobs separately keeps event batches small and lets checksum deduplication
skip content the receiver already holds.

Enforcing receiving-only trust at the peer record, not only on the repository's member
`mode`, gives the guarantee 7.x documents for `federated-repo/r`: the receiving site cannot
send back even if its administrator configures a two-way member.

Alternatives considered:

- *Reverse-engineering JFrog's protocols.* Rejected by the owner: undocumented, licence
  gated to obtain, and liable to change without notice.
- *Serving `exchange` as the redeem call.* It would keep 7.x's call between instances, but
  its body carries no public key and its answer is a bearer token artifactweave would then
  have to store, refresh and revoke.
- *mTLS with a private CA.* Strong, but every deployment would need a CA and certificate
  rotation; Ed25519 keys exchanged at pairing are enough for a set of peers that an
  administrator pairs by hand.
- *Using the existing replication API between peers.* Replication is one-way, unordered
  and polls; federation needs ordered multi-writer streams with acknowledgements.
- *A message broker.* An extra service contradicts the single-binary goal.

## Constraints

- Peers must reach each other's listener over HTTPS; an instance behind NAT can pull but
  cannot be pushed to. A pull mode (the receiver polls `.../events?after=`) is part of the
  protocol for that case.
- Clock skew above five minutes breaks request verification; operators run NTP.
- A reverse proxy in front of a peer must preserve the request path and query and either
  the `Host` or the `X-Forwarded-*` headers, or signatures stop verifying (**Transport**).
- The outbox retention window bounds how long a peer can be offline before it needs a
  full sync; the window is configurable.
- The protocol is not interoperable with Artifactory and is not meant to be. A 7.x
  instance cannot redeem an artifactweave pairing token, and the reverse; P37 owns that.

## Verification

The restore regressions in `core/sync` cover rewound and healthy peers, stream identity checks, durable notice delivery, receipt acknowledgement, reset authority and snapshot adoption. The `core/federated` and `core/accessfed` tests cover member status and explicit broadcast authority. The real-instance suites are `TestAccFederatedRestore{SQLite,Postgres}` and `TestAccAccessFederationRestore{SQLite,Postgres}`.

- `TestUnitOrdinarySnapshotCheckpointSurvivesHeadAdvance` advances the head before
  the first acknowledgement of a pruned checkpoint. `TestUnitPullAfterUnacknowledgedPositionIsPruned`
  checks refusal without that evidence. `TestAccPeerStreamSQLite` and
  `TestAccPeerStreamPostgres` exercise automatic catch-up after pruning.
- Unit tests for token issue, single use, expiry and signature checks, and for request
  signing with replay and skew rejection: RFC 9421's Ed25519 test vector, a replay race,
  middleware refusals with no handler effect, a tampered answer refused by the client,
  and two instances exchanging every peer operation signed
  (`TestAccPeerOperationsSignedBetweenInstances`).
- `FuzzStructuredFields`, `FuzzParseSignature`, `FuzzContentDigest`, `FuzzParseVersion`
  and `FuzzPairingTokenParse` exercise decoder refusals and round trips, while
  [`TestUnitMiddlewareSignedBodyIntegrity`](../../../internal/federation/adapters/peer/server_test.go)
  verifies the signed transport and checks that a one-byte body change returns 401
  before the handler runs.
- Handler tests for `pairings`, `pairing` (all three methods, with and without `force`),
  `revoke` and `exchange` answers and messages, and for both use cases, including a
  receiving-only peer's event batch refused with 403.
- Store contract tests for the outbox: sequence assignment in the change transaction,
  idempotent apply, cursor advance, pruning.
- Multi-instance acceptance scenarios in the `acceptance-peers` CI job: pair two and three
  instances, partition one, resume from cursor, force a full sync after pruning.
- Full sync (PEER-05): `core/sync`'s unit tests with the `streamtest` kind (push and pull
  receivers past the window, pages that keep their sequence while the sender writes, a
  restart mid-run, forced and normal modes, failed content, refusals), the snapshot store
  contract on SQLite and PostgreSQL, and `test/server/federation`'s two-instance
  scenarios on both: a receiver stopped past retention recovers and continues, paging
  stays consistent while writes continue, and a 410 on pull starts the fallback.

## References

- [Research 40](../40-federated-repositories-7x.md), sections 5 to 7; [research 16](../16-enterprise-products.md), sections 3 and 4
- [0017](0017-sealed-columns-and-master-key.md), [0020](0020-domain-model.md),
  [0022](0022-federated-repositories.md), [0023](0023-release-bundles-and-distribution.md),
  [0025](0025-platform-federation-and-topology.md)
- 7.161.26 `web/rest/.../servicetrust/ServiceTrustResource.java`,
  `backend/core/.../servicetrust/ServiceTrustUseCase.java`
- RFC 9421, HTTP Message Signatures: <https://www.rfc-editor.org/rfc/rfc9421>
- RFC 8032, Ed25519: <https://www.rfc-editor.org/rfc/rfc8032>
- Hybrid logical clocks: Kulkarni et al., "Logical Physical Clocks", 2014


### Federation status configuration reads (FED-05)

`GET /repositories/{repoKey}` is an additive read on the signed v1 peer API. It
returns the same masked `RepositoryConfiguration` that configSync sends, with the
self member resolved. The server rechecks the current signing identity, federation
grant and repository membership in its transaction; a removed member receives 403
without repository disclosure. `inconsistentRepos` calls this read outside metadata
transactions, compares normalized shared configuration and refreshes administrator
authority before returning the report. An unavailable member is reported through
health monitoring, rather than asserted to have different configuration.
