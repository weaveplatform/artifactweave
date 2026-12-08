package artifactshttp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// aqlGate refuses BEFORE_DELETE of refuse and records every path asked.
type aqlGate struct {
	refuse string
	asked  []string
}

func (g *aqlGate) Wants(action, _, _ string) bool { return action == artapi.ActionBeforeDelete }

func (g *aqlGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.asked = append(g.asked, req.Path)
	if req.Path == g.refuse {
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "keep", Worker: "w"}, nil
	}
	return artapi.GateDecision{}, nil
}

// items.delete asks BEFORE_DELETE of every row before it deletes any, and
// of a row below a folder row only once; a refusal refuses the action, and
// the deletes that follow are not asked again.
func TestUnitAQLDeletesAskTheGateFirst(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	c := *repo.Defaults(&repo.Config{Key: "libs", Class: repo.Local})
	if err := db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	var rows []aql.Hit
	for _, it := range []model.Item{
		{RepoKey: "libs", Path: ".", Name: "d", Folder: true},
		{RepoKey: "libs", Path: "d", Name: "a.txt"},
		{RepoKey: "libs", Path: ".", Name: "b.txt"},
	} {
		if _, err := db.Items().Put(ctx, it); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, aql.Hit{Item: it})
	}
	g := &aqlGate{}
	items := &item.Service{Store: db, Gate: g}
	target := func(h aql.Hit) item.Target { return item.Target{Repo: c, Path: h.Item.FullPath()} }
	settled, err := gateAQLDeletes(ctx, items, rows, target)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(g.asked, ","); got != "d,d/a.txt,b.txt" {
		t.Fatalf("asked %s", got)
	}
	if items.GatesDelete(settled, "libs") {
		t.Fatal("the deletes that follow would ask again")
	}
	g.refuse, g.asked = "b.txt", nil
	if _, err := gateAQLDeletes(ctx, items, rows, target); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a refused row: %v", err)
	}
	g.asked = nil
	if _, err := gateAQLDeletes(ctx, &item.Service{Store: db}, rows, target); err != nil || len(g.asked) != 0 {
		t.Fatalf("without a gate: %v, asked %v", err, g.asked)
	}
}
