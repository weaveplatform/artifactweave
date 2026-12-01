package topology_test

import (
	"context"
	"errors"
	"maps"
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

// platform is the topology store: a map, with err failing every call.
type platform struct {
	port.PlatformStore
	all map[string]model.Topology
	err error
}

func (p *platform) PutTopology(_ context.Context, t model.Topology) error {
	if p.err != nil {
		return p.err
	}
	if p.all == nil {
		p.all = map[string]model.Topology{}
	}
	t.Sites = slices.Clone(t.Sites)
	p.all[t.Key] = t
	return nil
}

func (p *platform) Topology(_ context.Context, key string) (model.Topology, error) {
	if p.err != nil {
		return model.Topology{}, p.err
	}
	t, ok := p.all[key]
	if !ok {
		return model.Topology{}, kernel.ErrNotFound
	}
	return t, nil
}

func (p *platform) Topologies(context.Context) ([]model.Topology, error) {
	if p.err != nil {
		return nil, p.err
	}
	return slices.SortedFunc(maps.Values(p.all), func(a, b model.Topology) int {
		return strings.Compare(a.Key, b.Key)
	}), nil
}

func (p *platform) DeleteTopology(_ context.Context, key string) error {
	if p.err != nil {
		return p.err
	}
	delete(p.all, key)
	return nil
}

// grid is a topology service over a shared topology store whose peers can
// change between calls, as their liveness does.
type grid struct {
	platform *platform
	peers    []model.Peer
	linked   map[string][]string
	linkErr  error
	admin    bool
	at       time.Time
}

func newGrid() *grid {
	return &grid{platform: &platform{}, peers: sites(), admin: true, at: now}
}

func (g *grid) svc() topology.Service {
	s := service(g.peers)
	s.Store = store{peers: peers{all: g.peers}, platform: g.platform}
	s.Authorize = func(context.Context) error {
		if !g.admin {
			return kernel.ErrForbidden
		}
		return nil
	}
	s.Linked = func(_ context.Context, key string) ([]string, error) { return g.linked[key], g.linkErr }
	s.Now = func() time.Time { return g.at }
	return s
}

// set changes one peer's recorded status.
func (g *grid) set(id string, status model.PeerStatus) {
	for i := range g.peers {
		if g.peers[i].InstanceID == id {
			g.peers[i].Status = status
		}
	}
}

const (
	berlinID  = "jfrt@b000-berlin"
	cardiffID = "jfrt@c000-cardiff"
	dublinID  = "jfrt@d000-dublin"
)

// sites are three ONLINE peers, one of them unnamed.
func sites() []model.Peer {
	peer := func(id, name string) model.Peer {
		return model.Peer{
			InstanceID: id, DisplayName: name, BaseURL: "https://" + id[5:9] + ".example",
			ProtocolVersion: instance.ProtocolVersion, LastSeen: now.Add(-time.Minute), Status: model.PeerOnline,
		}
	}
	berlin := peer(berlinID, "Berlin")
	berlin.CityName, berlin.CountryCode = "Berlin", "DE"
	return []model.Peer{berlin, peer(cardiffID, "Cardiff"), peer(dublinID, "")}
}

// refusal asserts err is a topology refusal of kind, returning it.
func refusal(t *testing.T, err error, kind error) *topology.Error {
	t.Helper()
	var r *topology.Error
	if !errors.As(err, &r) || !errors.Is(err, kind) || r.Message == "" {
		t.Fatalf("error %v, want a %v refusal", err, kind)
	}
	return r
}

func statuses(t api.GridTopology) map[string]api.SiteStatus {
	out := map[string]api.SiteStatus{}
	for _, s := range t.Sites {
		out[s.Name] = s.Status
	}
	return out
}

// TestUnitTopologyKey derives keys as the 7.x reference describes.
func TestUnitTopologyKey(t *testing.T) {
	for name, want := range map[string]string{
		"EU Sites":                    "eu-sites",
		"eu_sites v2":                 "eu-sites-v2",
		"Prod.Grid!":                  "prodgrid",
		"42 Grid":                     "grid",
		"--a1":                        "a1",
		"a":                           "",
		"1 a":                         "",
		"123":                         "",
		"grid-":                       "grid",
		strings.Repeat("ab", 20):      strings.Repeat("ab", 16),
		"a" + strings.Repeat("-", 40): "",
	} {
		if got := topology.Key(name); got != want {
			t.Errorf("Key(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestUnitTopologyCreate stores a valid topology with its derived key and
// sites, answers with their status, and refuses a second topology.
func TestUnitTopologyCreate(t *testing.T) {
	g := newGrid()
	ctx := t.Context()
	got, err := g.svc().CreateTopology(ctx, topology.TopologyInput{
		Name: "EU Grid", Description: "Europe", Sites: []string{"Berlin", localID, dublinID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Key != "eu-grid" || got.Name != "EU Grid" || got.Description != "Europe" ||
		!got.Created.Equal(now) || !got.Modified.Equal(now) {
		t.Errorf("created %+v", got)
	}
	want := []api.GridSite{
		{
			Name: "Berlin", JPDID: berlinID, Status: api.SiteConnected,
			Location: api.JPDLocation{CityName: "Berlin", CountryCode: "DE"},
		},
		{Name: localID, JPDID: localID, Local: true, Status: api.SiteConnected},
		{Name: dublinID, JPDID: dublinID, Status: api.SiteConnected},
	}
	if !slices.Equal(got.Sites, want) {
		t.Errorf("sites %+v, want %+v", got.Sites, want)
	}
	if stored := g.platform.all["eu-grid"]; len(stored.Sites) != 3 || stored.Sites[0].PeerInstanceID != berlinID {
		t.Errorf("stored %+v", stored)
	}

	same := topology.TopologyInput{Name: "eu grid", Sites: []string{"Berlin", localID}}
	if r := refusal(t, func() error { _, err := g.svc().CreateTopology(ctx, same); return err }(), kernel.ErrConflict); !strings.Contains(r.Message, "already exists") {
		t.Errorf("same key: %q", r.Message)
	}
	other := topology.TopologyInput{Name: "US", Sites: []string{"Cardiff", localID}}
	if r := refusal(t, func() error { _, err := g.svc().CreateTopology(ctx, other); return err }(), kernel.ErrConflict); !strings.Contains(r.Message, "Only one topology") {
		t.Errorf("second topology: %q", r.Message)
	}
	if len(g.platform.all) != 1 {
		t.Errorf("a refused create stored %v", g.platform.all)
	}
}

// TestUnitTopologyCreateValidation refuses names and site lists the
// reference refuses, naming every failing site.
func TestUnitTopologyCreateValidation(t *testing.T) {
	g := newGrid()
	g.set(cardiffID, model.PeerUnauthorized)
	g.peers = append(g.peers, model.Peer{
		InstanceID: "jfrt@e000-twin", DisplayName: "Berlin", BaseURL: "https://e.example",
		ProtocolVersion: instance.ProtocolVersion, LastSeen: now, Status: model.PeerOnline,
	})
	ok := []string{dublinID, localID}
	for _, c := range []struct {
		name    string
		in      topology.TopologyInput
		message string
		details map[string]string
	}{
		{"no name", topology.TopologyInput{Sites: ok}, "name is required", nil},
		{"long name", topology.TopologyInput{Name: strings.Repeat("a", 257), Sites: ok}, "at most 256", nil},
		{"not ASCII", topology.TopologyInput{Name: "Zürich", Sites: ok}, "ASCII", nil},
		{"no letter", topology.TopologyInput{Name: "123", Sites: ok}, "letter", nil},
		{"short key", topology.TopologyInput{Name: "9 x", Sites: ok}, "key derived", nil},
		{"one site", topology.TopologyInput{Name: "g1", Sites: []string{localID}}, "at least 2", nil},
		{"bad sites", topology.TopologyInput{
			Name: "g1", Sites: []string{"Nowhere", "Berlin", "Cardiff", dublinID, dublinID},
		}, "validation failed", map[string]string{
			"Nowhere": "unknown", "Berlin": "duplicate", "Cardiff": "UNAUTHORIZED",
			dublinID: "duplicate", localID: "missing",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := g.svc().CreateTopology(t.Context(), c.in)
			r := refusal(t, err, kernel.ErrInvalid)
			if !strings.Contains(r.Message, c.message) {
				t.Errorf("message %q, want %q", r.Message, c.message)
			}
			got := map[string]string{}
			for _, d := range r.Details {
				got[d.TargetSite] = d.Status
				if d.SourceSite != localID || d.SourceSiteName != localID || d.Description == "" {
					t.Errorf("detail %+v", d)
				}
			}
			if c.details != nil && !maps.Equal(got, c.details) {
				t.Errorf("details %v, want %v", got, c.details)
			}
		})
	}
	g.peers[2].BaseURL = ""
	_, err := g.svc().CreateTopology(t.Context(), topology.TopologyInput{Name: "g1", Sites: ok})
	if r := refusal(t, err, kernel.ErrInvalid); len(r.Details) != 1 || r.Details[0].Status != "no_base_url" {
		t.Errorf("no base URL: %+v", r.Details)
	}
	if len(g.platform.all) != 0 {
		t.Errorf("a refused create stored %v", g.platform.all)
	}
}

// TestUnitTopologyLocalSiteTakesDistributionSite names the local site by
// its distribution site name and gives it the configured location (#2111),
// in the topology and in a refusal's source site name.
func TestUnitTopologyLocalSiteTakesDistributionSite(t *testing.T) {
	g := newGrid()
	svc := g.svc()
	svc.Site = api.DistributionSite{SiteName: "edge-pt", CityName: "Lisbon", CountryCode: "PT"}
	got, err := svc.CreateTopology(t.Context(), topology.TopologyInput{Name: "EU", Sites: []string{"edge-pt", dublinID}})
	if err != nil {
		t.Fatal(err)
	}
	local := api.GridSite{
		Name: "edge-pt", JPDID: localID, Local: true, Status: api.SiteConnected,
		Location: api.JPDLocation{CityName: "Lisbon", CountryCode: "PT"},
	}
	if !slices.Contains(got.Sites, local) {
		t.Errorf("sites %+v, want %+v among them", got.Sites, local)
	}
	_, err = svc.CreateTopology(t.Context(), topology.TopologyInput{Name: "US", Sites: []string{"Berlin", dublinID}})
	if r := refusal(t, err, kernel.ErrInvalid); len(r.Details) == 0 || r.Details[0].SourceSiteName != "edge-pt" {
		t.Errorf("refusal details %+v, want the source named edge-pt", r.Details)
	}
}

// TestUnitTopologySiteStatus derives each site's status from its JPD's as
// the peers change: Connected, Partially Connected, Disconnected for an
// offline, unauthorised or unpaired peer, and Connected again on recovery.
func TestUnitTopologySiteStatus(t *testing.T) {
	g := newGrid()
	ctx := t.Context()
	if _, err := g.svc().CreateTopology(ctx, topology.TopologyInput{
		Name: "grid", Sites: []string{localID, "Berlin", "Cardiff", dublinID},
	}); err != nil {
		t.Fatal(err)
	}
	g.set(berlinID, model.PeerPartial)
	g.set(cardiffID, model.PeerUnauthorized)
	g.peers[2].LastSeen = now.Add(-time.Hour)
	got, err := g.svc().GridTopology(ctx, "grid")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]api.SiteStatus{
		localID: api.SiteConnected, "Berlin": api.SitePartiallyConnected,
		"Cardiff": api.SiteDisconnected, dublinID: api.SiteDisconnected,
	}
	if !maps.Equal(statuses(got), want) {
		t.Errorf("statuses %v, want %v", statuses(got), want)
	}
	for _, s := range got.Sites {
		if (s.Status == api.SiteConnected) != (s.StatusDescription == "") {
			t.Errorf("%s: %s with %q", s.Name, s.Status, s.StatusDescription)
		}
	}

	g.set(berlinID, model.PeerOnline)
	g.set(cardiffID, model.PeerOnline)
	g.peers[2].LastSeen = now
	g.peers = g.peers[:2] // Dublin is unpaired.
	all, err := g.svc().GridTopologies(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("topologies %v, %v", all, err)
	}
	want = map[string]api.SiteStatus{
		localID: api.SiteConnected, "Berlin": api.SiteConnected,
		"Cardiff": api.SiteConnected, dublinID: api.SiteDisconnected,
	}
	if !maps.Equal(statuses(all[0]), want) {
		t.Errorf("after recovery %v, want %v", statuses(all[0]), want)
	}
	if d := all[0].Sites[slices.IndexFunc(all[0].Sites, func(s api.GridSite) bool { return s.Name == dublinID })]; !strings.Contains(d.StatusDescription, "no longer paired") {
		t.Errorf("unpaired site %+v", d)
	}

	list, err := g.svc().ListTopologies(ctx)
	if err != nil || len(list.Topologies) != 1 || list.Eligible != 3 {
		t.Errorf("list %+v, %v", list, err)
	}
	if _, err := g.svc().GetTopology(ctx, "grid"); err != nil {
		t.Errorf("get: %v", err)
	}
	refusal(t, func() error { _, err := g.svc().GetTopology(ctx, "nope"); return err }(), kernel.ErrNotFound)
}

// TestUnitTopologyUpdate renames without changing the key, replaces the
// site list, refuses to remove a disconnected site unless forced, keeps a
// forced one as Pending Removal and completes the removal on a later
// update once the site is reachable.
func TestUnitTopologyUpdate(t *testing.T) {
	g := newGrid()
	ctx := t.Context()
	if _, err := g.svc().CreateTopology(ctx, topology.TopologyInput{
		Name: "grid", Sites: []string{localID, "Berlin", "Cardiff"},
	}); err != nil {
		t.Fatal(err)
	}
	g.at = now.Add(time.Minute)
	name, description := "Renamed", "new"
	got, err := g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Name: &name, Description: &description}, false)
	if err != nil || got.Key != "grid" || got.Name != name || got.Description != description ||
		!got.Modified.Equal(g.at) || !got.Created.Equal(now) || len(got.Sites) != 3 {
		t.Fatalf("rename %+v, %v", got, err)
	}

	// Removing a reachable site removes it; adding one adds it.
	list := []string{localID, "Berlin", dublinID}
	got, err = g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &list}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]api.SiteStatus{localID: api.SiteConnected, "Berlin": api.SiteConnected, dublinID: api.SiteConnected}
	if !maps.Equal(statuses(got), want) {
		t.Errorf("replaced %v, want %v", statuses(got), want)
	}

	// Berlin goes offline: removing it is refused, then forced.
	g.set(berlinID, model.PeerOffline)
	g.peers[0].LastSeen = now.Add(-time.Hour)
	list = []string{localID, dublinID}
	_, err = g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &list}, false)
	if r := refusal(t, err, kernel.ErrInvalid); len(r.Details) != 1 || r.Details[0].TargetSite != "Berlin" ||
		r.Details[0].Status != "Disconnected" {
		t.Errorf("refused removal %+v", r.Details)
	}
	got, err = g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &list}, true)
	if err != nil {
		t.Fatal(err)
	}
	want = map[string]api.SiteStatus{localID: api.SiteConnected, "Berlin": api.SitePendingRemoval, dublinID: api.SiteConnected}
	if !maps.Equal(statuses(got), want) {
		t.Errorf("forced %v, want %v", statuses(got), want)
	}
	// A pending removal survives a forced or plain update while Berlin is
	// still disconnected.
	if got, err = g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &list}, false); err != nil || !maps.Equal(statuses(got), want) {
		t.Errorf("retried while down %v, %v", statuses(got), err)
	}
	if got, err = g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{}, false); err != nil || !maps.Equal(statuses(got), want) {
		t.Errorf("metadata update while down %v, %v", statuses(got), err)
	}
	stored, _ := g.svc().GridTopology(ctx, "grid")
	if !maps.Equal(statuses(stored), want) {
		t.Errorf("read %v", statuses(stored))
	}

	// Berlin recovers: the next update, even of the name only, removes it.
	g.set(berlinID, model.PeerOnline)
	g.peers[0].LastSeen = now
	got, err = g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Name: &name}, false)
	delete(want, "Berlin")
	if err != nil || !maps.Equal(statuses(got), want) {
		t.Errorf("after recovery %v, %v", statuses(got), err)
	}

	// Listing a pending site again keeps it as an ordinary site.
	g.set(berlinID, model.PeerOffline)
	g.peers[0].LastSeen = now.Add(-time.Hour)
	if _, err := g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &[]string{localID, dublinID, "Berlin"}}, false); err == nil {
		t.Error("an offline site was added")
	}
	g.set(berlinID, model.PeerOnline)
	g.peers[0].LastSeen = now
	again := []string{localID, dublinID, "Berlin"}
	if got, err = g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &again}, false); err != nil ||
		statuses(got)["Berlin"] != api.SiteConnected {
		t.Errorf("re-added %v, %v", statuses(got), err)
	}

	bad := ""
	refusal(t, func() error {
		_, err := g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Name: &bad}, false)
		return err
	}(), kernel.ErrInvalid)
	refusal(t, func() error {
		_, err := g.svc().UpdateTopology(ctx, "nope", topology.TopologyPatch{}, false)
		return err
	}(), kernel.ErrNotFound)
	one := []string{localID}
	refusal(t, func() error {
		_, err := g.svc().UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &one}, false)
		return err
	}(), kernel.ErrInvalid)
}

// TestUnitTopologyUpdateFollows runs Follow once the update is stored, so
// linked repositories read the new sites, and answers its refusal.
func TestUnitTopologyUpdateFollows(t *testing.T) {
	g := newGrid()
	ctx := t.Context()
	if _, err := g.svc().CreateTopology(ctx, topology.TopologyInput{Name: "grid", Sites: []string{localID, "Berlin"}}); err != nil {
		t.Fatal(err)
	}
	var seen []int
	s := g.svc()
	s.Follow = func(ctx context.Context, key string) error {
		stored, err := g.platform.Topology(ctx, key)
		if err != nil {
			return err
		}
		seen = append(seen, len(stored.Sites))
		return nil
	}
	list := []string{localID, "Berlin", "Cardiff"}
	if _, err := s.UpdateTopology(ctx, "grid", topology.TopologyPatch{Sites: &list}, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []int{3}) {
		t.Fatalf("followed %v", seen)
	}
	refused := &topology.Error{Kind: kernel.ErrInvalid, Message: "repository cannot follow"}
	s.Follow = func(context.Context, string) error { return refused }
	if _, err := s.UpdateTopology(ctx, "grid", topology.TopologyPatch{}, false); !errors.Is(err, refused) {
		t.Fatalf("refusal: %v", err)
	}
}

// TestUnitTopologyPendingRemovalOfUnpairedSite completes a pending removal
// whose peer was unpaired since: nothing is left to remove it from.
func TestUnitTopologyPendingRemovalOfUnpairedSite(t *testing.T) {
	g := newGrid()
	g.platform.all = map[string]model.Topology{"grid": {Key: "grid", Name: "grid", Sites: []model.TopologySite{
		{SiteName: localID, PeerInstanceID: localID},
		{SiteName: "Gone", PeerInstanceID: "jfrt@gone", PendingRemoval: true},
	}}}
	got, err := g.svc().UpdateTopology(t.Context(), "grid", topology.TopologyPatch{}, false)
	if err != nil || len(got.Sites) != 1 || got.Sites[0].JPDID != localID {
		t.Errorf("update %+v, %v", got, err)
	}
}

// TestUnitTopologyDelete removes a topology no repository links, and keeps
// a linked one with a 409 naming the repositories.
func TestUnitTopologyDelete(t *testing.T) {
	g := newGrid()
	ctx := t.Context()
	if _, err := g.svc().CreateTopology(ctx, topology.TopologyInput{Name: "grid", Sites: []string{localID, "Berlin"}}); err != nil {
		t.Fatal(err)
	}
	g.linked = map[string][]string{"grid": {"fed-a", "fed-b"}}
	if r := refusal(t, g.svc().DeleteTopology(ctx, "grid"), kernel.ErrConflict); !strings.Contains(r.Message, "fed-a, fed-b") {
		t.Errorf("linked: %q", r.Message)
	}
	g.linked, g.linkErr = nil, errors.New("repositories unavailable")
	if err := g.svc().DeleteTopology(ctx, "grid"); !errors.Is(err, g.linkErr) {
		t.Errorf("link read failure: %v", err)
	}
	g.linkErr = nil
	if err := g.svc().DeleteTopology(ctx, "grid"); err != nil {
		t.Fatal(err)
	}
	if len(g.platform.all) != 0 {
		t.Errorf("left %v", g.platform.all)
	}
	refusal(t, g.svc().DeleteTopology(ctx, "grid"), kernel.ErrNotFound)

	// Without a link reader no repository links a topology.
	if _, err := g.svc().CreateTopology(ctx, topology.TopologyInput{Name: "grid", Sites: []string{localID, "Berlin"}}); err != nil {
		t.Fatal(err)
	}
	s := g.svc()
	s.Linked = nil
	if err := s.DeleteTopology(ctx, "grid"); err != nil {
		t.Error(err)
	}
}

// TestUnitTopologyRefusalsAndFailures checks the caller before anything
// else and passes store failures on.
func TestUnitTopologyRefusalsAndFailures(t *testing.T) {
	g := newGrid()
	g.admin = false
	ctx := t.Context()
	in := topology.TopologyInput{Name: "grid", Sites: []string{localID, "Berlin"}}
	calls := map[string]func(topology.Service) error{
		"list":   func(s topology.Service) error { _, err := s.ListTopologies(ctx); return err },
		"get":    func(s topology.Service) error { _, err := s.GetTopology(ctx, "grid"); return err },
		"create": func(s topology.Service) error { _, err := s.CreateTopology(ctx, in); return err },
		"update": func(s topology.Service) error {
			_, err := s.UpdateTopology(ctx, "grid", topology.TopologyPatch{}, false)
			return err
		},
		"delete": func(s topology.Service) error { return s.DeleteTopology(ctx, "grid") },
	}
	for name, call := range calls {
		if err := call(g.svc()); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("%s as a user: %v", name, err)
		}
		s := g.svc()
		s.Authorize = nil
		if err := call(s); !errors.Is(err, kernel.ErrStore) {
			t.Errorf("%s without authority: %v", name, err)
		}
	}

	g.admin = true
	if _, err := g.svc().CreateTopology(ctx, in); err != nil {
		t.Fatal(err)
	}
	g.platform.err = errors.New("database is down")
	for name, call := range calls {
		if err := call(g.svc()); !errors.Is(err, g.platform.err) {
			t.Errorf("%s with the store down: %v", name, err)
		}
	}
	g.platform.err = nil
	broken := g.svc()
	broken.Store = store{peers: peers{err: errors.New("peers are down")}, platform: g.platform}
	for name, call := range calls {
		if name == "delete" {
			continue // reads no JPDs
		}
		if err := call(broken); err == nil || !strings.Contains(err.Error(), "peers are down") {
			t.Errorf("%s with the peers down: %v", name, err)
		}
	}
	if _, err := broken.GridTopologies(ctx); err == nil {
		t.Error("topologies without JPDs")
	}
	if _, err := broken.GridTopology(ctx, "grid"); err == nil {
		t.Error("topology without JPDs")
	}
}
