package replication_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// replicationGate is a fake artifacts/api Gate: wanted lists the actions an
// enabled worker exists for, and decide answers each request it is asked.
type replicationGate struct {
	w      *pushWorld
	wanted []string
	decide func(artifactsapi.GateRequest) (artifactsapi.GateDecision, error)
	asked  []artifactsapi.GateRequest
}

func (g *replicationGate) Wants(action, _, _ string) bool { return slices.Contains(g.wanted, action) }

func (g *replicationGate) Before(ctx context.Context, req artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
	if g.w.db.InTx(ctx) {
		return artifactsapi.GateDecision{}, errors.New("worker asked inside a metadata transaction")
	}
	g.asked = append(g.asked, req)
	if g.decide == nil {
		return artifactsapi.GateDecision{}, nil
	}
	return g.decide(req)
}

func (g *replicationGate) actions() []string {
	out := make([]string, 0, len(g.asked))
	for _, req := range g.asked {
		out = append(out, req.Action+" "+req.Path)
	}
	return out
}

// stopWhen refuses every request for which stop holds.
func stopWhen(stop func(artifactsapi.GateRequest) bool) func(artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
	return func(req artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
		if stop(req) {
			return artifactsapi.GateDecision{Outcome: artifactsapi.GateRefuse, Message: "free text from a script", Worker: "guard"}, nil
		}
		return artifactsapi.GateDecision{}, nil
	}
}

func (w *pushWorld) gate(actions ...string) *replicationGate {
	g := &replicationGate{w: w, wanted: actions}
	w.push.Gate = g
	return g
}

func (w *pushWorld) addFolder(path string) {
	w.source[path] = artifactsapi.TransferItem{Repository: pushRepository(), ID: int64(len(w.source) + 1), Path: path, Folder: true}
}

func (w *pushWorld) items(t *testing.T, run model.PushRun) map[string]model.PushItem {
	t.Helper()
	rows, _, err := w.db.PushProgress().Items(t.Context(), run.Reference, false, kernel.Page{Limit: 100})
	must(t, err)
	out := map[string]model.PushItem{}
	for _, row := range rows {
		out[string(row.Action)+" "+row.Path] = row
	}
	return out
}

func wantOutcome(t *testing.T, items map[string]model.PushItem, key string, outcome model.PushOutcome, reason string) model.PushItem {
	t.Helper()
	item, ok := items[key]
	if !ok || item.Phase != model.PushItemComplete || item.Outcome != outcome || item.Reason != reason {
		t.Fatalf("%s: %+v, want %s %q", key, item, outcome, reason)
	}
	return item
}

// TestUnitPushWorkersFileStopSkipsOnlyThatFile: a BEFORE_FILE_REPLICATION
// STOP leaves the file off the target and records it as skipped with
// worker_refused, never with the worker's message, and the run goes on to
// replicate every other file.
func TestUnitPushWorkersFileStopSkipsOnlyThatFile(t *testing.T) {
	w := newPushWorld(t)
	w.addSource("selected/a.secret", "secret")
	w.addSource("selected/b.bin", "public")
	g := w.gate(artifactsapi.ActionBeforeFileReplication)
	g.decide = stopWhen(func(req artifactsapi.GateRequest) bool { return strings.HasSuffix(req.Path, ".secret") })
	run := w.finish(t, w.start(t, "selected"))
	items := w.items(t, run)
	refused := wantOutcome(t, items, "upload selected/a.secret", model.PushSkipped, replication.ReasonWorkerRefused)
	wantOutcome(t, items, "upload selected/b.bin", model.PushSucceeded, "")
	if _, found := w.target["selected/a.secret"]; found || w.targetBodies["selected/b.bin"] != "public" || w.puts != 1 {
		t.Fatal("a refused file reached the target, or the rest did not", w.puts)
	}
	if strings.Contains(refused.Reason, "script") || run.Phase != model.PushComplete {
		t.Fatal("the worker's message reached the status, or the run stopped", refused.Reason, run.Phase)
	}
	if got := strings.Join(g.actions(), ","); got != "BEFORE_FILE_REPLICATION selected/a.secret,BEFORE_FILE_REPLICATION selected/b.bin" {
		t.Fatalf("asked %s", got)
	}
}

// TestUnitPushWorkersDirectoryStopSkipsOnlyTheFolder: a refused folder
// item is skipped alone; its files are items of their own and ask their own
// gate [I].
func TestUnitPushWorkersDirectoryStopSkipsOnlyTheFolder(t *testing.T) {
	w := newPushWorld(t)
	w.addFolder("selected/dir")
	w.addSource("selected/dir/f.bin", "inside")
	g := w.gate(artifactsapi.ActionBeforeDirectoryReplication, artifactsapi.ActionBeforeFileReplication)
	g.decide = stopWhen(func(req artifactsapi.GateRequest) bool {
		return req.Action == artifactsapi.ActionBeforeDirectoryReplication
	})
	run := w.finish(t, w.start(t, "selected"))
	items := w.items(t, run)
	wantOutcome(t, items, "upload selected/dir", model.PushSkipped, replication.ReasonWorkerRefused)
	wantOutcome(t, items, "upload selected/dir/f.bin", model.PushSucceeded, "")
	if got := strings.Join(g.actions(), ","); got != "BEFORE_DIRECTORY_REPLICATION selected/dir,BEFORE_FILE_REPLICATION selected/dir/f.bin" {
		t.Fatalf("asked %s", got)
	}
	payload, _ := g.asked[0].Payload.(artifactsapi.ReplicationPayload)
	if !payload.Metadata.RepoPath.IsFolder || g.asked[1].Payload.(artifactsapi.ReplicationPayload).Metadata.RepoPath.IsFolder {
		t.Fatal("the payload's isFolder does not tell the folder from the file")
	}
}

// TestUnitPushWorkersPropertyStopLeavesProperties: a
// BEFORE_PROPERTY_REPLICATION STOP leaves the target's properties as they
// were and its verified content in place.
func TestUnitPushWorkersPropertyStopLeavesProperties(t *testing.T) {
	w := newPushWorld(t)
	w.addSource("selected/one.pkg", "content")
	w.addTarget("selected/one.pkg", "content")
	g := w.gate(artifactsapi.ActionBeforePropertyReplication, artifactsapi.ActionBeforeFileReplication)
	g.decide = stopWhen(func(artifactsapi.GateRequest) bool { return true })
	run := w.finish(t, w.start(t, "selected"))
	item := wantOutcome(t, w.items(t, run), "upload selected/one.pkg", model.PushSkipped, replication.ReasonWorkerRefused)
	if item.VerifiedTarget == nil || w.patches != 0 || w.puts != 0 ||
		!reflect.DeepEqual(w.target["selected/one.pkg"].Properties, map[string][]string{"obsolete": {"remove"}}) {
		t.Fatal("a refused property sync changed the target", item.VerifiedTarget, w.patches, w.puts)
	}
	// The target held the content, so only verification remained: the file
	// action was never asked.
	if got := strings.Join(g.actions(), ","); got != "BEFORE_PROPERTY_REPLICATION selected/one.pkg" {
		t.Fatalf("asked %s", got)
	}
}

// TestUnitPushWorkersDelete: a BEFORE_DELETE_REPLICATION STOP leaves the
// target's file in place after syncDeletes; PROCEED deletes it.
func TestUnitPushWorkersDelete(t *testing.T) {
	for _, stop := range []bool{true, false} {
		w := newPushWorld(t)
		must(t, w.service.Update(t.Context(), "local", replication.Input{SyncDeletes: ptr(true)}))
		w.addTarget("selected/stale.pkg", "stale")
		g := w.gate(artifactsapi.ActionBeforeDeleteReplication)
		g.decide = stopWhen(func(artifactsapi.GateRequest) bool { return stop })
		run := w.finish(t, w.start(t, "selected"))
		items := w.items(t, run)
		_, kept := w.target["selected/stale.pkg"]
		if stop {
			wantOutcome(t, items, "delete selected/stale.pkg", model.PushSkipped, replication.ReasonWorkerRefused)
			if !kept || w.deletes != 0 {
				t.Fatal("a refused delete removed the target's file")
			}
		} else {
			wantOutcome(t, items, "delete selected/stale.pkg", model.PushSucceeded, "")
			if kept || w.deletes != 1 {
				t.Fatal("a proceeding delete kept the target's file")
			}
		}
		if len(g.asked) != 1 || g.asked[0].Action != artifactsapi.ActionBeforeDeleteReplication {
			t.Fatalf("asked %v", g.actions())
		}
	}
}

// TestUnitPushWorkersPayload: the payload is JFrog's: the source item, the
// run's restored author and the target without credentials.
func TestUnitPushWorkersPayload(t *testing.T) {
	w := newPushWorld(t)
	w.addSource("selected/one.pkg", "content")
	g := w.gate(artifactsapi.ActionBeforeFileReplication)
	w.finish(t, w.start(t, "selected"))
	if len(g.asked) != 1 {
		t.Fatalf("asked %v", g.actions())
	}
	req := g.asked[0]
	want := artifactsapi.ReplicationPayload{
		Metadata: artifactsapi.ReplicationMetadata{
			RepoPath: artifactsapi.GateRepoPath{Key: "local", Path: "selected/one.pkg", ID: "local:selected/one.pkg"}, RepoType: 1,
		},
		UserContext: artifactsapi.GateUserContext{ID: "reader", IsToken: true, Realm: "internal"},
		TargetInfo:  artifactsapi.ReplicationTargetInfo{InstanceURL: "https://target.example/artifactory", RepoKey: "destination"},
	}
	if req.RepoKey != "local" || req.Path != "selected/one.pkg" || req.Principal.Name != "reader" || !reflect.DeepEqual(req.Payload, want) {
		t.Fatalf("request %+v", req)
	}
}

// TestUnitPushWorkersWarnLogsTheWorker: WARN proceeds and logs a WARN line
// that names the worker.
func TestUnitPushWorkersWarnLogsTheWorker(t *testing.T) {
	w := newPushWorld(t)
	var logs bytes.Buffer
	w.push.Log = slog.New(slog.NewTextHandler(&logs, nil))
	w.addSource("selected/one.pkg", "content")
	g := w.gate(artifactsapi.ActionBeforeFileReplication)
	g.decide = func(artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
		return artifactsapi.GateDecision{Outcome: artifactsapi.GateWarn, Message: "check it", Warned: []string{"auditor"}}, nil
	}
	run := w.finish(t, w.start(t, "selected"))
	wantOutcome(t, w.items(t, run), "upload selected/one.pkg", model.PushSucceeded, "")
	if line := logs.String(); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "worker=auditor") ||
		!strings.Contains(line, "action=BEFORE_FILE_REPLICATION") {
		t.Fatalf("log %q", line)
	}
}

// TestUnitPushWorkersNoWorkerChangesNothing: with no enabled replication
// worker the gate is never asked to decide, and the run's items and
// outcomes are those of a push without a gate.
func TestUnitPushWorkersNoWorkerChangesNothing(t *testing.T) {
	outcomes := func(gated bool) ([]string, *replicationGate) {
		w := newPushWorld(t)
		must(t, w.service.Update(t.Context(), "local", replication.Input{SyncDeletes: ptr(true)}))
		w.addFolder("selected/dir")
		w.addSource("selected/dir/one.pkg", "content")
		w.addSource("selected/two.pkg", "two")
		w.addTarget("selected/two.pkg", "two")
		w.addTarget("selected/stale.pkg", "stale")
		var g *replicationGate
		if gated {
			g = w.gate(artifactsapi.ActionBeforeDownload)
		}
		run := w.finish(t, w.start(t, "selected"))
		var out []string
		for key, item := range w.items(t, run) {
			out = append(out, key+" "+string(item.Outcome)+" "+item.Reason)
		}
		slices.Sort(out)
		return out, g
	}
	plain, _ := outcomes(false)
	gated, g := outcomes(true)
	if !slices.Equal(plain, gated) || len(g.asked) != 0 {
		t.Fatalf("gate without replication workers changed the run: %v %v (asked %v)", plain, gated, g.actions())
	}
}

var errGateDown = errors.New("fixture gate could not decide")

// TestUnitPushWorkersFailOpen: a gate that cannot decide lets the item
// through with exactly one outcome; a step cancelled while the gate runs
// returns its error and records nothing.
func TestUnitPushWorkersFailOpen(t *testing.T) {
	w := newPushWorld(t)
	w.addSource("selected/one.pkg", "content")
	g := w.gate(artifactsapi.ActionBeforeFileReplication)
	g.decide = func(artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
		return artifactsapi.GateDecision{}, errGateDown
	}
	run := w.finish(t, w.start(t, "selected"))
	items := w.items(t, run)
	wantOutcome(t, items, "upload selected/one.pkg", model.PushSucceeded, "")
	if len(items) != 1 || w.puts != 1 {
		t.Fatal("a failed gate did not let the item through once", len(items), w.puts)
	}

	w = newPushWorld(t)
	w.addSource("selected/one.pkg", "content")
	g = w.gate(artifactsapi.ActionBeforeFileReplication)
	run = w.start(t, "selected")
	ctx, cancel := context.WithCancel(t.Context())
	g.decide = func(artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
		cancel()
		return artifactsapi.GateDecision{}, context.Canceled
	}
	var err error
	for range 10 {
		if run, err = w.push.Step(ctx, run.Reference, func(context.Context) error { return nil }); err != nil {
			break
		}
	}
	storekit.WantErr(t, err, context.Canceled)
	if w.puts != 0 || w.items(t, run)["upload selected/one.pkg"].Phase != model.PushIntent {
		t.Fatal("a cancelled gate settled or sent the item")
	}
}

// TestUnitPushWorkersCrashAsksAgain: nothing records that the gate was
// asked, so an attempt that ends between the gate and the mutation asks
// again on the next one, and the item lands once.
func TestUnitPushWorkersCrashAsksAgain(t *testing.T) {
	w := newPushWorld(t)
	w.addSource("selected/one.pkg", "content")
	g := w.gate(artifactsapi.ActionBeforeFileReplication)
	w.putBeforeError = errPushLostAck
	run := w.start(t, "selected")
	var err error
	for range 10 {
		if run, err = w.push.Step(t.Context(), run.Reference, func(context.Context) error { return nil }); err != nil {
			break
		}
	}
	storekit.WantErr(t, err, errPushLostAck)
	w.putBeforeError = nil
	run = w.finish(t, run)
	wantOutcome(t, w.items(t, run), "upload selected/one.pkg", model.PushSucceeded, "")
	if len(g.asked) != 2 || w.puts != 1 {
		t.Fatal("the retry did not ask the gate again, or sent twice", len(g.asked), w.puts)
	}
}
