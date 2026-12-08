package item

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// itemGate stands in for the workers module's gate for one action
// (HOOK-04): it refuses the paths refuse selects, warns on the rest when
// warn is set, and records every call.
type itemGate struct {
	mu     sync.Mutex
	action string
	refuse func(path string) bool
	warn   bool
	wanted int
	calls  []artapi.GateRequest
}

func (g *itemGate) Wants(action, _, _ string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wanted++
	return action == g.action
}

func (g *itemGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, req)
	switch {
	case g.refuse != nil && g.refuse(req.Path):
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "no jars here", Worker: "guard"}, nil
	case g.warn:
		return artapi.GateDecision{Outcome: artapi.GateWarn, Message: "careful with " + req.Path}, nil
	}
	return artapi.GateDecision{}, nil
}

// paths returns the path of each call, in order.
func (g *itemGate) paths() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.calls))
	for _, c := range g.calls {
		out = append(out, c.Action+" "+c.RepoKey+"/"+c.Path)
	}
	return out
}

func jars(p string) bool { return path.Ext(p) == ".jar" }

// gateWorld is a world with a/x.jar, a/y.txt and a/sub/z.jar in libs, an
// empty repository other, and its service asking g.
func gateWorld(t *testing.T, g *itemGate) (*world, repo.Config) {
	t.Helper()
	w := newWorld(t)
	other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
	for _, p := range []string{"a/x.jar", "a/y.txt", "a/sub/z.jar"} {
		w.must(p, p)
	}
	w.svc.Gate = g
	return w, other
}

func messages(res TransferResult, level string) []string {
	var out []string
	for _, m := range res.Messages {
		if m.Level == level {
			out = append(out, m.Text)
		}
	}
	return out
}

// A BEFORE_COPY STOP is a planning error per item, with the worker's
// message after the item's path: the refused jars are skipped and the
// other files land. Every planned item is asked about, folders included,
// by its source path.
func TestUnitCopyGateRefusesPerItem(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeCopy, refuse: jars}
	w, other := gateWorld(t, g)
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice"})
	res, err := w.svc.Transfer(ctx, Transfer{
		From: Target{Repo: w.loc, Path: "a"}, To: Target{Repo: other, Path: "a"}, By: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 2 || res.Files != 1 || res.Folders != 2 {
		t.Fatalf("result %+v", res)
	}
	errs := messages(res, LevelError)
	if !slices.Equal(errs, []string{"libs:a/sub/z.jar: no jars here", "libs:a/x.jar: no jars here"}) &&
		!slices.Equal(errs, []string{"libs:a/x.jar: no jars here", "libs:a/sub/z.jar: no jars here"}) {
		t.Fatalf("errors %v", errs)
	}
	for _, p := range []string{"a/x.jar", "a/sub/z.jar"} {
		if _, ok := w.get(other, p); ok {
			t.Fatalf("refused %s landed", p)
		}
	}
	if _, ok := w.get(other, "a/y.txt"); !ok {
		t.Fatal("a/y.txt did not land")
	}
	calls := g.paths()
	slices.Sort(calls)
	want := []string{
		"BEFORE_COPY libs/a", "BEFORE_COPY libs/a/sub", "BEFORE_COPY libs/a/sub/z.jar",
		"BEFORE_COPY libs/a/x.jar", "BEFORE_COPY libs/a/y.txt",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	var p artapi.TransferPayload
	for _, c := range g.calls {
		if c.Path == "a/x.jar" {
			p = c.Payload.(artapi.TransferPayload)
		}
	}
	if p.Metadata.RepoPath.ID != "libs:a/x.jar" || p.TargetRepoPath.ID != "other:a/x.jar" ||
		p.Metadata.ContentLength != int64(len("a/x.jar")) || p.UserContext.ID != "alice" ||
		p.Metadata.RepoType != artapi.GateRepoTypeLocal || p.Class != repo.Local || p.Properties == nil {
		t.Fatalf("payload %+v", p)
	}
	raw, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(raw), `"properties":{}`) || strings.Contains(string(raw), "Class") {
		t.Fatalf("encoded %s, %v", raw, err)
	}
}

// A refused folder is skipped with its subtree, whose items are not asked
// about; FailFast ends the plan at the first refusal, so nothing lands.
func TestUnitCopyGateSkipsSubtreeAndFailsFast(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeCopy, refuse: func(p string) bool { return p == "a/sub" }}
	w, other := gateWorld(t, g)
	res := w.transfer(Transfer{From: Target{Repo: w.loc, Path: "a"}, To: Target{Repo: other, Path: "a"}})
	if res.Failed != 2 || res.Files != 2 {
		t.Fatalf("result %+v", res)
	}
	if slices.Contains(g.paths(), "BEFORE_COPY libs/a/sub/z.jar") {
		t.Fatalf("a refused folder's file was asked about: %v", g.paths())
	}
	if _, ok := w.get(other, "a/sub"); ok {
		t.Fatal("the refused folder landed")
	}

	g = &itemGate{action: artapi.ActionBeforeCopy, refuse: jars}
	w, other = gateWorld(t, g)
	res = w.transfer(Transfer{
		From: Target{Repo: w.loc, Path: "a"}, To: Target{Repo: other, Path: "a"}, FailFast: true,
	})
	if res.Failed != 1 || len(messages(res, LevelError)) != 1 {
		t.Fatalf("fail fast %+v", res)
	}
	n := len(g.paths())
	if g.paths()[n-1] != "BEFORE_COPY libs/a/sub/z.jar" && g.paths()[n-1] != "BEFORE_COPY libs/a/x.jar" {
		t.Fatalf("the plan went on after the refusal: %v", g.paths())
	}
	for _, p := range []string{"a/x.jar", "a/sub/z.jar"} {
		if _, ok := w.get(other, p); ok {
			t.Fatalf("%s landed after a fail-fast refusal", p)
		}
	}
}

// A BEFORE_MOVE STOP leaves the item at its source and out of the
// target; a WARN moves it with the worker's message as a warning, which
// also reaches the request's warning carrier. A move asks no
// BEFORE_DELETE of its source.
func TestUnitMoveGateStopsAndWarns(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeMove, refuse: func(p string) bool { return p == "a/x.jar" }}
	w, other := gateWorld(t, g)
	res := w.transfer(Transfer{From: Target{Repo: w.loc, Path: "a/x.jar"}, To: Target{Repo: other, Path: "x.jar"}, Move: true})
	if res.Failed != 1 || !slices.Equal(messages(res, LevelError), []string{"libs:a/x.jar: no jars here"}) {
		t.Fatalf("result %+v", res)
	}
	if _, ok := w.get(w.loc, "a/x.jar"); !ok {
		t.Fatal("a refused move removed its source")
	}
	if _, ok := w.get(other, "x.jar"); ok {
		t.Fatal("a refused move landed")
	}

	g.refuse, g.warn = nil, true
	ctx := artapi.WithGateWarnings(t.Context())
	res, err := w.svc.Transfer(ctx, Transfer{From: Target{Repo: w.loc, Path: "a/x.jar"}, To: Target{Repo: other, Path: "x.jar"}, Move: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 1 || !slices.Equal(messages(res, LevelWarning), []string{"careful with a/x.jar"}) {
		t.Fatalf("result %+v", res)
	}
	if got := artapi.GateWarnings(ctx); !slices.Equal(got, []string{"careful with a/x.jar"}) {
		t.Fatalf("carrier %v", got)
	}
	if _, ok := w.get(other, "x.jar"); !ok {
		t.Fatal("a warned move did not land")
	}
	for _, c := range g.calls {
		if c.Action != artapi.ActionBeforeMove {
			t.Fatalf("a move asked %s", c.Action)
		}
	}
}

// A dry run runs no worker, and neither does a transfer no worker could
// match, past the repository-wide pre-check.
func TestUnitTransferGateDryAndUnwanted(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeCopy, refuse: jars}
	w, other := gateWorld(t, g)
	res := w.transfer(Transfer{From: Target{Repo: w.loc, Path: "a"}, To: Target{Repo: other, Path: "a"}, Dry: true})
	if len(g.calls) != 0 || g.wanted != 0 || res.Failed != 0 || res.Files != 3 {
		t.Fatalf("dry run: %d calls, %d wants, %+v", len(g.calls), g.wanted, res)
	}
	g.action = artapi.ActionBeforeMove
	w.transfer(Transfer{From: Target{Repo: w.loc, Path: "a"}, To: Target{Repo: other, Path: "a"}})
	if len(g.calls) != 0 || g.wanted != 1 {
		t.Fatalf("unwanted copy: %d calls, %d wants", len(g.calls), g.wanted)
	}
}

// One refused file below a folder refuses the whole delete with the
// worker's 403, and nothing is removed; PROCEED deletes everything; WARN
// deletes and adds the warnings to the request's carrier. The target and
// each file below it are asked about, the folders below it are not.
func TestUnitDeleteGate(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeDelete, refuse: func(p string) bool { return p == "a/sub/z.jar" }}
	w, _ := gateWorld(t, g)
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice", TokenID: "t1"})
	_, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a"}, "alice")
	var rejected interface{ Error() string }
	var refusal *artapi.GateRefusal
	if !errors.As(err, &refusal) || refusal.Action != artapi.ActionBeforeDelete || refusal.Message != "no jars here" ||
		!errors.Is(err, kernel.ErrForbidden) || !errors.As(err, &rejected) {
		t.Fatalf("refused delete: %v", err)
	}
	for _, p := range []string{"a", "a/x.jar", "a/y.txt", "a/sub", "a/sub/z.jar"} {
		if _, ok := w.get(w.loc, p); !ok {
			t.Fatalf("a refused delete removed %s", p)
		}
	}
	calls := g.paths()
	if calls[0] != "BEFORE_DELETE libs/a" || slices.Contains(calls, "BEFORE_DELETE libs/a/sub") {
		t.Fatalf("calls %v", calls)
	}
	p := g.calls[0].Payload.(artapi.DeletePayload)
	if p.Metadata.RepoPath.ID != "libs:a" || !p.Metadata.RepoPath.IsFolder || p.Metadata.SkipTrashcan ||
		!p.Metadata.TriggerMetadataCalculation || p.ItemInfo.Name != "a" || !p.UserContext.IsToken ||
		p.UserContext.ID != "alice" || p.GateClass() != repo.Local {
		t.Fatalf("payload %+v", p)
	}

	g.refuse, g.warn, g.calls = nil, true, nil
	wctx := artapi.WithGateWarnings(ctx)
	if _, err := w.svc.Delete(wctx, Target{Repo: w.loc, Path: "a"}, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := artapi.GateWarnings(wctx); len(got) != 4 || got[0] != "careful with a" {
		t.Fatalf("warnings %v", got)
	}
	if _, ok := w.get(w.loc, "a"); ok {
		t.Fatal("a warned delete kept its target")
	}

	g.warn, g.calls = false, nil
	w.must("b.txt", "b")
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "b.txt"}, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := g.paths(); !slices.Equal(got, []string{"BEFORE_DELETE libs/b.txt"}) {
		t.Fatalf("calls %v", got)
	}
	g.calls = nil
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "none"}, "alice"); !errors.Is(err, kernel.ErrNotFound) ||
		len(g.calls) != 0 {
		t.Fatalf("a missing target: %v, %d calls", err, len(g.calls))
	}
}

// The repository root is not an item: deleting it asks about each file.
func TestUnitDeleteGateRoot(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeDelete, refuse: jars}
	w, _ := gateWorld(t, g)
	_, err := w.svc.Delete(t.Context(), Target{Repo: w.loc}, "alice")
	if !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("refused root delete: %v", err)
	}
	if _, ok := w.get(w.loc, "a/y.txt"); !ok {
		t.Fatal("a refused root delete removed a file")
	}
}

// With no worker for the repository a delete builds nothing: the gate is
// asked once, for the repository, and never runs; the server's own
// deletes, a bundle's, a federated member's and a settled caller's never
// ask it at all.
func TestUnitDeleteGateUnwantedAndExempt(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeCopy}
	w, _ := gateWorld(t, g)
	if _, err := w.svc.Delete(t.Context(), Target{Repo: w.loc, Path: "a"}, "alice"); err != nil {
		t.Fatal(err)
	}
	if g.wanted != 1 || len(g.calls) != 0 {
		t.Fatalf("unwanted: %d wants, %d calls", g.wanted, len(g.calls))
	}
	for name, mark := range map[string]func(context.Context) context.Context{
		"server":    artifactevents.WithServerWrite,
		"bundle":    artifactevents.WithBundleWrite,
		"federated": artifactevents.WithRemote,
		"settled":   WithGatesSettled,
		"creates":   WithCreatesGated,
	} {
		t.Run(name, func(t *testing.T) {
			g := &itemGate{action: artapi.ActionBeforeDelete, refuse: func(string) bool { return true }}
			w, other := gateWorld(t, g)
			if _, err := w.svc.Delete(mark(t.Context()), Target{Repo: w.loc, Path: "a/x.jar"}, ""); err != nil {
				t.Fatal(err)
			}
			g.action = artapi.ActionBeforeMove
			if _, err := w.svc.Transfer(mark(t.Context()), Transfer{
				From: Target{Repo: w.loc, Path: "a"}, To: Target{Repo: other, Path: "a"}, Move: true,
			}); err != nil {
				t.Fatal(err)
			}
			if _, ok := w.get(other, "a/y.txt"); !ok {
				t.Fatal("the exempt move did not land")
			}
			if len(g.calls) != 0 || g.wanted != 0 {
				t.Fatalf("%d calls, %d wants", len(g.calls), g.wanted)
			}
			g.action = artapi.ActionBeforeDelete
			if err := w.svc.GateDelete(mark(t.Context()), Target{Repo: w.loc, Path: "a"}); err != nil {
				t.Fatal(err)
			}
			if w.svc.GatesDelete(mark(t.Context()), w.loc.Key) {
				t.Fatal("an exempt delete is gated")
			}
		})
	}
}

// No gate runs inside a metadata transaction: a delete or transfer a
// worker wants fails there, and GateDelete before the transaction with
// the transaction marked settled is how a caller deletes inside one.
func TestUnitItemGatesOutsideTransactions(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeDelete, refuse: func(p string) bool { return p == "b.txt" }}
	w, other := gateWorld(t, g)
	w.must("b.txt", "b")
	err := w.db.Tx(t.Context(), func(ctx context.Context) error {
		_, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a/x.jar"}, "")
		return err
	})
	if !errors.Is(err, ErrGateInTransaction) {
		t.Fatalf("a delete in a transaction: %v", err)
	}
	if !w.svc.GatesDelete(t.Context(), w.loc.Key) {
		t.Fatal("GatesDelete is false")
	}
	if err := w.svc.GateDelete(t.Context(), Target{Repo: w.loc, Path: "b.txt"}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("GateDelete of a refused file: %v", err)
	}
	if err := w.svc.GateDelete(t.Context(), Target{Repo: w.loc, Path: "a/x.jar"}); err != nil {
		t.Fatal(err)
	}
	err = w.db.Tx(WithGatesSettled(t.Context()), func(ctx context.Context) error {
		_, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a/x.jar"}, "")
		return err
	})
	if err != nil {
		t.Fatalf("a settled delete in a transaction: %v", err)
	}
	g.action = artapi.ActionBeforeCopy
	err = w.db.Tx(t.Context(), func(ctx context.Context) error {
		_, err := w.svc.Transfer(ctx, Transfer{From: Target{Repo: w.loc, Path: "a/y.txt"}, To: Target{Repo: other, Path: "y.txt"}})
		return err
	})
	if !errors.Is(err, ErrGateInTransaction) {
		t.Fatalf("a copy in a transaction: %v", err)
	}
}

// A format's own move (Env.Move) is the server's and asks no gate.
func TestUnitFormatMoveIsNotGated(t *testing.T) {
	g := &itemGate{action: artapi.ActionBeforeMove, refuse: func(string) bool { return true }}
	w, _ := gateWorld(t, g)
	problem, err := w.svc.moveFile(t.Context(), w.loc, "a/y.txt", "b/y.txt", "")
	if err != nil || problem != "" || len(g.calls) != 0 {
		t.Fatalf("problem %q, %v, %d calls", problem, err, len(g.calls))
	}
}
