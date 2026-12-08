package item

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// propGate stands in for the workers module's gate for both property
// actions (HOOK-05): it wants the actions of wants, refuses the "path key"
// pairs refuse names, warns on warn, and records each call as
// "ACTION path key".
type propGate struct {
	wants  map[string]bool
	refuse map[string]string
	warn   string
	calls  []string
	reqs   []artapi.GateRequest
}

func (g *propGate) Wants(action, _, _ string) bool { return g.wants[action] }

func (g *propGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	key := ""
	switch p := req.Payload.(type) {
	case artapi.PropertyCreatePayload:
		key = p.Name
	case artapi.PropertyPayload:
		key = p.Name
	}
	g.calls = append(g.calls, req.Action+" "+req.Path+" "+key)
	g.reqs = append(g.reqs, req)
	if msg, ok := g.refuse[req.Path+" "+key]; ok {
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: msg, Worker: "guard"}, nil
	}
	if g.warn != "" {
		return artapi.GateDecision{Outcome: artapi.GateWarn, Message: g.warn}, nil
	}
	return artapi.GateDecision{}, nil
}

func bothPropertyActions() map[string]bool {
	return map[string]bool{artapi.ActionBeforePropertyCreate: true, artapi.ActionBeforePropertyDelete: true}
}

// Each key set runs BEFORE_PROPERTY_CREATE with its new values, in key
// order, and each key removed that the item holds runs
// BEFORE_PROPERTY_DELETE without values; a key it lacks runs nothing.
func TestUnitGateAnnotatePerKey(t *testing.T) {
	g := &propGate{wants: bothPropertyActions()}
	w := newWorld(t)
	it := w.must("a/x.jar", "x")
	if err := w.db.Items().SetProperties(t.Context(), it.ID, model.Properties{"old": {"1"}}, it.Updated); err != nil {
		t.Fatal(err)
	}
	w.svc.Gate = g
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice"})
	if !w.svc.GatesAnnotate(ctx, "libs", true, false) || !w.svc.GatesAnnotate(ctx, "libs", false, true) {
		t.Fatal("GatesAnnotate is false for a wanted edit")
	}
	set := model.Properties{"b": {"2", "3"}, "a": {"1"}}
	if err := w.svc.GateAnnotate(ctx, w.loc, it, set, []string{"old", "missing", "old"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"BEFORE_PROPERTY_CREATE a/x.jar a", "BEFORE_PROPERTY_CREATE a/x.jar b", "BEFORE_PROPERTY_DELETE a/x.jar old",
	}
	if !slices.Equal(g.calls, want) {
		t.Fatalf("calls %v, want %v", g.calls, want)
	}
	create, ok := g.reqs[1].Payload.(artapi.PropertyCreatePayload)
	if !ok || !slices.Equal(create.Values, []string{"2", "3"}) || create.Metadata.RepoPath.ID != "libs:a/x.jar" ||
		create.ItemInfo.Name != "x.jar" || create.UserContext.ID != "alice" || create.Class != w.loc.Class ||
		create.Metadata.RepoType != artapi.GateRepoTypeLocal || create.Metadata.ContentLength != 1 {
		t.Fatalf("create payload %+v", g.reqs[1].Payload)
	}
	raw, err := json.Marshal(create)
	if err != nil || !strings.Contains(string(raw), `"name":"b","values":["2","3"]`) || strings.Contains(string(raw), "Class") {
		t.Fatalf("encoded %s, %v", raw, err)
	}
	raw, err = json.Marshal(g.reqs[2].Payload)
	if err != nil || !strings.Contains(string(raw), `"name":"old"`) || strings.Contains(string(raw), `"values"`) {
		t.Fatalf("delete payload %s, %v", raw, err)
	}
}

// A STOP refuses with the worker's message as a 403 that is a
// GateRefusal, and asks nothing after it; a refusal without a message
// names the item and the worker; a WARN goes to the carrier.
func TestUnitGateAnnotateRefusesAndWarns(t *testing.T) {
	g := &propGate{wants: bothPropertyActions(), refuse: map[string]string{"f a": "no a", "f b": ""}}
	w := newWorld(t)
	it := w.must("f", "f")
	w.svc.Gate = g
	err := w.svc.GateAnnotate(t.Context(), w.loc, it, model.Properties{"a": {"1"}, "z": {"1"}}, nil)
	var refused *format.RejectionError
	var gated *artapi.GateRefusal
	if !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Message != "no a" ||
		!errors.As(err, &gated) || gated.Action != artapi.ActionBeforePropertyCreate {
		t.Fatalf("refusal %v", err)
	}
	if len(g.calls) != 1 {
		t.Fatalf("asked after a STOP: %v", g.calls)
	}
	err = w.svc.GateAnnotate(t.Context(), w.loc, it, model.Properties{"b": {"1"}}, nil)
	if !errors.As(err, &refused) || refused.Message != "Setting a property of 'libs/f' was refused by worker 'guard'" {
		t.Fatalf("refusal without a message %v", err)
	}
	g.refuse, g.warn = nil, "careful"
	ctx := artapi.WithGateWarnings(t.Context())
	if err := w.svc.GateAnnotate(ctx, w.loc, it, model.Properties{"c": {"1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := artapi.GateWarnings(ctx); !slices.Equal(got, []string{"careful"}) {
		t.Fatalf("warnings %v", got)
	}
}

// Nothing is asked, or read, when no worker wants the action, for server,
// bundle and federated writes, for a settled caller, and for an item with
// no record (a root without one holds no key to remove); a gate asked
// inside a transaction is an error.
func TestUnitGateAnnotateExemptions(t *testing.T) {
	g := &propGate{wants: map[string]bool{}}
	w := newWorld(t)
	it := w.must("f", "f")
	w.svc.Gate = g
	set, remove := model.Properties{"a": {"1"}}, []string{"a"}
	if w.svc.GatesAnnotate(t.Context(), "libs", true, true) {
		t.Fatal("GatesAnnotate without a wanted action")
	}
	if err := w.svc.GateAnnotate(t.Context(), w.loc, it, set, remove); err != nil || len(g.calls) != 0 {
		t.Fatalf("unwanted: %v %v", err, g.calls)
	}
	g.wants = bothPropertyActions()
	if w.svc.GatesAnnotate(t.Context(), "libs", false, false) {
		t.Fatal("GatesAnnotate for an empty edit")
	}
	for name, mark := range map[string]func(context.Context) context.Context{
		"server":    artifactevents.WithServerWrite,
		"bundle":    artifactevents.WithBundleWrite,
		"federated": artifactevents.WithRemote,
		"settled":   WithGatesSettled,
	} {
		ctx := mark(t.Context())
		if w.svc.GatesAnnotate(ctx, "libs", true, true) {
			t.Fatalf("%s: GatesAnnotate", name)
		}
		if err := w.svc.GateAnnotate(ctx, w.loc, it, set, remove); err != nil || len(g.calls) != 0 {
			t.Fatalf("%s: %v %v", name, err, g.calls)
		}
	}
	if err := w.svc.GateAnnotate(t.Context(), w.loc, model.RootItem("libs", false), nil, remove); err != nil ||
		len(g.calls) != 0 {
		t.Fatalf("a root without a record: %v %v", err, g.calls)
	}
	err := w.db.Tx(t.Context(), func(ctx context.Context) error {
		return w.svc.GateAnnotate(ctx, w.loc, it, set, nil)
	})
	if !errors.Is(err, ErrGateInTransaction) {
		t.Fatalf("inside a transaction: %v", err)
	}
}
