package federated

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// ErrUnavailable reports a member the configuration could not reach: the
// network, a timeout, TLS, or an answer that does not verify.
var ErrUnavailable = errors.New("federated member unavailable")

// RemoteRefusal is a member's refusal of the configuration: the status and
// message it answered with. Sending it again would get the same answer.
type RemoteRefusal struct {
	Status  int
	Message string
}

func (e *RemoteRefusal) Error() string {
	return "member answered " + strconv.Itoa(e.Status) + ": " + e.Message
}

// Remote sends a federated repository's configuration to a member: the peer
// API's PUT /repositories/{repoKey} through the signed peer client
// (decision 0021), and asks it for a full sync. It wraps ErrUnavailable
// when no verified answer arrived and returns *RemoteRefusal for any
// status but 204.
type Remote interface {
	// PutConfiguration sends cfg with the stamp it is stored under, which
	// the member compares with its own before it stores anything. A member
	// that declines the configuration as older answers 204 like one that
	// stored it: sending it again could never succeed. To a forced send it
	// declines, the member answers the newer stamp it holds, which is
	// returned; every other answer returns the zero stamp.
	PutConfiguration(
		ctx context.Context, peer model.Peer, remoteKey string, stream string,
		cfg map[string]any, stamp model.ConfigStamp, forced bool,
	) (model.ConfigStamp, error)
	// RequestResync asks the member to resynchronise stream from this
	// instance with a full sync (the peer API's POST
	// /streams/{stream}/resync), with the same errors.
	RequestResync(ctx context.Context, peer model.Peer, stream string, forced bool) error
}

// Sender runs ConfigSyncKind: it sends a repository's current configuration
// to one member, with its stamp. It reads what it sends when it runs, so a
// run that follows several changes sends the latest once, and a repository
// or member gone by then completes with nothing sent. So does an item whose
// repository has taken a member's configuration since it was queued
// (Membership.supersede): what it would send is no longer this instance's
// change.
//
// An item the configSync operation queued is forced (forcedPayload): the
// administrator asked for this instance's configuration on every member,
// whatever they hold. A member that holds a newer one declines it and
// answers its stamp, and Send then stamps this instance's configuration
// above it and queues every member again (raise).
type Sender struct {
	Membership   Membership
	Repositories interface {
		Get(ctx context.Context, key string) (repo.Config, error)
	}
	Remote Remote
	Log    *slog.Logger
}

func (s Sender) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

// Send is the work handler. An unreachable member is logged as unavailable
// and retried for as long as it stays a member: the error wraps
// work.ErrUnsettled, which the queue retries with its capped backoff and
// never parks, so a member that returns after any outage receives the
// configuration. A member's refusal is logged and parked (work.ErrPermanent)
// until the next change or configSync queues the item again; a 5xx is a
// failure on the member's side, not a refusal, and is retried, or a
// passing fault there would leave the member's copy stale with only a log
// line to show it.
func (s Sender) Send(ctx context.Context, item work.WorkItem) error {
	peerID, key, ok := parseSyncKey(item.Key)
	if !ok {
		return fmt.Errorf("%w: configSync key %q", work.ErrPermanent, item.Key)
	}
	c, stamp, err := s.read(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("configSync %s: %w", key, err)
	}
	if c.Class != repo.Federated {
		return nil
	}
	// Read after the configuration, never before: Receiver.Apply stores a
	// member's configuration and the mark in one transaction, so a run that
	// read the adopted configuration above is certain to find the mark
	// here. The other order would let an adoption land between the two
	// reads and send the member's configuration back to it. item.Payload is
	// the payload at lease time and misses a mark set during this run.
	queued, err := s.Membership.Store.WorkQueue().Get(ctx, item.Kind, item.Key)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("configSync %s: %w", key, err)
	}
	if err == nil && adopted(queued.Payload) {
		return nil
	}
	force := err == nil && forced(queued.Payload)
	selfBase, err := s.Membership.SelfBase(ctx)
	if err != nil {
		return err
	}
	if selfReceiver(c, selfBase) {
		return nil
	}
	st := s.Membership.Store
	members, err := st.Federation().Members(ctx, key)
	if err != nil {
		return fmt.Errorf("configSync %s: %w", key, err)
	}
	var member model.FederationMember
	for _, m := range members {
		if m.PeerInstanceID == peerID {
			member = m
		}
	}
	if member.PeerInstanceID == "" {
		return nil
	}
	peer, err := st.Peers().Get(ctx, peerID)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("configSync %s: %w", key, err)
	}
	self, err := s.Membership.SelfBase(ctx)
	if err != nil {
		return err
	}
	body, err := Payload(c, self)
	if err != nil {
		return err
	}
	held, err := s.Remote.PutConfiguration(ctx, peer, member.RemoteRepoKey, model.RepositoryStream(key), body, stamp, force)
	var refusal *RemoteRefusal
	switch {
	case err == nil && force && held.Compare(stamp) > 0:
		return s.raise(ctx, item, key, stamp, held)
	case err == nil:
		return nil
	case errors.As(err, &refusal) && refusal.Status < http.StatusInternalServerError:
		s.log().ErrorContext(ctx, "federated member refused the repository configuration",
			"repository", key, "member", repo.MemberURL(member.BaseURL, member.RemoteRepoKey),
			"status", refusal.Status, "message", refusal.Message)
		return fmt.Errorf("%w: configSync %s: %w", work.ErrPermanent, key, err)
	default:
		s.log().WarnContext(ctx, "federated member is unavailable; its configuration sync is retried",
			"repository", key, "member", repo.MemberURL(member.BaseURL, member.RemoteRepoKey), "error", err)
		return fmt.Errorf("%w: configSync %s: %w", work.ErrUnsettled, key, err)
	}
}

// raise stamps this instance's configuration of repository key above held,
// the stamp of the member that declined a forced send of it under sent, and
// queues it to every member again, all in one transaction: the stamp and
// the sends it calls for commit together or not at all, so a crash leaves
// either the forced item, which runs again, or the raised stamp with its
// sends in the durable queue.
//
// The member that declined is queued unforced. A forced send therefore
// raises once and then takes its place in the order like any change: two
// members whose administrators both force would otherwise outbid each other
// for as long as both are up. The other members keep the force their own
// items still carry (Membership.Enqueue), each good for one raise too.
//
// Nothing is raised when the configuration is no longer the one sent: a
// change made here since has its own stamp and sends, and one taken from a
// member has replaced what the administrator asked to force. Nor past
// model.MaxConfigCounter, where the next change here could not be counted.
func (s Sender) raise(ctx context.Context, item work.WorkItem, key string, sent, held model.ConfigStamp) error {
	ms := s.Membership
	st := ms.Store
	//nolint:wrapcheck // each step names what failed
	return st.Tx(ctx, func(ctx context.Context) error {
		current, err := st.Federation().ConfigStamp(ctx, key)
		if err != nil {
			return fmt.Errorf("configuration stamp of %s: %w", key, err)
		}
		if current != sent {
			return nil
		}
		if !held.Valid() || held.Counter >= model.MaxConfigCounter {
			s.log().ErrorContext(ctx, "a federated member answered a forced configuration with a stamp that cannot be raised",
				"repository", key, "held_counter", held.Counter, "held_origin", held.Origin)
			return fmt.Errorf("%w: configSync %s: the member's configuration stamp cannot be raised", work.ErrPermanent, key)
		}
		self, err := instance.EnsureID(ctx, st)
		if err != nil {
			return fmt.Errorf("configuration stamp origin: %w", err)
		}
		members, err := st.Federation().Members(ctx, key)
		if err != nil {
			return fmt.Errorf("configSync %s: %w", key, err)
		}
		if err := ms.Enqueue(ctx, key, members); err != nil {
			return err
		}
		// After Enqueue, which would have kept this item's force.
		if err := st.WorkQueue().Enqueue(ctx, ConfigSyncKind, item.Key, nil, ms.now()); err != nil {
			return fmt.Errorf("queue configSync of %s: %w", key, err)
		}
		// The queue before the stamp, as Membership.Reconcile orders them.
		return ms.restamp(ctx, key, current, held.Next(self))
	})
}

// stampReads bounds how often read starts over. A change lands between its
// reads only while configurations are being stored as fast as it reads
// them; the item is retried when that outlasts the bound.
const stampReads = 3

// read returns repository key's configuration and the stamp it is stored
// under. The two are separate rows read by separate statements, which at
// read committed may see different commits: a configuration sent under the
// stamp of the one before it would be declined by a member that needs it,
// and one sent under the stamp of the one after it would be stored as a
// change it is not. Every change replaces the stamp in the transaction that
// stores the configuration, so a stamp that reads the same before and after
// is the stamp of the configuration read in between.
func (s Sender) read(ctx context.Context, key string) (repo.Config, model.ConfigStamp, error) {
	stamps := s.Membership.Store.Federation()
	before, err := stamps.ConfigStamp(ctx, key)
	if err != nil {
		return repo.Config{}, model.ConfigStamp{}, fmt.Errorf("configuration stamp: %w", err)
	}
	for range stampReads {
		c, err := s.Repositories.Get(ctx, key)
		if err != nil {
			return repo.Config{}, model.ConfigStamp{}, err //nolint:wrapcheck // Send names the repository
		}
		after, err := stamps.ConfigStamp(ctx, key)
		if err != nil {
			return repo.Config{}, model.ConfigStamp{}, fmt.Errorf("configuration stamp: %w", err)
		}
		if after == before {
			return c, after, nil
		}
		before = after
	}
	return repo.Config{}, model.ConfigStamp{}, fmt.Errorf("%w: the configuration kept changing while it was read", work.ErrUnsettled)
}

// Receiver applies a configuration a member sends (the peer API's PUT
// /repositories/{repoKey}): it creates or updates this instance's copy,
// checked against this instance's own peers, unless the copy it holds is
// newer (model.ConfigStamp).
type Receiver struct {
	Membership Membership
	// Repositories writes without consumer lifecycles: Apply reconciles
	// membership itself, without queueing configSync back to the sender.
	Repositories artifactsapi.Repositories
	// EdgeRole refuses every configuration a member sends: an edge holds no
	// federated repositories (decision 0023, "Edge role").
	EdgeRole bool
	// Log records the configurations declined as older; nil is the default
	// logger.
	Log *slog.Logger
}

func (r Receiver) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}

// Errors Apply reports besides *RefusalError, which the peer API answers
// 403 and 409.
var (
	// ErrNotFederatedPeer: the caller holds no two-way federated
	// repository trust with this instance.
	ErrNotFederatedPeer = fmt.Errorf("caller is not paired for %s: %w", model.UseFederatedRepo, kernel.ErrForbidden)
	// ErrOtherRepository: the key names a repository here that is not a
	// federated repository of the same package type.
	ErrOtherRepository = fmt.Errorf("repository exists and is not the same federated repository: %w", kernel.ErrConflict)
)

// Apply stores the configuration caller sent for repoKey under stamp, all or
// nothing, unless this instance holds a newer one (decision 0022,
// "Configuration order"). The caller must hold federated-repo/* with this
// instance: a member it paired with only federated-repo/r receives and
// never sends (decision 0022). The configuration must be a federated
// repository whose members name this instance at its own base URL and
// repoKey and the caller among the others; every other member must be a
// peer of this instance too.
//
// A configuration older than the one held is declined, not refused: Apply
// returns nil with nothing stored, because the sender's retry could never
// succeed, and queues this instance's own configuration to the sender
// (decline). The same stamp as the one held is the same change and is
// answered without storing it again.
//
// forced is the sender's administrator asking for its configuration on
// every member (the configSync operation). It changes two answers. The same
// stamp is stored again, which repairs a copy edited here without a stamp
// (a receiving-only member's). An older one is still declined, but Apply
// returns the stamp held, for the sender to stamp its configuration above
// and send again, and queues nothing back: this instance's configuration
// arriving first would replace the one the administrator asked to keep.
// Every other outcome returns the zero stamp.
func (r Receiver) Apply(
	ctx context.Context, caller model.Peer, repoKey string, cfg map[string]any, stamp model.ConfigStamp, forced bool,
) (model.ConfigStamp, error) {
	var held model.ConfigStamp
	return held, r.receive(ctx, caller, repoKey, cfg, stamp, forced, &held)
}

func (r Receiver) receive(
	ctx context.Context, caller model.Peer, repoKey string, cfg map[string]any, stamp model.ConfigStamp, forced bool,
	answer *model.ConfigStamp,
) error {
	if !caller.Has(model.UseFederatedRepo) && (!caller.Has(model.UseFederatedRepoRead) || !caller.ReceivesFederationOnly) {
		return ErrNotFederatedPeer
	}
	var c repo.Config
	raw, err := json.Marshal(cfg)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil {
		return refuse("The configuration is not a repository configuration: %v", err)
	}
	if c.Class != repo.Federated {
		return refuse("The configuration is not a federated repository")
	}
	if r.EdgeRole {
		return &RefusalError{Message: artifactsapi.MsgEdgeFederation}
	}
	if !stamp.Valid() {
		return refuse("The configuration's change counter and origin are not a configuration stamp")
	}
	// A stamp replaced between the comparison and the store rolls the
	// transaction back (ErrStampMoved); the next attempt compares against
	// the stamp that replaced it.
	for range stampReads {
		*answer = model.ConfigStamp{}
		if err = r.apply(ctx, caller, repoKey, c, raw, stamp, forced, answer); !errors.Is(err, ErrStampMoved) {
			break
		}
	}
	return err
}

func (r Receiver) apply(
	ctx context.Context, caller model.Peer, repoKey string, c repo.Config, raw []byte, stamp model.ConfigStamp, forced bool,
	answer *model.ConfigStamp,
) error {
	st := r.Membership.Store
	//nolint:wrapcheck // each step names what failed, and refusals keep their type
	return st.Tx(ctx, func(ctx context.Context) error {
		current, err := st.Peers().Get(ctx, caller.InstanceID)
		if errors.Is(err, kernel.ErrNotFound) {
			return ErrNotFederatedPeer
		}
		if err != nil {
			return fmt.Errorf("configuration sender trust: %w", err)
		}
		if !current.Has(model.UseFederatedRepo) && (!current.Has(model.UseFederatedRepoRead) || !current.ReceivesFederationOnly) {
			return ErrNotFederatedPeer
		}
		self, err := r.Membership.SelfBase(ctx)
		if err != nil {
			return err
		}
		if err := namesBoth(c, repoKey, self, caller); err != nil {
			return err
		}
		// From here the configuration is this instance's: its own key, and
		// its own member found as Admit finds it.
		c.Key = repoKey
		held, err := st.Federation().ConfigStamp(ctx, repoKey)
		if err != nil {
			return fmt.Errorf("configuration stamp of %s: %w", repoKey, err)
		}
		stored, err := r.Repositories.Get(ctx, repoKey)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			// No configuration is held, so there is none to keep: the
			// stamp left by a repository deleted here orders nothing.
			if err := r.create(ctx, c); err != nil {
				return err
			}
			return r.Membership.restamp(ctx, repoKey, held, stamp)
		case err != nil:
			return fmt.Errorf("read repository %s: %w", repoKey, err)
		case stored.Class != repo.Federated || stored.PackageType != c.PackageType:
			return ErrOtherRepository
		}
		switch order := stamp.Compare(held); {
		case order < 0 && forced:
			r.logDeclined(ctx, caller, repoKey, stamp, held, forced)
			*answer = held
			return nil
		case order < 0:
			return r.decline(ctx, caller, repoKey, stamp, held)
		case order == 0 && stamp.Stamped() && !forced:
			return nil
		}
		// Two unstamped configurations carry no order, and the last to
		// arrive is stored, as before stamps existed.
		if err := r.update(ctx, stored, raw); err != nil {
			return err
		}
		return r.Membership.restamp(ctx, repoKey, held, stamp)
	})
}

// decline keeps the configuration held, which is newer than the one caller
// sent, and queues it to caller. Nothing else is certain to: the member
// whose change the held configuration is queued it to every member when it
// made it, but that delivery may have ended before caller came to hold
// something older again (a restore from a backup, a repository created
// anew), may be parked on a refusal, or may be this instance's own and
// already complete. A caller that sends no stamps never learns it was
// declined either. The item is queued with no payload, which lifts the
// adopted mark (supersede): this one send of a configuration taken from a
// member is wanted, and the caller compares its stamp like any other.
func (r Receiver) decline(ctx context.Context, caller model.Peer, repoKey string, stamp, held model.ConfigStamp) error {
	r.logDeclined(ctx, caller, repoKey, stamp, held, false)
	members, err := r.Membership.Store.Federation().Members(ctx, repoKey)
	if err != nil {
		return fmt.Errorf("federated repository members: %w", err)
	}
	members = slices.DeleteFunc(members, func(m model.FederationMember) bool { return m.PeerInstanceID != caller.InstanceID })
	return r.Membership.Enqueue(ctx, repoKey, members)
}

// namesBoth checks the members name this instance (at self with repoKey)
// and the caller.
func namesBoth(c repo.Config, repoKey, self string, caller model.Peer) error {
	var me, sender bool
	for _, m := range c.Members {
		base, key, err := model.ParseMemberURL(m.URL)
		if err != nil {
			return refuse("Federated member '%s' is not a valid member URL", m.URL)
		}
		me = me || self != "" && key == repoKey && base == repo.NormalizeMemberBase(self)
		sender = sender || base == repo.NormalizeMemberBase(caller.BaseURL)
	}
	if !me {
		return refuse("No member of the configuration is this instance's repository '%s'", repoKey)
	}
	if !sender {
		return refuse("No member of the configuration is the sending instance")
	}
	return nil
}

func (r Receiver) create(ctx context.Context, c repo.Config) error {
	existing, err := r.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return fmt.Errorf("list repositories: %w", err)
	}
	if c, err = r.Repositories.PrepareCreate(c, existing); err != nil {
		return asRefusal(err)
	}
	if err := r.Membership.Admit(ctx, &c); err != nil {
		return err
	}
	if err := r.Repositories.Create(ctx, c); err != nil {
		return fmt.Errorf("create repository %s: %w", c.Key, err)
	}
	return r.Membership.Reconcile(ctx, c, false)
}

func (r Receiver) update(ctx context.Context, stored repo.Config, raw []byte) error {
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(raw, &patch); err != nil {
		return refuse("The configuration is not a repository configuration: %v", err)
	}
	// The key is this instance's, which Merge refuses to change.
	delete(patch, "key")
	c, err := r.Repositories.Merge(stored, patch)
	if err != nil {
		return asRefusal(err)
	}
	if err := r.Membership.Admit(ctx, &c); err != nil {
		return err
	}
	if err := r.Repositories.Update(ctx, c); err != nil {
		return fmt.Errorf("update repository %s: %w", c.Key, err)
	}
	return r.Membership.Reconcile(ctx, c, false)
}

// asRefusal keeps a validation refusal's message as a *RefusalError and
// passes anything else on.
func asRefusal(err error) error {
	if errors.Is(err, repo.ErrInvalid) || errors.Is(err, kernel.ErrInvalid) || isBadRequest(err) {
		return &RefusalError{Message: err.Error()}
	}
	return err
}

// isBadRequest reports the artifacts module's 400 refusals (PrepareCreate's
// key and validation answers), which are apierrors.
func isBadRequest(err error) bool {
	var e *apierror.Error
	return errors.As(err, &e) && e.Status == http.StatusBadRequest
}

func (r Receiver) logDeclined(ctx context.Context, caller model.Peer, repoKey string, stamp, held model.ConfigStamp, forced bool) {
	r.log().InfoContext(ctx, "declined a federated repository configuration older than the one held",
		"repository", repoKey, "sender", caller.InstanceID, "forced", forced,
		"received_counter", stamp.Counter, "received_origin", stamp.Origin,
		"held_counter", held.Counter, "held_origin", held.Origin)
}
