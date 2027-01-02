package topology

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Store is what the view reads and writes: the peer records, this
// instance's identity and the topologies, with the unit of work a
// topology's check and write share.
type Store interface {
	tx.Runner
	tx.ReadRunner
	Peers() port.PeerStore
	Instance() instance.InstanceStore
	Platform() port.PlatformStore
}

// Service derives the JPDs from the peer records plus this instance
// (decision 0025, "JPD means peer"). It keeps no records of its own, so a
// JPD appears and disappears with its pairing.
type Service struct {
	Store Store
	// Self is the base URL this instance pairs as, which peers reach it at.
	Self func(ctx context.Context) (string, error)
	// Site is this instance's distribution.* settings, the report its
	// distribution peers record (pairing.Service.Site): the local JPD
	// takes its name and location from it, so this instance lists itself
	// as its peers list it.
	Site api.DistributionSite
	// StaleAfter is the pairing service's stale window: a peer unseen for
	// longer reads OFFLINE. It is a function because the probe interval
	// that sets it is supplied after the module is built.
	StaleAfter func() time.Duration
	// Authorize refuses a caller who is not currently an administrator;
	// List calls it first. The Topology contract does not, since its
	// callers are modules that authorise their own.
	Authorize func(ctx context.Context) error
	// Now defaults to the clock.
	Now func() time.Time
	// Linked returns the keys of the repositories whose gridTopologyId is
	// key, which keep the topology from being deleted; nil links none.
	Linked func(ctx context.Context, key string) ([]string, error)
	// Follow runs in an update's transaction once the topology is stored,
	// so the repositories linking key take its sites as members at once;
	// its refusal, a *Error, rolls the update back. nil follows nothing.
	Follow func(ctx context.Context, key string) error
}

var _ api.Topology = Service{}

// Filter narrows List as GET /grid/api/v1/jpds's query does. Name and URL
// take * for any run of characters and otherwise match exactly; Tag
// matches only * or "", since JPDs carry no tags; Status "" matches any.
type Filter struct {
	Name, URL, Tag string
	Status         api.JPDStatus
}

// ErrInvalidFilter reports a filter with an unknown status.
var ErrInvalidFilter = fmt.Errorf("invalid JPD filter: %w", kernel.ErrInvalid)

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// List returns the JPDs f matches, ordered as JPDs orders them, to a
// caller Authorize admits. The caller is checked before the filter, so a
// refused caller learns nothing from which filters are valid.
func (s Service) List(ctx context.Context, f Filter) ([]api.JPD, error) {
	if err := s.admit(ctx); err != nil {
		return nil, err
	}
	if f.Status != "" && !f.Status.Known() {
		return nil, fmt.Errorf("%w: unknown status %q", ErrInvalidFilter, f.Status)
	}
	all, err := s.JPDs(ctx)
	if err != nil {
		return nil, err
	}
	name, url := wildcard(f.Name), wildcard(f.URL)
	out := make([]api.JPD, 0, len(all))
	for _, j := range all {
		if name.MatchString(j.Name) && url.MatchString(j.URL) &&
			(f.Tag == "" || f.Tag == "*") && (f.Status == "" || f.Status == j.Status) {
			out = append(out, j)
		}
	}
	return out, nil
}

// wildcard compiles a filter pattern: * is any run of characters, every
// other character itself, and "" matches anything, as an omitted filter.
func wildcard(pattern string) *regexp.Regexp {
	if pattern == "" {
		pattern = "*"
	}
	parts := strings.Split(pattern, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile("^" + strings.Join(parts, ".*") + "$")
}

// JPDs returns this instance and every paired peer, ordered by name and
// then ID.
func (s Service) JPDs(ctx context.Context) ([]api.JPD, error) {
	local, err := s.local(ctx)
	if err != nil {
		return nil, err
	}
	peers, err := s.Store.Peers().List(ctx, port.PeerFilter{})
	if err != nil {
		return nil, fmt.Errorf("list JPD peers: %w", err)
	}
	now, stale := s.now(), s.stale()
	out := make([]api.JPD, 0, len(peers)+1)
	out = append(out, local)
	for _, p := range peers {
		out = append(out, peerJPD(p, now, stale))
	}
	slices.SortFunc(out, func(a, b api.JPD) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// JPD returns this instance or one paired peer by ID.
func (s Service) JPD(ctx context.Context, id string) (api.JPD, error) {
	local, err := s.local(ctx)
	if err != nil {
		return api.JPD{}, err
	}
	if id == local.ID {
		return local, nil
	}
	p, err := s.Store.Peers().Get(ctx, id)
	if errors.Is(err, kernel.ErrNotFound) {
		return api.JPD{}, fmt.Errorf("JPD %s: %w", id, kernel.ErrNotFound)
	}
	if err != nil {
		return api.JPD{}, fmt.Errorf("read JPD peer %s: %w", id, err)
	}
	return peerJPD(p, s.now(), s.stale()), nil
}

func (s Service) stale() time.Duration {
	if s.StaleAfter != nil {
		if d := s.StaleAfter(); d > 0 {
			return d
		}
	}
	// The pairing service's own default, for a Service built without the
	// module's window.
	return pairing.StaleAfterProbes(pairing.DefaultProbeInterval)
}

// local is this instance: always ONLINE, since it is the one answering,
// named and located by its own distribution settings. An empty site name
// names it by its id, the default its distribution peers record too.
func (s Service) local(ctx context.Context) (api.JPD, error) {
	id, err := s.Store.Instance().ID(ctx)
	if err != nil {
		return api.JPD{}, fmt.Errorf("read local JPD identity: %w", err)
	}
	var url string
	if s.Self != nil {
		if url, err = s.Self(ctx); err != nil {
			return api.JPD{}, fmt.Errorf("read local JPD base URL: %w", err)
		}
	}
	return api.JPD{
		ID: id, Name: cmp.Or(s.Site.SiteName, id), URL: url, Local: true, Status: api.JPDOnline,
		Location: api.JPDLocation{CityName: s.Site.CityName, CountryCode: s.Site.CountryCode},
	}, nil
}

// peerJPD is one peer's JPD with its status derived at now.
func peerJPD(p model.Peer, now time.Time, stale time.Duration) api.JPD {
	status, message := Status(p, now, stale)
	return api.JPD{
		ID: p.InstanceID, Name: cmp.Or(p.DisplayName, p.FollowerID, p.InstanceID), URL: p.BaseURL,
		FollowerID: p.FollowerID,
		Status:     status, StatusMessage: message,
		Location: api.JPDLocation{CityName: p.CityName, CountryCode: p.CountryCode},
	}
}

// Status derives a peer's JPD status at now and explains it. The record's
// liveness was derived when it was last probed; deriving again here turns
// a peer OFFLINE as soon as its last sighting passes the stale window, not
// at the next probe, and keeps the two outcomes only a probe can observe:
// a rejected signature (UNAUTHORIZED) and failing use cases (PARTIAL).
func Status(p model.Peer, now time.Time, stale time.Duration) (api.JPDStatus, string) {
	failing := 0
	if p.Status == model.PeerPartial {
		failing = 1
	}
	status := p.DeriveStatus(now, stale, p.Status == model.PeerUnauthorized, failing)
	switch status {
	case model.PeerUnauthorized:
		return api.JPDUnauthorized, "The peer's signature or pairing was rejected"
	case model.PeerOffline:
		if !p.Compatible() {
			return api.JPDOffline, fmt.Sprintf("The peer speaks peer protocol %d.x, not %d.x",
				p.ProtocolVersion, instance.ProtocolVersion)
		}
		if p.LastSeen.IsZero() {
			return api.JPDOffline, "The peer has not answered a status read"
		}
		return api.JPDOffline, "The peer has not answered since " + p.LastSeen.UTC().Format(time.RFC3339)
	case model.PeerPartial:
		return api.JPDPartial, "Some of the peer's use cases are failing"
	default:
		return api.JPDOnline, ""
	}
}
