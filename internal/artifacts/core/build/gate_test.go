package build

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// fakeGate answers every BEFORE_BUILD_INFO_SAVE with decision, wanting one
// only when want is set, and records what it was asked.
type fakeGate struct {
	want     bool
	decision artapi.GateDecision
	err      error
	wants    []string
	asked    []artapi.GateRequest
	// inTx, when set, records whether the store held a transaction open
	// on the gate's context.
	inTx func(context.Context) bool
	tx   []bool
}

func (g *fakeGate) Wants(action, repoKey, path string) bool {
	g.wants = append(g.wants, action+" "+repoKey+" "+path)
	return g.want && action == artapi.ActionBeforeBuildInfoSave
}

func (g *fakeGate) Before(ctx context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.asked = append(g.asked, req)
	if g.inTx != nil {
		g.tx = append(g.tx, g.inTx(ctx))
	}
	return g.decision, g.err
}

// TestUnitBuildSaveGate covers BEFORE_BUILD_INFO_SAVE in Publish (HOOK-07):
//   - an unauthorised or invalid publish keeps its answer and asks nothing;
//   - with no worker wanting it no payload is built and the run is stored;
//   - the payload is the document's DetailedBuildRun and nothing else, asked
//     once, outside the transaction, by the caller ctx carries;
//   - a STOP stores nothing, for a new run and for one that replaces a run,
//     whose earlier document stays; an empty message names the run;
//   - a WARN publishes and adds the warning to ctx's carrier;
//   - a gate that cannot decide lets the publish through;
//   - the document item's write asks no item gate, BEFORE_UPLOAD or
//     BEFORE_CREATE (the server-write marker).
func TestUnitBuildSaveGate(t *testing.T) {
	const name = "gated"
	valid := `{"name":"gated","number":"1","started":"` + started0 + `","url":"https://ci.example/1",` +
		`"agent":{"name":"jfrog-cli-go","version":"2.131.0"},"vcs":[{"revision":"abc"}],"modules":[]}`
	ctx := kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "ci"})
	stored := func(t *testing.T, w *world) (string, bool) {
		t.Helper()
		b, err := w.db.Builds().Get(ctx, "", name, "1", mustStarted(started0))
		if errors.Is(err, kernel.ErrNotFound) {
			return "", false
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(b.Document), true
	}

	t.Run("refused before the gate", func(t *testing.T) {
		w := newWorld(t)
		g := &fakeGate{want: true}
		w.svc.Gate = g
		if _, err := w.svc.Publish(ctx, "", []byte(valid), "ci", only(api.ActionRead)); !errors.Is(err, ErrForbidden) {
			t.Fatalf("an unauthorised publish = %v", err)
		}
		if _, err := w.svc.Publish(ctx, "", []byte(`{"name":"gated"}`), "ci", everyone); !errors.Is(err, ErrInvalid) {
			t.Fatalf("an invalid publish = %v", err)
		}
		if len(g.wants) != 0 || len(g.asked) != 0 {
			t.Fatalf("the gate was asked: %v %v", g.wants, g.asked)
		}
	})

	t.Run("no worker", func(t *testing.T) {
		w := newWorld(t)
		g := &fakeGate{}
		w.svc.Gate = g
		if _, err := w.svc.Publish(ctx, "", []byte(valid), "ci", everyone); err != nil {
			t.Fatal(err)
		}
		if strings.Join(g.wants, "|") != artapi.ActionBeforeBuildInfoSave+" "+api.BuildInfoRepository+" " || len(g.asked) != 0 {
			t.Fatalf("wants %v, asked %d", g.wants, len(g.asked))
		}
		if _, ok := stored(t, w); !ok {
			t.Fatal("the run was not stored")
		}
	})

	t.Run("payload and proceed", func(t *testing.T) {
		w := newWorld(t)
		g := &fakeGate{want: true, inTx: w.db.InTx}
		w.svc.Gate = g
		if _, err := w.svc.Publish(ctx, "", []byte(valid), "ci", everyone); err != nil {
			t.Fatal(err)
		}
		if len(g.asked) != 1 || len(g.tx) != 1 || g.tx[0] {
			t.Fatalf("asked %d times, in a transaction %v", len(g.asked), g.tx)
		}
		req := g.asked[0]
		if req.Action != artapi.ActionBeforeBuildInfoSave || req.RepoKey != api.BuildInfoRepository ||
			req.Path != "" || req.Principal.Name != "ci" {
			t.Fatalf("request = %+v", req)
		}
		raw, err := json.Marshal(req.Payload)
		if err != nil {
			t.Fatal(err)
		}
		want := `{"build":{"name":"gated","number":"1","started":"` + started0 + `","buildAgent":"",` +
			`"agent":"jfrog-cli-go/2.131.0","durationMillis":0,"principal":"","artifactoryPrincipal":"",` +
			`"url":"https://ci.example/1","parentName":"","parentNumber":"","buildRepo":"artifactory-build-info",` +
			`"modules":[],"releaseStatus":"","promotionStatuses":[]}}`
		if string(raw) != want {
			t.Fatalf("payload\n got %s\nwant %s", raw, want)
		}
		for _, asked := range g.wants {
			if !strings.HasPrefix(asked, artapi.ActionBeforeBuildInfoSave+" ") {
				t.Fatalf("an item gate was asked: %s", asked)
			}
		}
		if _, ok := stored(t, w); !ok {
			t.Fatal("the run was not stored")
		}
	})

	t.Run("stop", func(t *testing.T) {
		w := newWorld(t)
		g := &fakeGate{want: true, decision: artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "vcs is required", Worker: "guard"}}
		w.svc.Gate = g
		_, err := w.svc.Publish(ctx, "", []byte(valid), "ci", everyone)
		var refusal *artapi.GateRefusal
		if !errors.As(err, &refusal) || refusal.Message != "vcs is required" || refusal.Worker != "guard" ||
			refusal.Action != artapi.ActionBeforeBuildInfoSave {
			t.Fatalf("a refused publish = %v", err)
		}
		if _, ok := stored(t, w); ok {
			t.Fatal("a refused publish stored its run")
		}
		if _, err := w.db.Items().Get(ctx, api.BuildInfoRepository, false, "gated"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("a refused publish stored its document item: %v", err)
		}

		// A replacement the worker refuses leaves the earlier run's
		// document as it was.
		g.want = false
		earlier := strings.Replace(valid, "https://ci.example/1", "https://ci.example/earlier", 1)
		if _, err := w.svc.Publish(ctx, "", []byte(earlier), "ci", everyone); err != nil {
			t.Fatal(err)
		}
		g.want = true
		if _, err := w.svc.Publish(ctx, "", []byte(valid), "ci", everyone); !errors.As(err, &refusal) {
			t.Fatalf("a refused replacement = %v", err)
		}
		if got, _ := stored(t, w); got != earlier {
			t.Fatalf("a refused replacement changed the run: %s", got)
		}

		g.decision.Message = ""
		if _, err := w.svc.Publish(ctx, "", []byte(valid), "ci", everyone); err == nil ||
			err.Error() != "Saving build 'gated' number '1' was refused by worker 'guard'" {
			t.Fatalf("a refusal without a message = %v", err)
		}
	})

	t.Run("warn", func(t *testing.T) {
		w := newWorld(t)
		w.svc.Gate = &fakeGate{want: true, decision: artapi.GateDecision{Outcome: artapi.GateWarn, Message: "no vcs"}}
		wctx := artapi.WithGateWarnings(ctx)
		if _, err := w.svc.Publish(wctx, "", []byte(valid), "ci", everyone); err != nil {
			t.Fatal(err)
		}
		if got := artapi.GateWarnings(wctx); len(got) != 1 || got[0] != "no vcs" {
			t.Fatalf("warnings = %v", got)
		}
		if _, ok := stored(t, w); !ok {
			t.Fatal("a warned publish was not stored")
		}
	})

	t.Run("undecided", func(t *testing.T) {
		w := newWorld(t)
		w.svc.Gate = &fakeGate{want: true, err: errors.New("no index")}
		if _, err := w.svc.Publish(ctx, "", []byte(valid), "ci", everyone); err != nil {
			t.Fatal(err)
		}
		if _, ok := stored(t, w); !ok {
			t.Fatal("an undecided publish was not stored")
		}
	})

	t.Run("inside a transaction", func(t *testing.T) {
		w := newWorld(t)
		w.svc.Gate = &fakeGate{want: true}
		err := w.db.Tx(ctx, func(ctx context.Context) error {
			_, err := w.svc.Publish(ctx, "", []byte(valid), "ci", everyone)
			return err
		})
		if !errors.Is(err, ErrGateInTransaction) {
			t.Fatalf("a gate inside a transaction = %v", err)
		}
	})
}

// TestUnitBuildSaveScope: Append, rename, promotion and deletion ask no
// BEFORE_BUILD_INFO_SAVE [I]; only a publish is a save.
func TestUnitBuildSaveScope(t *testing.T) {
	w := newWorld(t)
	w.publish(doc("scope", "1", started0))
	g := &fakeGate{want: true}
	w.svc.Gate = g
	ctx := context.Background()
	if err := w.svc.Append(ctx, Append{Name: "scope", Number: "1", Modules: []byte(`[{"id":"m2"}]`), By: "admin"}, everyone); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Promote(ctx, Promotion{Name: "scope", Number: "1", Status: "staged", By: "admin"}, everyone); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Rename(ctx, "", "scope", "renamed", "admin", everyone); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, Delete{Name: "renamed", Numbers: []string{"1"}, By: "admin"}, everyone); err != nil {
		t.Fatal(err)
	}
	if len(g.wants) != 0 || len(g.asked) != 0 {
		t.Fatalf("the gate was asked: %v %v", g.wants, g.asked)
	}
}
