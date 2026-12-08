package federation_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/gate"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// replicationEngine stands in for the workers engine behind the real gate:
// it records each payload, refuses files ending in .secret and every
// delete, and times out every property run.
type replicationEngine struct {
	mu       sync.Mutex
	payloads map[string][]map[string]any
}

func (e *replicationEngine) Run(_ context.Context, w wmodel.Worker, _ wmodel.WorkerTrigger, payload json.RawMessage, _ execute.RunOptions) (wmodel.Outcome, error) {
	var data map[string]any
	if err := json.Unmarshal(payload, &data); err != nil {
		return wmodel.Outcome{}, err
	}
	e.mu.Lock()
	e.payloads[string(w.Action)] = append(e.payloads[string(w.Action)], data)
	e.mu.Unlock()
	path, _ := data["metadata"].(map[string]any)["repoPath"].(map[string]any)["path"].(string)
	switch {
	case w.Action == "BEFORE_PROPERTY_REPLICATION":
		return wmodel.Outcome{ErrorCode: wmodel.CodeExecutionTimeout, ErrorMessage: "timed out", Ran: true}, nil
	case w.Action == "BEFORE_DELETE_REPLICATION", strings.HasSuffix(path, ".secret"):
		return wmodel.Outcome{Decision: wmodel.Stop, Message: "not to " + path, Ran: true}, nil
	}
	return wmodel.Outcome{Decision: wmodel.Proceed, Ran: true}, nil
}

func TestAccSinglePushWorkersSQLite(t *testing.T) {
	t.Parallel()
	qualifyPushWorkers(t, newPushWorld(t, "sqlite", "", "", "generic"))
}

func TestAccSinglePushWorkersPostgres(t *testing.T) {
	t.Parallel()
	dsn := sqltest.PostgresDSN(t)
	qualifyPushWorkers(t, newPushWorld(t, "postgres", sqltest.ScratchDSN(t, dsn), sqltest.ScratchDSN(t, dsn), "generic"))
}

// qualifyPushWorkers runs the replication before-actions (HOOK-12) through
// the workers gate over the source's real store, with a fake engine, from
// the source process to a separate target process: a BEFORE_FILE_REPLICATION
// STOP leaves the file off the target and the run goes on; a
// BEFORE_DELETE_REPLICATION STOP keeps the target's file after syncDeletes;
// a BEFORE_PROPERTY_REPLICATION worker that times out lets the properties
// through; each refused item is skipped with worker_refused.
func qualifyPushWorkers(t *testing.T, w *pushWorld) {
	t.Helper()
	if push, err := w.runtime.Federation.Pusher(); err != nil || push.Gate == nil {
		t.Fatal("the runtime opened single push without the workers gate", err)
	}
	for name, body := range map[string]string{"selected/a.secret": "secret bytes", "selected/b.bin": "public bytes"} {
		w.request(w.source, http.MethodPut, itemRoute("source", name), body, http.StatusCreated)
	}
	w.request(w.source, http.MethodPut, "/artifactory/api/storage/source/selected/b.bin?properties=quality=verified", "", http.StatusNoContent)
	w.request(w.target, http.MethodPut, itemRoute("target", "selected/stale.bin"), "stale bytes", http.StatusCreated)

	for key, action := range map[string]string{
		"file-guard": "BEFORE_FILE_REPLICATION", "delete-guard": "BEFORE_DELETE_REPLICATION", "property-slow": "BEFORE_PROPERTY_REPLICATION",
	} {
		if err := w.runtime.Store.Workers().Create(t.Context(), wmodel.Worker{
			Key: key, Action: wmodel.WorkerAction(action), Enabled: true,
			Filter:     wmodel.WorkerFilter{Present: true, RepoKeys: []string{"source"}},
			SourceCode: "export default async () => ({ status: 1, message: '' });",
		}); err != nil {
			t.Fatal(err)
		}
	}
	engine := &replicationEngine{payloads: map[string][]map[string]any{}}
	workersGate := gate.New(gate.Deps{Store: w.runtime.Store, Runner: engine})
	if err := workersGate.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}

	w.configure("**", "", true, true)
	push, run := w.start("worker-gated", "selected")
	push.Gate = workersGate
	items := w.finish(push, run)
	outcomes := map[string]string{}
	for _, item := range items {
		outcomes[string(item.Action)+" "+item.Path] = string(item.Outcome) + " " + item.Reason
	}
	for key, want := range map[string]string{
		"upload selected/a.secret":  string(model.PushSkipped) + " " + replication.ReasonWorkerRefused,
		"upload selected/b.bin":     string(model.PushSucceeded) + " ",
		"delete selected/stale.bin": string(model.PushSkipped) + " " + replication.ReasonWorkerRefused,
	} {
		if outcomes[key] != want {
			t.Fatalf("%s: %q, want %q (all %v)", key, outcomes[key], want, outcomes)
		}
	}
	w.request(w.target, http.MethodGet, itemRoute("target", "selected/a.secret"), "", http.StatusNotFound)
	if data, _ := w.request(w.target, http.MethodGet, itemRoute("target", "selected/b.bin"), "", http.StatusOK); string(data) != "public bytes" {
		t.Fatal("the proceeding file did not land")
	}
	if data, _ := w.request(w.target, http.MethodGet, itemRoute("target", "selected/stale.bin"), "", http.StatusOK); string(data) != "stale bytes" {
		t.Fatal("a refused delete removed the target's file")
	}
	data, _ := w.request(w.target, http.MethodGet, "/artifactory/api/storage/target/selected/b.bin?properties", "", http.StatusOK)
	var properties struct {
		Properties map[string][]string `json:"properties"`
	}
	if json.Unmarshal(data, &properties) != nil || !slices.Equal(properties.Properties["quality"], []string{"verified"}) {
		t.Fatalf("a failed property worker held the properties back: %s", data)
	}

	files := engine.payloads["BEFORE_FILE_REPLICATION"]
	if len(files) != 2 {
		t.Fatalf("file payloads %v", files)
	}
	target, _ := files[0]["targetInfo"].(map[string]any)
	user, _ := files[0]["userContext"].(map[string]any)
	metadata, _ := files[0]["metadata"].(map[string]any)
	if target["instanceUrl"] != w.bridge.URL+"/artifactory" || target["repoKey"] != "target" ||
		user["id"] != "replica-reader" || metadata["repoType"] != float64(1) {
		t.Fatalf("payload %v", files[0])
	}
	if raw, _ := json.Marshal(engine.payloads); strings.Contains(string(raw), `"pw"`) || strings.Contains(string(raw), "receiver") {
		t.Fatal("a worker payload carries the target's credentials")
	}
	if len(engine.payloads["BEFORE_DELETE_REPLICATION"]) != 1 || len(engine.payloads["BEFORE_PROPERTY_REPLICATION"]) != 1 {
		t.Fatalf("payloads %v", engine.payloads)
	}
}
