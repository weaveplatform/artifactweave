package pkgroute_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

// createGate refuses BEFORE_CREATE of refuse and records every call.
type createGate struct {
	refuse string
	asked  []string
}

func (g *createGate) Wants(string, string, string) bool { return true }

func (g *createGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.asked = append(g.asked, req.Action+" "+req.Path)
	if req.Action == artapi.ActionBeforeCreate && req.Path == g.refuse {
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "not this one", Worker: "w"}, nil
	}
	return artapi.GateDecision{}, nil
}

// StoreOnce asks BEFORE_UPLOAD before it reads the body and BEFORE_CREATE
// before its transaction, never inside it (HOOK-03); a refusal stores
// nothing.
func TestAccStoreOnceAsksTheWriteGates(t *testing.T) {
	f := newKitFixture(t, nil)
	f.h = f.router(t, onceOptions(f, f.db), onceFormat())
	g := &createGate{refuse: "m/no.zip"}
	f.items.Gate = g
	if rec := f.do(http.MethodPut, base+local+"/once/m/yes.zip", "updater", "yes"); rec.Code != http.StatusCreated {
		t.Fatalf("proceeded store: %d %s", rec.Code, rec.Body)
	}
	if got := strings.Join(g.asked, ","); got != "BEFORE_UPLOAD m/yes.zip,BEFORE_CREATE m/yes.zip" {
		t.Fatalf("asked %s", got)
	}
	if rec := f.do(http.MethodPut, base+local+"/once/m/no.zip", "updater", "no"); rec.Code == http.StatusCreated {
		t.Fatalf("refused store: %d %s", rec.Code, rec.Body)
	}
	if _, err := f.db.Items().Get(t.Context(), local, false, "m/no.zip"); err == nil {
		t.Fatal("a refused store stored its file")
	}
}
