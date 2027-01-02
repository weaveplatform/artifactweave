package topology_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

const localID = "jfrt@00000000-0000-4000-8000-00000000000a"

// peers is the peer store the view reads: List and Get over a fixed set.
type peers struct {
	port.PeerStore
	all []model.Peer
	err error
}

func (p peers) List(context.Context, port.PeerFilter) ([]model.Peer, error) { return p.all, p.err }

func (p peers) Get(_ context.Context, id string) (model.Peer, error) {
	if p.err != nil {
		return model.Peer{}, p.err
	}
	for _, peer := range p.all {
		if peer.InstanceID == id {
			return peer, nil
		}
	}
	return model.Peer{}, kernel.ErrNotFound
}

type identity struct {
	instance.InstanceStore
	err error
}

func (i identity) ID(context.Context) (string, error) { return localID, i.err }

type store struct {
	peers    peers
	id       identity
	platform *platform
}

func (s store) Peers() port.PeerStore            { return s.peers }
func (s store) Instance() instance.InstanceStore { return s.id }
func (s store) Platform() port.PlatformStore     { return s.platform }

// Tx runs fn at once: the fakes hold nothing a rollback would undo.
func (s store) Tx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }

// ReadTx runs fn at once, like Tx.
func (s store) ReadTx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }

func (s store) AfterCommit(_ context.Context, fn func()) { fn() }

var now = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// synthetic is one peer in each state a JPD can show, with the record's
// last derived status where the view must keep it.
func synthetic() []model.Peer {
	base := func(id, name string, seen time.Duration, status model.PeerStatus) model.Peer {
		return model.Peer{
			InstanceID: id, DisplayName: name, BaseURL: "https://" + id[5:9] + ".example",
			ProtocolVersion: instance.ProtocolVersion, LastSeen: now.Add(-seen), Status: status,
		}
	}
	online := base("jfrt@b000-online", "Berlin", time.Minute, model.PeerOnline)
	online.CityName, online.CountryCode = "Berlin", "DE"
	stale := base("jfrt@c000-stale", "Cardiff", time.Hour, model.PeerOnline)
	never := base("jfrt@d000-never", "", 0, model.PeerOffline)
	never.LastSeen = time.Time{}
	rejected := base("jfrt@e000-rejected", "Edinburgh", time.Minute, model.PeerUnauthorized)
	partial := base("jfrt@f000-partial", "Frankfurt", time.Minute, model.PeerPartial)
	newer := base("jfrt@a000-newer", "Amsterdam", time.Minute, model.PeerOnline)
	newer.ProtocolVersion = instance.ProtocolVersion + 1
	return []model.Peer{online, stale, never, rejected, partial, newer}
}

func service(all []model.Peer) topology.Service {
	return topology.Service{
		Store:      store{peers: peers{all: all}},
		Self:       func(context.Context) (string, error) { return "https://local.example", nil },
		StaleAfter: func() time.Duration { return 10 * time.Minute },
		Authorize:  func(context.Context) error { return nil },
		Now:        func() time.Time { return now },
	}
}

// TestUnitJPDsDeriveStatusFromPeerRecords lists this instance and each
// synthetic peer: the status follows the last sighting against the stale
// window and the protocol version, keeps what only a probe can observe
// (UNAUTHORIZED, PARTIAL), and every status but ONLINE is explained.
func TestUnitJPDsDeriveStatusFromPeerRecords(t *testing.T) {
	got, err := service(synthetic()).JPDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]api.JPDStatus{
		"Amsterdam": api.JPDOffline, "Berlin": api.JPDOnline, "Cardiff": api.JPDOffline,
		"Edinburgh": api.JPDUnauthorized, "Frankfurt": api.JPDPartial,
		"jfrt@d000-never": api.JPDOffline, localID: api.JPDOnline,
	}
	var names []string
	for _, j := range got {
		names = append(names, j.Name)
		if j.Status != want[j.Name] {
			t.Errorf("%s: status %s, want %s", j.Name, j.Status, want[j.Name])
		}
		if (j.Status == api.JPDOnline) != (j.StatusMessage == "") {
			t.Errorf("%s: status %s with message %q", j.Name, j.Status, j.StatusMessage)
		}
		if j.Local != (j.ID == localID) {
			t.Errorf("%s: local %v", j.Name, j.Local)
		}
	}
	if !slices.IsSorted(names) || len(names) != len(want) {
		t.Errorf("JPDs %v, want all of them ordered by name", names)
	}
	berlin := got[slices.IndexFunc(got, func(j api.JPD) bool { return j.Name == "Berlin" })]
	if berlin.Location != (api.JPDLocation{CityName: "Berlin", CountryCode: "DE"}) || berlin.URL != "https://b000.example" {
		t.Errorf("Berlin's location and URL: %+v", berlin)
	}
	local := got[slices.IndexFunc(got, func(j api.JPD) bool { return j.Local })]
	if local != (api.JPD{ID: localID, Name: localID, URL: "https://local.example", Local: true, Status: api.JPDOnline}) {
		t.Errorf("local JPD %+v", local)
	}
	for name, fragment := range map[string]string{
		"Amsterdam": "peer protocol 2.x", "Cardiff": "since 2026-11-30T11:00:00Z",
		"jfrt@d000-never": "has not answered a status read",
	} {
		j := got[slices.IndexFunc(got, func(j api.JPD) bool { return j.Name == name })]
		if !strings.Contains(j.StatusMessage, fragment) {
			t.Errorf("%s: message %q does not say %q", name, j.StatusMessage, fragment)
		}
	}
}

// TestUnitJPDStatusFollowsLiveness walks one peer through a partition and
// its recovery as the records show it: ONLINE while seen, OFFLINE once the
// last sighting is older than the window, even before the next probe
// rewrites the record, and ONLINE again once a probe sees it.
func TestUnitJPDStatusFollowsLiveness(t *testing.T) {
	stale := 2 * time.Second
	p := model.Peer{
		InstanceID: "jfrt@peer", ProtocolVersion: instance.ProtocolVersion,
		LastSeen: now, Status: model.PeerOnline,
	}
	for _, step := range []struct {
		at   time.Time
		seen time.Time
		want api.JPDStatus
	}{
		{now.Add(time.Second), now, api.JPDOnline},
		{now.Add(3 * time.Second), now, api.JPDOffline},
		{now.Add(10 * time.Second), now.Add(9 * time.Second), api.JPDOnline},
	} {
		p.LastSeen = step.seen
		if got, _ := topology.Status(p, step.at, stale); got != step.want {
			t.Errorf("at %s, seen %s: %s, want %s", step.at, step.seen, got, step.want)
		}
	}
}

// TestUnitJPDLookup finds this instance and a peer by ID, and answers
// kernel.ErrNotFound for any other.
func TestUnitJPDLookup(t *testing.T) {
	svc := service(synthetic())
	local, err := svc.JPD(t.Context(), localID)
	if err != nil || !local.Local {
		t.Fatalf("local JPD %+v, %v", local, err)
	}
	peer, err := svc.JPD(t.Context(), "jfrt@e000-rejected")
	if err != nil || peer.Status != api.JPDUnauthorized || peer.Local {
		t.Fatalf("peer JPD %+v, %v", peer, err)
	}
	if _, err := svc.JPD(t.Context(), "jfrt@unknown"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unknown JPD: %v", err)
	}
}

// TestUnitJPDFilters applies the Grid query's filters: * wildcards on name
// and URL, exact matches otherwise, a tag only * matches, and a status.
func TestUnitJPDFilters(t *testing.T) {
	svc := service(synthetic())
	for _, c := range []struct {
		name string
		f    topology.Filter
		want []string
	}{
		{"none", topology.Filter{}, []string{"Amsterdam", "Berlin", "Cardiff", "Edinburgh", "Frankfurt", localID, "jfrt@d000-never"}},
		{"exact name", topology.Filter{Name: "Berlin"}, []string{"Berlin"}},
		{"name prefix", topology.Filter{Name: "*rt@*"}, []string{localID, "jfrt@d000-never"}},
		{"name is no regexp", topology.Filter{Name: "B.*"}, nil},
		{"url", topology.Filter{URL: "https://c000.*"}, []string{"Cardiff"}},
		{"any tag", topology.Filter{Tag: "*"}, []string{"Amsterdam", "Berlin", "Cardiff", "Edinburgh", "Frankfurt", localID, "jfrt@d000-never"}},
		{"a tag", topology.Filter{Tag: "prod"}, nil},
		{"status", topology.Filter{Status: api.JPDOffline}, []string{"Amsterdam", "Cardiff", "jfrt@d000-never"}},
		{"status and name", topology.Filter{Status: api.JPDOnline, Name: "jfrt@*"}, []string{localID}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := svc.List(t.Context(), c.f)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, j := range got {
				names = append(names, j.Name)
			}
			if !reflect.DeepEqual(names, c.want) {
				t.Errorf("names %v, want %v", names, c.want)
			}
		})
	}
}

// TestUnitJPDListRefusals checks the caller before the filter, so a refused
// caller learns nothing, and passes store failures on.
func TestUnitJPDListRefusals(t *testing.T) {
	boom := errors.New("boom")
	refused := service(synthetic())
	refused.Authorize = func(context.Context) error { return kernel.ErrForbidden }
	if _, err := refused.List(t.Context(), topology.Filter{Status: "BOGUS"}); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("refused caller: %v", err)
	}
	unbound := service(synthetic())
	unbound.Authorize = nil
	if _, err := unbound.List(t.Context(), topology.Filter{}); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("no authority: %v", err)
	}
	if _, err := service(synthetic()).List(t.Context(), topology.Filter{Status: "BOGUS"}); !errors.Is(err, topology.ErrInvalidFilter) ||
		!errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("unknown status: %v", err)
	}
	broken := service(nil)
	broken.Store = store{peers: peers{err: boom}}
	if _, err := broken.List(t.Context(), topology.Filter{}); !errors.Is(err, boom) {
		t.Errorf("peer list failure: %v", err)
	}
	if _, err := broken.JPD(t.Context(), "jfrt@peer"); !errors.Is(err, boom) {
		t.Errorf("peer read failure: %v", err)
	}
	broken.Store = store{id: identity{err: boom}}
	if _, err := broken.JPDs(t.Context()); !errors.Is(err, boom) {
		t.Errorf("identity failure: %v", err)
	}
	if _, err := broken.JPD(t.Context(), localID); !errors.Is(err, boom) {
		t.Errorf("identity failure on lookup: %v", err)
	}
	noSelf := service(nil)
	noSelf.Self = func(context.Context) (string, error) { return "", boom }
	if _, err := noSelf.JPDs(t.Context()); !errors.Is(err, boom) {
		t.Errorf("base URL failure: %v", err)
	}
}

// TestUnitJPDDefaults uses the pairing service's ten-minute window and the
// clock when the service is built without them, and no URL without Self.
func TestUnitJPDDefaults(t *testing.T) {
	recent := model.Peer{
		InstanceID: "jfrt@peer", ProtocolVersion: instance.ProtocolVersion,
		LastSeen: time.Now().Add(-5 * time.Minute), Status: model.PeerOnline,
	}
	svc := topology.Service{Store: store{peers: peers{all: []model.Peer{recent}}}}
	got, err := svc.JPDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].URL != "" || got[1].Status != api.JPDOnline {
		t.Fatalf("defaults: %+v", got)
	}
	svc.StaleAfter = func() time.Duration { return 0 }
	if got, _ := svc.JPD(t.Context(), "jfrt@peer"); got.Status != api.JPDOnline {
		t.Fatalf("a zero window keeps the default: %+v", got)
	}
}

// TestUnitLocalJPDTakesDistributionSite names and locates this instance by
// its distribution settings, as its distribution peers record it (#2111):
// the listing, the lookup by ID and the name filter agree, and an empty
// site name still names it by its id.
func TestUnitLocalJPDTakesDistributionSite(t *testing.T) {
	svc := service(synthetic())
	svc.Site = api.DistributionSite{EdgeRole: true, SiteName: "edge-pt", CityName: "Lisbon", CountryCode: "PT"}
	want := api.JPD{
		ID: localID, Name: "edge-pt", URL: "https://local.example", Local: true, Status: api.JPDOnline,
		Location: api.JPDLocation{CityName: "Lisbon", CountryCode: "PT"},
	}
	all, err := svc.JPDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(all, func(j api.JPD) bool { return j.Local }); i < 0 || all[i] != want {
		t.Errorf("listed JPDs %+v, want the local one %+v", all, want)
	}
	if !slices.IsSortedFunc(all, func(a, b api.JPD) int { return strings.Compare(a.Name, b.Name) }) {
		t.Errorf("JPDs not ordered by name with the site name: %+v", all)
	}
	if got, err := svc.JPD(t.Context(), localID); err != nil || got != want {
		t.Errorf("JPD(%s) = %+v, %v, want %+v", localID, got, err, want)
	}
	if got, err := svc.List(t.Context(), topology.Filter{Name: "edge-*"}); err != nil || !slices.Equal(got, []api.JPD{want}) {
		t.Errorf("List(edge-*) = %+v, %v", got, err)
	}

	svc.Site = api.DistributionSite{CityName: "Cardiff", CountryCode: "GB"}
	got, err := svc.JPD(t.Context(), localID)
	want.Name, want.Location = localID, api.JPDLocation{CityName: "Cardiff", CountryCode: "GB"}
	if err != nil || got != want {
		t.Errorf("default site name: %+v, %v, want %+v", got, err, want)
	}
}
