package gate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// replicationPoints is where each replication before-action is asked
// (HOOK-12). BEFORE_STATISTICS_REPLICATION has no point yet: statistics
// replication is refused at admission, and P37 owns its producer.
var replicationPoints = map[string]string{
	artapi.ActionBeforeDirectoryReplication:  "federation/core/replication Push.item, a folder before its upload",
	artapi.ActionBeforeFileReplication:       "federation/core/replication Push.item, a file before its upload",
	artapi.ActionBeforePropertyReplication:   "federation/core/replication Push.item, before connection.Properties",
	artapi.ActionBeforeDeleteReplication:     "federation/core/replication Push.delete, before connection.Delete",
	artapi.ActionBeforeStatisticsReplication: "P37: statistics synchronisation",
}

// TestUnitGateReplicationActions: every catalogue action named for
// replication has a point in replicationPoints, returns the bare statuses
// and runs through the gate like any other before-action: selected by the
// source repository's key or by anyLocal, with JFrog's payload, its STOP
// refusing and its WARN naming the worker.
func TestUnitGateReplicationActions(t *testing.T) {
	var named []string
	for _, a := range catalogue.All() {
		if strings.HasSuffix(a.Name, "_REPLICATION") {
			named = append(named, a.Name)
			if got := strings.Join(a.Statuses(), ","); got != "PROCEED,STOP,WARN" {
				t.Errorf("%s statuses %s", a.Name, got)
			}
			if a.FilterType != catalogue.FilterRepo || a.Async {
				t.Errorf("%s: filter %v, async %v", a.Name, a.FilterType, a.Async)
			}
		}
	}
	slices.Sort(named)
	var points []string
	for a := range replicationPoints {
		points = append(points, a)
	}
	slices.Sort(points)
	if !slices.Equal(named, points) {
		t.Fatalf("catalogue %v, points %v", named, points)
	}

	for _, action := range points {
		t.Run(action, func(t *testing.T) {
			st := newStore()
			bind := func(w *model.Worker) { w.Action = model.WorkerAction(action) }
			save(t, st, "a-source", model.WorkerFilter{Present: true, RepoKeys: []string{"libs-local"}, IncludePatterns: []string{"**/*.secret"}}, bind)
			save(t, st, "b-locals", model.WorkerFilter{Present: true, AnyLocal: on(true)}, bind)
			save(t, st, "c-other", model.WorkerFilter{Present: true, RepoKeys: []string{"other-local"}}, bind)
			runner := &fakeRunner{answers: map[string]func() (model.Outcome, error){
				"a-source": func() (model.Outcome, error) {
					return model.Outcome{Decision: model.Stop, Message: "no secrets", Ran: true}, nil
				},
				"b-locals": func() (model.Outcome, error) { return model.Outcome{Decision: model.Warn, Ran: true}, nil },
			}}
			g := New(Deps{Store: st, Runner: runner})
			if err := g.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !g.Wants(action, "libs-local", "a/b.secret") || g.Wants(artapi.ActionBeforeDownload, "libs-local", "a/b.secret") {
				t.Fatal("Wants does not answer by the replication action")
			}
			req := func(p string) artapi.GateRequest {
				return artapi.GateRequest{
					Action: action, RepoKey: "libs-local", Path: p, Principal: kernel.Principal{Name: "author"},
					Payload: artapi.ReplicationPayload{
						Metadata:    artapi.ReplicationMetadata{RepoPath: artapi.NewGateRepoPath("libs-local", p, false), RepoType: artapi.GateRepoTypeLocal},
						UserContext: artapi.NewGateUserContext(kernel.Principal{Name: "author"}),
						TargetInfo:  artapi.ReplicationTargetInfo{InstanceURL: "https://replica.example.com/artifactory", RepoKey: "libs-replica"},
					},
				}
			}
			d, err := g.Before(t.Context(), req("a/b.secret"))
			if err != nil || d.Outcome != artapi.GateRefuse || d.Worker != "a-source" || d.Message != "no secrets" {
				t.Fatalf("stop: %+v %v", d, err)
			}
			var payload map[string]any
			if json.Unmarshal(runner.payload, &payload) != nil || payload["metadata"] == nil || payload["userContext"] == nil ||
				payload["targetInfo"].(map[string]any)["repoKey"] != "libs-replica" {
				t.Fatalf("payload %s", runner.payload)
			}
			runner.ran = nil
			d, err = g.Before(t.Context(), req("a/b.jar"))
			if err != nil || d.Outcome != artapi.GateWarn || !slices.Equal(d.Warned, []string{"b-locals"}) ||
				d.Message != "Worker 'b-locals' returned a warning" || strings.Join(runner.ran, ",") != "b-locals" {
				t.Fatalf("warn: %+v %v ran %v", d, err, runner.ran)
			}
		})
	}
}
