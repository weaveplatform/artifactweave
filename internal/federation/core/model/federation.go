package model

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
)

// ErrInvalidMemberURL reports a federation member URL that does not name a
// repository on an instance.
var ErrInvalidMemberURL = errors.New("invalid federation member URL")

// FederationMember is one member of a federated repository, normalised from
// the repository's members list. Members are peers paired for federation
// (decision 0022); BaseURL is the member's base URL as 7.x normalizes it,
// ending in /artifactory, and RemoteRepoKey the repository's key on that
// peer.
type FederationMember struct {
	RepoKey        string
	PeerInstanceID string
	BaseURL        string
	RemoteRepoKey  string
	Mode           repo.MemberMode
	Enabled        bool
}

// Receiver reports whether the member only receives (decision 0022).
func (m FederationMember) Receiver() bool { return m.Mode == repo.ModeReceiver }

// MaxConfigCounter bounds the counter a member may send. Next adds one to
// whatever is stored, so a counter near the integer's limit, adopted from a
// faulty member, would wrap on the next change here and make every later
// configuration of this repository the oldest. 2^53 also survives a JSON
// number, should the stamp ever travel in a body.
const MaxConfigCounter = int64(1) << 53

// MaxConfigOrigin bounds an origin's length; instance ids are far shorter.
const MaxConfigOrigin = 128

// ConfigStamp orders the configurations of one federated repository
// (decision 0022, "Configuration order"): Counter counts the changes the
// configuration has been through, and Origin is the instance that made the
// last of them. The zero value is a configuration nothing has stamped: one
// stored before stamps existed, or sent by a member that does not send them.
type ConfigStamp struct {
	Counter int64
	Origin  string
}

// Stamped reports a configuration that a change has stamped.
func (s ConfigStamp) Stamped() bool { return s.Counter > 0 }

// Compare is negative when s is older than o, zero when they are the same
// change and positive when s is newer: the higher counter, and between equal
// counters the origin that sorts higher. Two members that change a
// configuration without hearing of each other reach the same counter; the
// origin settles it the same way on every member, which is what makes them
// converge whatever order the two arrive in.
func (s ConfigStamp) Compare(o ConfigStamp) int {
	if c := cmp.Compare(s.Counter, o.Counter); c != 0 {
		return c
	}
	return strings.Compare(s.Origin, o.Origin)
}

// Next is the stamp of a change made on instance self to a configuration
// stamped s.
func (s ConfigStamp) Next(self string) ConfigStamp {
	return ConfigStamp{Counter: s.Counter + 1, Origin: self}
}

// Valid reports a stamp a member may send: unstamped with no origin, or a
// counter within MaxConfigCounter with an origin within MaxConfigOrigin.
func (s ConfigStamp) Valid() bool {
	if s.Counter == 0 {
		return s.Origin == ""
	}
	return s.Counter > 0 && s.Counter <= MaxConfigCounter && s.Origin != "" && len(s.Origin) <= MaxConfigOrigin
}

// ParseMemberURL splits a member URL into its base URL, normalized by 7.x's
// rule (trailing slashes trimmed, /artifactory appended when missing), and
// the repository key, its last path element (research 40, section 3).
func ParseMemberURL(raw string) (baseURL, repoKey string, err error) {
	base, key, err := repo.SplitMemberURL(raw)
	if err != nil {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidMemberURL, raw)
	}
	return base, key, nil
}

// IsSelfMember reports whether a member URL names this instance's own
// member of repository key: the stored placeholder, or selfBase (this
// instance's federatedRepoUrlBase, or urlBase when that is empty) with the
// repository's key (FederatedMemberUtils.java:126-129).
func IsSelfMember(raw, key, selfBase string) bool {
	base, memberKey, err := repo.SplitMemberURL(raw)
	if err != nil || memberKey != key {
		return false
	}
	return base == repo.SelfMemberBase ||
		strings.TrimSpace(selfBase) != "" && base == repo.NormalizeMemberBase(selfBase)
}

// MembersOf lists a federated repository's members from its configuration,
// skipping this instance's own (IsSelfMember). The peer instance id is
// resolved later against the peer table.
func MembersOf(cfg *repo.Config, selfBase string) ([]FederationMember, error) {
	var out []FederationMember
	for _, m := range cfg.Members {
		base, key, err := ParseMemberURL(m.URL)
		if err != nil {
			return nil, err
		}
		if IsSelfMember(m.URL, cfg.Key, selfBase) {
			continue
		}
		out = append(out, FederationMember{
			RepoKey:       cfg.Key,
			BaseURL:       base,
			RemoteRepoKey: key,
			Mode:          m.Mode,
			Enabled:       m.Enabled == nil || m.Enabled.Bool(),
		})
	}
	return out, nil
}

// FederationPriority orders the dispatch of a repository's outbox batches.
type FederationPriority string

// Federation priorities.
const (
	PriorityHigh     FederationPriority = "HIGH"
	PriorityStandard FederationPriority = "STANDARD"
)

// FederationSettings are artifactweave's per-repository federation switches.
// They have no field in JFrog's repository JSON, so they are stored as their
// own document beside the repository configuration.
type FederationSettings struct {
	Priority             FederationPriority `json:"priority,omitempty"`
	PropagateCreatedTime bool               `json:"propagate_created_time,omitempty"`
	Disabled             bool               `json:"disabled,omitempty"`
}

// SyncStatus is a federated repository's reported state.
type SyncStatus string

// Sync statuses.
const (
	SyncSyncing         SyncStatus = "SYNCING"
	SyncFullSyncRunning SyncStatus = "FULL_SYNC_RUNNING"
	SyncDisabled        SyncStatus = "DISABLED"
	SyncOutOfSync       SyncStatus = "OUT_OF_SYNC"
)

// DeriveSyncStatus applies decision 0022: disabled wins, then a running
// snapshot, then out of sync when any member lags beyond the threshold.
func DeriveSyncStatus(
	s FederationSettings,
	fullSyncRunning bool,
	lags []time.Duration,
	threshold time.Duration,
) SyncStatus {
	switch {
	case s.Disabled:
		return SyncDisabled
	case fullSyncRunning:
		return SyncFullSyncRunning
	}
	for _, l := range lags {
		if l > threshold {
			return SyncOutOfSync
		}
	}
	return SyncSyncing
}

// FullSyncRun is one snapshot resynchronisation of a stream from a peer
// (decision 0021, Full sync): RepoKey is set for a repository's stream.
// Phase, Cursor and LastKey are how far it has got, stored with each
// applied page, so a run a restart interrupts resumes where it stopped.
type FullSyncRun struct {
	ID             int64
	RepoKey        string
	PeerInstanceID string
	Forced         bool
	SnapshotSeq    int64
	Started        time.Time
	Finished       time.Time
	Status         retentionapi.RunStatus
	ResultPaths    []string
	Stream         string
	Phase          FullSyncPhase
	// Cursor is the peer's next_cursor for the page after the last applied
	// one, "" before the first page and after the last.
	Cursor string
	// LastKey is the key of the last applied page's last entry.
	LastKey string
	// Pass is which of the stream kind's passes over the snapshot the run
	// is in, from 1, and 0 for a run that walks the snapshot once: its kind
	// has one pass, or the peer cannot serve a snapshot from its start
	// again.
	Pass int
	// Message is why the run last failed, or stopped.
	Message string
}

// FullSyncPhase is the part of a full sync a run is in.
type FullSyncPhase string

// Full-sync phases.
const (
	// FullSyncSnapshot reads and applies the peer's snapshot.
	FullSyncSnapshot FullSyncPhase = "snapshot"
	// FullSyncStream applies the peer's entries after the snapshot's
	// sequence, until it has caught up.
	FullSyncStream FullSyncPhase = "stream"
)
