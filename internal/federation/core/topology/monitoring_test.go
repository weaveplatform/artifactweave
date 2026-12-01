package topology_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// targetsPlatform adds the registered Access Federation targets to the
// topology store.
type targetsPlatform struct {
	*platform
	targets []model.AccessFederationTarget
	err     error
}

func (p targetsPlatform) AccessTargets(context.Context) ([]model.AccessFederationTarget, error) {
	return p.targets, p.err
}

// cursors is the outbox: the access stream cursors by peer.
type cursors struct {
	outbox.OutboxStore
	by  map[string]outbox.PeerCursor
	err error
}

func (c cursors) Cursor(_ context.Context, peer, stream string) (outbox.PeerCursor, error) {
	if c.err != nil {
		return outbox.PeerCursor{}, c.err
	}
	cur, ok := c.by[peer]
	if !ok || stream != model.AccessStream {
		return outbox.PeerCursor{}, kernel.ErrNotFound
	}
	return cur, nil
}

type monitorStore struct {
	store
	targets targetsPlatform
	cursors cursors
}

func (s monitorStore) Platform() port.PlatformStore { return s.targets }
func (s monitorStore) Outbox() outbox.OutboxStore   { return s.cursors }

// tracked is the access stream's report, with err failing it.
type tracked struct {
	all []accessfed.Tracked
	err error
}

func (t tracked) Tracked(_ context.Context, self string) ([]accessfed.Tracked, error) {
	if self != localID {
		return nil, errors.New("tracked for another source")
	}
	return t.all, t.err
}

// monitorWorld is a topology of this instance, Berlin, Cardiff and Dublin.
// Berlin receives every type; Cardiff users and the groups named dev*, and
// its last delivery failed; Dublin is no Access Federation target.
type monitorWorld struct {
	g       *grid
	store   monitorStore
	access  tracked
	changed time.Time
}

func newMonitorWorld(t *testing.T) *monitorWorld {
	t.Helper()
	g := newGrid()
	if _, err := g.svc().CreateTopology(t.Context(), topology.TopologyInput{
		Name: "Sites", Sites: []string{localID, berlinID, cardiffID, dublinID},
	}); err != nil {
		t.Fatal(err)
	}
	w := &monitorWorld{g: g, changed: now.Add(-time.Hour)}
	w.store = monitorStore{
		store: store{peers: peers{all: g.peers}, platform: g.platform},
		targets: targetsPlatform{platform: g.platform, targets: []model.AccessFederationTarget{
			{Name: "berlin", PeerInstanceID: berlinID, Active: true, Entities: model.FederatedEntities()},
			{
				Name: "cardiff", PeerInstanceID: cardiffID, Active: true,
				Entities:     []model.FederatedEntity{model.EntityUsers, model.EntityGroups},
				GroupFilters: model.PatternFilter{Include: []string{"dev*"}},
			},
		}},
		cursors: cursors{by: map[string]outbox.PeerCursor{
			berlinID:  {PeerInstanceID: berlinID, Stream: model.AccessStream, AckedSeq: 5, SentSeq: 8, LastSent: now.Add(-time.Minute)},
			cardiffID: {PeerInstanceID: cardiffID, Stream: model.AccessStream, AckedSeq: 3, SentSeq: 9, LastError: "connection refused"},
		}},
	}
	at := func(seq int64) time.Time { return w.changed.Add(time.Duration(seq) * time.Minute) }
	change := func(e accessapi.IdentityEntity, key string, seq int64) accessfed.Tracked {
		tr := accessfed.Tracked{Entity: e, Key: key, Seq: seq}
		if seq > 0 {
			tr.Modified = at(seq)
		}
		return tr
	}
	w.access = tracked{all: []accessfed.Tracked{
		change(accessapi.IdentityEnvironments, accessapi.EnvironmentKey("DEV"), 0),
		change(accessapi.IdentityEnvironments, accessapi.GlobalRoleKey("deployer"), 6),
		change(accessapi.IdentityGroups, "dev-team", 0),
		change(accessapi.IdentityGroups, "ops-team", 2),
		change(accessapi.IdentityUsers, "ana", 4),
		change(accessapi.IdentityUsers, "bob", 7),
		change(accessapi.IdentityUsers, "cy", 9),
		change(accessapi.IdentityProjects, "fedp", 1),
		{Entity: accessapi.IdentityEnvironments, Key: "unprefixed"},
	}}
	return w
}

func (w *monitorWorld) monitor() topology.Monitor {
	return topology.Monitor{Grid: w.g.svc(), Store: w.store, Access: w.access}
}

// byTarget is an entity's status at each target, by site name.
func byTarget(e topology.MonitoredEntity) map[string]topology.SyncStatus {
	out := map[string]topology.SyncStatus{}
	for _, t := range e.Targets {
		out[t.TargetName] = t.Status
	}
	return out
}

func list(t *testing.T, m topology.Monitor, q topology.EntityQuery) topology.EntityPage {
	t.Helper()
	page, err := m.Entities(t.Context(), "sites", q)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// TestUnitGridMonitoringStatusFromCursors drives each status from
// synthetic cursors (decision 0025): success at or below the acknowledged
// sequence, failure past it while the cursor holds an error, in_progress
// at or below the sequence sent, pending past it; an entity whose change
// was pruned is delivered once the target has a cursor. A target that
// does not select an entity, and a site that is no target, are left out.
func TestUnitGridMonitoringStatusFromCursors(t *testing.T) {
	w := newMonitorWorld(t)
	m := w.monitor()
	const (
		ok   = topology.StatusSuccess
		fail = topology.StatusFailure
		busy = topology.StatusInProgress
		wait = topology.StatusPending
	)
	users := list(t, m, topology.EntityQuery{Type: topology.TypeUsers})
	got := map[string]map[string]topology.SyncStatus{}
	var order []string
	for _, e := range users.Entities {
		got[e.ID] = byTarget(e)
		order = append(order, e.ID)
	}
	want := map[string]map[string]topology.SyncStatus{
		"ana": {berlinID: ok, cardiffID: fail},
		"bob": {berlinID: busy, cardiffID: fail},
		"cy":  {berlinID: wait, cardiffID: fail},
	}
	if !maps.EqualFunc(got, want, maps.Equal) {
		t.Fatalf("users: %v, want %v", got, want)
	}
	if !slices.Equal(order, []string{"cy", "bob", "ana"}) || users.Total != 3 || users.Next != "" {
		t.Errorf("users newest first: %v, total %d, next %q", order, users.Total, users.Next)
	}
	ana := users.Entities[2]
	for _, target := range ana.Targets {
		switch target.Target {
		case berlinID:
			if target.Description != "" || !target.Modified.Equal(now.Add(-time.Minute)) {
				t.Errorf("berlin's success: %+v", target)
			}
		case cardiffID:
			if target.Description != "connection refused" || target.Source != localID {
				t.Errorf("cardiff's failure: %+v", target)
			}
		}
	}

	groups := list(t, m, topology.EntityQuery{Type: topology.TypeGroups})
	if len(groups.Entities) != 2 ||
		!maps.Equal(byTarget(groups.Entities[0]), map[string]topology.SyncStatus{berlinID: ok}) ||
		!maps.Equal(byTarget(groups.Entities[1]), map[string]topology.SyncStatus{berlinID: ok, cardiffID: ok}) {
		t.Errorf("groups: %+v", groups.Entities)
	}
	roles := list(t, m, topology.EntityQuery{Type: topology.TypeRoles})
	if len(roles.Entities) != 1 || roles.Entities[0].ID != "deployer" ||
		!maps.Equal(byTarget(roles.Entities[0]), map[string]topology.SyncStatus{berlinID: busy}) {
		t.Errorf("roles: %+v", roles.Entities)
	}
	envs := list(t, m, topology.EntityQuery{Type: topology.TypeEnvironments})
	if ids := entityIDs(envs); !slices.Equal(ids, []string{"DEV", "unprefixed"}) {
		t.Errorf("environments: %v", ids)
	}
	if got := list(t, m, topology.EntityQuery{Type: topology.TypeProjectUsers}); got.Total != 0 {
		t.Errorf("projectUsers travel inside projects: %+v", got)
	}

	// Before a target's first delivery it has no cursor: even an entity
	// whose changes were pruned is pending there.
	delete(w.store.cursors.by, berlinID)
	m = w.monitor()
	dev, err := m.Entity(t.Context(), "sites", topology.TypeGroups, "dev-team")
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(byTarget(dev), map[string]topology.SyncStatus{berlinID: wait, cardiffID: ok}) {
		t.Errorf("dev-team without berlin's cursor: %v", byTarget(dev))
	}
	if dev.Status() != busy {
		t.Errorf("a pending target counts as in_progress: %s", dev.Status())
	}
}

func entityIDs(p topology.EntityPage) []string {
	out := make([]string, 0, len(p.Entities))
	for _, e := range p.Entities {
		out = append(out, e.ID)
	}
	return out
}

// TestUnitGridMonitoringSummaryMatchesList counts each type's entities by
// their status across targets, failure first, and each count is the total
// the list answers for that status; the project-scoped types appear only
// with show_system_entities.
func TestUnitGridMonitoringSummaryMatchesList(t *testing.T) {
	m := newMonitorWorld(t).monitor()
	s, err := m.Summary(t.Context(), "sites", topology.Window{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !s.At.Equal(now) {
		t.Errorf("timestamp %v", s.At)
	}
	var types []string
	for _, c := range s.Types {
		types = append(types, c.Type)
		for status, count := range map[string]int64{"failure": c.Failure, "in_progress": c.InProgress, "success": c.Success} {
			page := list(t, m, topology.EntityQuery{Type: c.Type, Status: status})
			if int64(page.Total) != count {
				t.Errorf("%s %s: summary %d, list %d", c.Type, status, count, page.Total)
			}
		}
		if all := list(t, m, topology.EntityQuery{Type: c.Type, Status: "ALL"}); int64(all.Total) != c.Failure+c.InProgress+c.Success {
			t.Errorf("%s: %d listed, %+v counted", c.Type, all.Total, c)
		}
	}
	if !slices.Equal(types, []string{"users", "groups", "permissions", "tokens", "projects", "environments", "roles"}) {
		t.Errorf("types %v", types)
	}
	if got := (topology.TypeCounts{Type: "users", Failure: 3}); s.Types[0] != got {
		t.Errorf("users %+v, want %+v", s.Types[0], got)
	}
	if got := (topology.TypeCounts{Type: "projects", InProgress: 0, Success: 1}); s.Types[4] != got {
		t.Errorf("projects %+v, want %+v", s.Types[4], got)
	}
	system, err := m.Summary(t.Context(), "sites", topology.Window{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(system.Types); n != 10 || system.Types[9].Type != topology.TypeProjectResources {
		t.Errorf("with system entities: %+v", system.Types)
	}
	after := now.Add(-time.Hour).Add(5 * time.Minute)
	windowed, err := m.Summary(t.Context(), "sites", topology.Window{After: &after}, false)
	if err != nil {
		t.Fatal(err)
	}
	if windowed.Types[0].Failure != 2 || windowed.Types[2].Success+windowed.Types[1].Success != 0 {
		t.Errorf("changed after seq 5: %+v", windowed.Types)
	}
}

// TestUnitGridMonitoringListFilters applies the list's filters and pages.
func TestUnitGridMonitoringListFilters(t *testing.T) {
	m := newMonitorWorld(t).monitor()
	users := topology.EntityQuery{Type: topology.TypeUsers}

	q := users
	q.PageSize = 2
	first := list(t, m, q)
	if ids := entityIDs(first); !slices.Equal(ids, []string{"cy", "bob"}) || first.Next == "" || first.Total != 3 {
		t.Fatalf("first page %v next %q total %d", ids, first.Next, first.Total)
	}
	q.PageToken = first.Next
	second := list(t, m, q)
	if ids := entityIDs(second); !slices.Equal(ids, []string{"ana"}) || second.Next != "" {
		t.Errorf("second page %v next %q", ids, second.Next)
	}
	q.PageSize = 500
	q.PageToken = ""
	if got := list(t, m, q); len(got.Entities) != 3 {
		t.Errorf("a page size past 100 is capped, not refused: %d", len(got.Entities))
	}

	q = users
	q.Search = "b"
	if ids := entityIDs(list(t, m, q)); !slices.Equal(ids, []string{"bob"}) {
		t.Errorf("search b: %v", ids)
	}
	q = users
	q.Targets = []string{berlinID}
	q.Status = "SUCCESS"
	page := list(t, m, q)
	if ids := entityIDs(page); !slices.Equal(ids, []string{"ana"}) || len(page.Entities[0].Targets) != 1 {
		t.Errorf("berlin's successes: %v", page.Entities)
	}
	q.Targets = []string{dublinID}
	q.Status = ""
	if got := list(t, m, q); got.Total != 0 {
		t.Errorf("dublin receives nothing: %v", entityIDs(got))
	}
	q = users
	q.Sources = []string{berlinID}
	if got := list(t, m, q); got.Total != 0 {
		t.Errorf("berlin's deliveries are recorded on berlin: %v", entityIDs(got))
	}
	q.Sources = []string{berlinID, localID}
	if got := list(t, m, q); got.Total != 3 {
		t.Errorf("this instance among the sources: %d", got.Total)
	}
	from, to := now.Add(-time.Hour).Add(5*time.Minute), now
	q = users
	q.Window = topology.Window{After: &from, Before: &to}
	if ids := entityIDs(list(t, m, q)); !slices.Equal(ids, []string{"cy", "bob"}) {
		t.Errorf("changed in the window: %v", ids)
	}
	q.Type = topology.TypeGroups
	if ids := entityIDs(list(t, m, q)); len(ids) != 0 {
		t.Errorf("a pruned change has no time in any window: %v", ids)
	}
}

// TestUnitGridMonitoringRefusals: an administrator only, then the
// topology, then each invalid parameter, and the store's failures.
func TestUnitGridMonitoringRefusals(t *testing.T) {
	w := newMonitorWorld(t)
	m := w.monitor()
	ctx := t.Context()
	bad := func(name string, q topology.EntityQuery) {
		t.Helper()
		_, err := m.Entities(ctx, "sites", q)
		refusal(t, err, kernel.ErrInvalid)
	}
	early, late := now.Add(-time.Hour), now
	bad("unsupported type", topology.EntityQuery{Type: "repositories"})
	bad("status", topology.EntityQuery{Type: "users", Status: "pending"})
	bad("half window", topology.EntityQuery{Type: "users", Window: topology.Window{After: &early}})
	bad("inverted window", topology.EntityQuery{Type: "users", Window: topology.Window{After: &late, Before: &early}})
	bad("outside source", topology.EntityQuery{Type: "users", Sources: []string{"jfrt@nowhere"}})
	bad("page size", topology.EntityQuery{Type: "users", PageSize: -1})
	for _, token := range []string{"!!", "eA", "eDE", "by0x"} {
		bad("token "+token, topology.EntityQuery{Type: "users", PageToken: token})
	}
	if _, err := m.Summary(ctx, "sites", topology.Window{After: &late, Before: &early}, false); err == nil {
		t.Error("summary with an inverted window")
	}
	_, err := m.Entity(ctx, "sites", "builds", "x")
	refusal(t, err, kernel.ErrInvalid)
	_, err = m.Entity(ctx, "sites", topology.TypeUsers, "nobody")
	refusal(t, err, kernel.ErrNotFound)
	_, err = m.Entity(ctx, "missing", topology.TypeUsers, "ana")
	refusal(t, err, kernel.ErrNotFound)
	_, err = m.Summary(ctx, "missing", topology.Window{}, false)
	refusal(t, err, kernel.ErrNotFound)

	w.g.admin = false
	if _, err := w.monitor().Entities(ctx, "missing", topology.EntityQuery{Type: "nope"}); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("not an administrator: %v", err)
	}
	w.g.admin = true

	boom := errors.New("boom")
	if _, err := (topology.Monitor{Grid: w.g.svc()}).Summary(ctx, "sites", topology.Window{}, false); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("unwired: %v", err)
	}
	broken := w.monitor()
	broken.Access = tracked{err: boom}
	if _, err := broken.Summary(ctx, "sites", topology.Window{}, false); !errors.Is(err, boom) {
		t.Errorf("tracked failure: %v", err)
	}
	store := w.store
	store.targets.err = boom
	if _, err := (topology.Monitor{Grid: w.g.svc(), Store: store, Access: w.access}).Summary(ctx, "sites", topology.Window{}, false); !errors.Is(err, boom) {
		t.Errorf("targets failure: %v", err)
	}
	store = w.store
	store.cursors.err = boom
	if _, err := (topology.Monitor{Grid: w.g.svc(), Store: store, Access: w.access}).Summary(ctx, "sites", topology.Window{}, false); !errors.Is(err, boom) {
		t.Errorf("cursor failure: %v", err)
	}
}

// TestUnitGridMonitoringWithoutLocalSite reports nothing for a topology
// that does not hold this instance: no source here.
func TestUnitGridMonitoringWithoutLocalSite(t *testing.T) {
	w := newMonitorWorld(t)
	stored := w.g.platform.all["sites"]
	stored.Sites = slices.DeleteFunc(stored.Sites, func(s model.TopologySite) bool { return s.PeerInstanceID == localID })
	w.g.platform.all["sites"] = stored
	if got := list(t, w.monitor(), topology.EntityQuery{Type: topology.TypeUsers}); got.Total != 0 {
		t.Errorf("listed %v", entityIDs(got))
	}
}
