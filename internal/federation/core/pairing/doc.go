// Package pairing pairs instances through the documented service_trust
// pairing endpoints and records each as the other's peer (decision 0021).
//
// # Role
//
// federation module, core layer. Service is the one pairing service the
// Artifactory and Access service_trust handlers and the peer API's /pair
// handler call. It imports the federation model and ports, the kernel's
// error sentinels and the platform's instance identity, outbox and unit of
// work, as decision 0044's dependency rules allow; the signed transport
// between instances is the Remote port, which the peer adapter implements.
//
// # Inputs
//
//   - For Issue, a use case and this instance's base URL; for Redeem, a use
//     case, a pairing token and this instance's base URL; for Pairings, a
//     use case; for Unpair, a use case, a peer's base URL and force.
//   - For AddFollower and UpdateFollower, a pfed follower id, the base URL
//     the administrator gives for the follower, a platform-federation
//     pairing token and this instance's base URL; for RemoveFollower, a
//     follower id.
//   - For Accept, a redeeming instance's nonce, instance id, base URL,
//     Ed25519 public key and protocol version, whose signature the peer
//     middleware has checked against that key; for Drop, a verified peer's
//     instance id and a use case; for Describe, a verified peer's record
//     and this instance's release version.
//   - For Probe, the peer records and the StatusRemote transport (Prober).
//   - For access-federation, the access module's token keys (TokenKeys);
//     for ShareTokenKeys, the KeyRemote transport; for ReceiveTokenKeys, a
//     verified peer's record and its keys.
//   - For distribution, the access module's trusted keys (TrustedKeys) for
//     ReceiveTrustedKeys, and the TrustedKeyRemote transport for
//     PushTrustedKeys (KEY-04).
//   - The store (peers, pairing nonces, outbox cursors, platform
//     federations, instance identity),
//     the Remote transport, the administrator check, a clock and a random
//     source.
//
// # Outputs
//
//   - Pairing tokens: compact JWS (EdDSA) tokens carrying the issuer's base
//     URL, instance id and key fingerprint, the use case and a 256-bit
//     nonce, expiring after model.PairingTokenTTL.
//   - Peer records on both instances, with base URL, public key, protocol
//     version, use cases, status and last-seen time; their removal, with
//     their outbox cursors, when the last use case goes.
//   - Describe's PeerStatus, the peer API's GET /status answer; Probe's
//     liveness on each peer record: status, last-seen time and clock skew
//     (#1949).
//   - For access-federation, each side's token keys imported on the other,
//     re-shared to every access-federation peer by ShareTokenKeys and
//     dropped with the use case.
//   - For distribution, a source's public bundle signing keys trusted on
//     the edge, all of a push or none in one transaction; a key already
//     trusted under its alias with the same fingerprint is kept.
//     ErrNotDistributionPeer (403), *TrustedKeyConflictError (409, naming
//     the alias) and ErrInvalidTrustedKeys (400) refuse a push;
//     PushTrustedKeys sorts the remote's failures into
//     federation/api.ErrPeerUnreachable, ErrPeerRefused and
//     ErrPeerConflict.
//   - Refusal, 7.x's trust or state error, which the endpoints answer with
//     400 after 7.x's message pattern; ErrInvalidRequest, ErrMinorVersion,
//     ErrInvalidTokenKeys and ErrNonceRefused for the peer API's 400 and
//     403, and ErrNotAccessPeer for a key share from a peer without
//     access-federation.
//
// Administrator.Authorize is the administrator check every
// administrator-only service of the module takes as its Authorize: the
// principal's admin flag, then the current credential and permissions under
// the project guard.
//
// # Invariants
//
//   - Only a nonce's SHA-256 is stored; tokens, nonces and private keys are
//     never stored, logged or returned beyond the token's single answer.
//   - A nonce pairs once: the issuer redeems it for one instance and key
//     (PeerStore.RedeemNonce), and the redeemer claims it before calling
//     the issuer, so a reused token, or one of two concurrent redemptions,
//     is refused. A redeemer's claim is released when its pairing fails.
//   - A redeem leaves both peer records or neither: the issuer records the
//     redeemer in the transaction that redeems the nonce, and a redeemer that
//     refuses the issuer's answer tells it to drop the record.
//   - An unredeemed token is never cancelled; it expires, and Prune clears
//     the expired nonces.
//   - federated-repo/*, federated-repo/r, platform-federation,
//     access-federation and distribution are paired (model.PairingFor); the
//     handlers answer the other use cases. platform-federation and
//     access-federation need peer protocol 1.1 and distribution 1.2
//     (UseCase.MinProtocolMinor): an older redeemer is refused before its
//     nonce is spent, an older issuer's answer before any trust is kept.
//   - A peer's distribution role and location are only ever what it
//     reported of its own settings (Service.Site on its side): at
//     distribution pairing, which refuses a missing or invalid report, and
//     in a verified status read either way round, which records only a
//     valid report that changed. Pairing another use case keeps it; nothing
//     else writes it.
//   - A follower id is held only by the redeeming side of a
//     platform-federation pairing (model.Peer.FollowerID), by one peer at
//     most, and goes with that use case. A taken id is refused before the
//     token is spent; an update's token must come from the follower's own
//     instance; removing a follower drops platform-federation only, even
//     when the follower cannot be told.
//   - An access-federation pairing exists on a side only with the other's
//     token keys imported in the same transaction, and goes with them.
//   - A peer is seen only when its signed status answer verifies, or, for
//     a peer this instance cannot reach (model.DeliveryPulled), when its
//     own status read does; UNAUTHORIZED, once recorded, lasts until an
//     answer verifies. Liveness writes touch only the liveness columns
//     (PeerStore.SetLiveness).
//
// # References
//
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md
//     ("Pairing", "Use cases", "Wire contract").
//   - Research 40: docs/research/40-federated-repositories-7x.md#5-service-trust-pairing.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md
//     (the instance key is a sealed column).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Dependency rules").
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan:
//     docs/implementation/plan.md#p13-peer-trust-and-federated-repositories.
//   - https://github.com/weaveplatform/artifactweave/issues/1926
//   - https://github.com/weaveplatform/artifactweave/issues/1949 (liveness).
//   - https://github.com/weaveplatform/artifactweave/issues/2004
//     (access-federation and platform-federation, token keys).
//   - https://github.com/weaveplatform/artifactweave/issues/2008 (pfed
//     follower JPDs).
//
// # Status
//
// REC-04: Dropping the final grant removes healthy cursors. A diverged cursor survives re-pairing.
//
// SEC-08 requires a verified HTTPS destination for peer grants and exchanges.
//
// Implemented P13 (PEER-02); liveness P13 (#1949); access-federation and
// platform-federation pairing with token key sharing P14 (AFED-02, #2004);
// pfed follower JPDs P14 (TOPO-02, #2008); a removed follower leaves every
// platform federation that named it (TOPO-03, #2009); distribution pairing
// on protocol 1.2, the DistributionSite report at pairing and in status
// reads, and the DistributionPeers edge listing P15 (DIST-01, #2084).
//
// Administrator moved here from the module root (DRIFT-03b).
//
// # Testing
//
//   - service_test.go: two in-memory instances joined by a Remote that
//     routes by base URL. TestUnitPairBothUseCases pairs for both use cases
//     and lists each side's pairings; TestUnitRedeemRefusals refuses
//     expired, reused, concurrent, tampered, wrong-fingerprint, other use
//     case, self and unreachable redeems with 7.x's messages and no peer
//     record; TestUnitRedeemChecksTheAnswer refuses each wrong issuer
//     answer; TestUnitAccept covers the issuer's validation, single use and
//     repeat; TestUnitUnpair drops trust on both sides, with force when the
//     peer is down, with the cursors of a peer left with none;
//     TestUnitStatusAndPrune, TestUnitAuthorityAndStoreFaults,
//     TestUnitStoreFaults, TestUnitDefaults, TestUnitVersions and
//     TestUnitTokenParse cover status derivation, pruning, refused callers,
//     store faults, defaults and the token encoding.
//   - liveness_test.go: TestUnitProbe records verified, unverified,
//     unreachable and refused reads, the clock skew and the stale window;
//     TestUnitProbePulledPeer, TestUnitDescribe, TestUnitProbeIntervals and
//     TestUnitProbeStoreFaults cover peers that pull, the status answer, the
//     intervals and store faults.
//   - token_keys_test.go: TestUnitPairAccessFederationSharesKeys exchanges
//     and drops keys; TestUnitAccessFederationRefusals refuses 1.0 peers
//     on either side with the nonce unspent, missing or refused keys and an
//     instance without a token service; TestUnitShareTokenKeys re-shares to
//     pushed access-federation peers only and receives from them only.
//   - followers_test.go: TestUnitAddFollower, TestUnitUpdateFollower and
//     TestUnitRemoveFollower add, move and remove followers with their
//     refusals; TestUnitAddFollowerRaces leaves no trust when an id is
//     taken or a follower removed while it is called;
//     TestUnitFollowerRefusals refuses callers and store faults.
//   - federations_test.go: TestUnitRemovedFollowerLeavesFederations takes
//     a follower removed through pfed, or unpaired by the follower, out of
//     every federation that named it, and a store fault removes nothing.
//   - distribution_test.go: TestUnitDistributionPairingReports exchanges
//     the reports whichever side issues and keeps them across another use
//     case; TestUnitDistributionMinorVersion refuses 1.1 on either side
//     while the older use cases pair; TestUnitDistributionInvalidReports
//     refuses missing and invalid reports; TestUnitDistributionStatusRefresh
//     records changes from a probe and from a pulled peer's read;
//     TestUnitDistributionPeers lists edges, one edge and Self.
//   - trusted_keys_test.go: TestUnitReceiveTrustedKeys trusts a
//     distribution peer's keys, repeats without change and refuses by
//     class; TestUnitPushTrustedKeys pushes only to a distribution peer
//     this instance calls and maps each failure to its reason.
//   - administrator_test.go: TestUnitPairingAdministrator admits a current
//     administrator and refuses an anonymous, demoted or removed caller and
//     each access contract that is missing or fails.
package pairing
