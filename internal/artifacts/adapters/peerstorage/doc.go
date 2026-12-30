// Package peerstorage reads ordinary peer Storage API metadata through P9.
//
// # Role
//
// This artifacts adapter implements core/pull.Peer. It selects bounded windows
// from complete ordinary HTTP storage listings without Smart negotiation.
//
// # Inputs
//
// New takes the owning remote source service, current caller/configuration,
// upstream selection root and the owner's canonical permission scope. Files
// accepts a bounded local continuation; Inspect and Properties accept paths
// inside that selection.
//
// # Outputs
//
// Reader returns verified computed file facts, folder identity and separate
// property snapshots. A page takes each file's size, SHA-256 and lastModified
// from the one recursive file list, as 7.x pull replication reads its peer's
// tree; only a listed file lacking one of them is inspected through file info
// (#1895). Its cursors bind the source lifetime, options revision and
// selected scope using a hash, never raw credentials or options.
//
// # Invariants
//
// All network work uses P9 authorization, transport, offline and circuit policy.
// Management documents are transient and cannot populate artifact/cache state;
// each is one GET, without the HEAD preflight of an artifact download.
// No arbitrary URLs, writes or upstream pagination parameters are exposed.
// Complete metadata is validated before a page is returned; no transaction
// spans HTTP. The owner authorizes mapped file paths before consuming their
// facts or admitting content. Native file mapping deduplicates aliases in the
// canonical namespace before keyset pagination and binds the mapping revision
// and original selection into restart cursors.
//
// # References
//
// Decisions 0007 (remote repositories), 0032 (package format handlers), 0044 (module
// ownership), and P11 REP-03 / GitHub issue 1762.
//
// # Status
//
// P23 LIFE-02 (#2784): Files and the virtual listing leave the peer's
// evidence folder out before the page limit is counted, and a root inside
// it lists nothing without asking the peer; an exact lookup is unchanged.
// TestAccPullListingLeavesEvidenceOut.
//
// Ordinary read-only discovery is implemented. Durable pull orchestration,
// native content admission and public execution are separate consumers; this
// package does not claim a completed replication run.
//
// # Testing
//
// TestAcc cases use chi and real P9 transport with an owning repository/store.
// They cover complete bounded pages, restart cursors, metadata integrity,
// computed checksums, offline/no-store/alias refusal, redirect limits and
// blocked response revocation or source/credential changes. Source contract
// unit tests reject unrecognized transient query modes before transport.
package peerstorage
