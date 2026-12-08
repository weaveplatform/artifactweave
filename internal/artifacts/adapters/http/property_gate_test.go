package artifactshttp

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// propertyGate wants the property actions of wants, refuses the paths of
// refuse, and records each call as "ACTION path key".
type propertyGate struct {
	wants  map[string]bool
	refuse string
	calls  []string
}

func (g *propertyGate) Wants(action, _, _ string) bool { return g.wants[action] }

func (g *propertyGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	key := ""
	switch p := req.Payload.(type) {
	case artapi.PropertyCreatePayload:
		key = p.Name
	case artapi.PropertyPayload:
		key = p.Name
	}
	g.calls = append(g.calls, req.Action+" "+req.Path+" "+key)
	if g.refuse != "" && req.Path == g.refuse {
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "keep", Worker: "w"}, nil
	}
	return artapi.GateDecision{}, nil
}

// propertyWorld holds libs with d/a.txt (holding "old"), d/sub/b.txt and
// c.txt.
func propertyWorld(t *testing.T) (*inmem.Store, repo.Config) {
	t.Helper()
	ctx := t.Context()
	db := inmem.New()
	c := *repo.Defaults(&repo.Config{Key: "libs", Class: repo.Local})
	if err := db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, it := range []model.Item{
		{RepoKey: "libs", Path: ".", Name: "d", Folder: true},
		{RepoKey: "libs", Path: "d", Name: "a.txt"},
		{RepoKey: "libs", Path: "d", Name: "sub", Folder: true},
		{RepoKey: "libs", Path: "d/sub", Name: "b.txt"},
		{RepoKey: "libs", Path: ".", Name: "c.txt"},
	} {
		stored, err := db.Items().Put(ctx, it)
		if err != nil {
			t.Fatal(err)
		}
		if stored.FullPath() == "d/a.txt" {
			if err := db.Items().SetProperties(ctx, stored.ID, model.Properties{"old": {"1"}}, stored.Updated); err != nil {
				t.Fatal(err)
			}
		}
	}
	return db, c
}

// A recursive edit of a folder asks about the folder and every item below
// it, each key set and each key held that it removes; a non-recursive one
// asks about the folder alone; a refusal anywhere is returned; a missing
// target asks nothing; no wanted action asks and reads nothing.
func TestUnitGateEditListsAndAsks(t *testing.T) {
	db, c := propertyWorld(t)
	g := &propertyGate{wants: map[string]bool{
		artapi.ActionBeforePropertyCreate: true, artapi.ActionBeforePropertyDelete: true,
	}}
	items := &item.Service{Store: db, Gate: g}
	v := storageView{st: db, repo: c, path: "d"}
	edit := propertyEdit{set: model.Properties{"k": {"v"}}, remove: []string{"old"}}
	if err := gateEdit(t.Context(), items, v, false, true, edit); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"BEFORE_PROPERTY_CREATE d k", "BEFORE_PROPERTY_CREATE d/a.txt k",
		"BEFORE_PROPERTY_CREATE d/sub k", "BEFORE_PROPERTY_CREATE d/sub/b.txt k",
		"BEFORE_PROPERTY_DELETE d/a.txt old",
	}
	got := slices.Clone(g.calls)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("recursive: %v, want %v", got, want)
	}
	g.calls = nil
	if err := gateEdit(t.Context(), items, v, false, false, edit); err != nil ||
		!slices.Equal(g.calls, []string{"BEFORE_PROPERTY_CREATE d k"}) {
		t.Fatalf("non-recursive: %v %v", err, g.calls)
	}
	g.calls, g.refuse = nil, "d/sub/b.txt"
	if err := gateEdit(t.Context(), items, v, false, true, edit); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a refused item: %v", err)
	}
	g.calls, g.refuse = nil, ""
	if err := gateEdit(t.Context(), items, storageView{st: db, repo: c, path: "gone"}, false, true, edit); err != nil ||
		len(g.calls) != 0 {
		t.Fatalf("a missing target: %v %v", err, g.calls)
	}
	// The root of a repository without a record is asked about when keys
	// are set, then everything below it.
	if err := gateEdit(t.Context(), items, storageView{st: db, repo: c}, false, true,
		propertyEdit{set: model.Properties{"r": {"1"}}}); err != nil || len(g.calls) != 6 || g.calls[0] != "BEFORE_PROPERTY_CREATE  r" {
		t.Fatalf("the root: %v %v", err, g.calls)
	}
	g.calls, g.wants = nil, map[string]bool{artapi.ActionBeforePropertyDelete: true}
	if err := gateEdit(t.Context(), items, v, false, true, propertyEdit{set: model.Properties{"k": {"v"}}}); err != nil ||
		len(g.calls) != 0 {
		t.Fatalf("an unwanted create: %v %v", err, g.calls)
	}
}

// properties.update asks BEFORE_PROPERTY_CREATE once per key each row
// changes, and nothing for a row that changes no key.
func TestUnitAQLUpdatesAskTheGateFirst(t *testing.T) {
	db, c := propertyWorld(t)
	g := &propertyGate{wants: map[string]bool{artapi.ActionBeforePropertyCreate: true}}
	items := &item.Service{Store: db, Gate: g}
	configs := map[string]repo.Config{"libs": c}
	hits := []aql.Hit{
		{Item: model.Item{RepoKey: "libs", Path: "d", Name: "a.txt"}, Properties: model.Properties{"old": {"2"}}},
		{Item: model.Item{RepoKey: "libs", Path: ".", Name: "c.txt"}, Properties: model.Properties{}},
	}
	if err := gateAQLUpdates(t.Context(), items, configs, hits); err != nil ||
		!slices.Equal(g.calls, []string{"BEFORE_PROPERTY_CREATE d/a.txt old"}) {
		t.Fatalf("%v %v", err, g.calls)
	}
	g.refuse = "d/a.txt"
	if err := gateAQLUpdates(t.Context(), items, configs, hits); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a refused row: %v", err)
	}
}
