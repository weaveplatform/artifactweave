package replication_test

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
)

// On an edge a replication's create and update are refused and the stored
// configuration stays as it was.
func TestUnitReplicationEdgeRefusesSaves(t *testing.T) {
	w, ctx := newWorld(), t.Context()
	in := replication.Input{URL: ptr("https://target.example/artifactory/destination"), Enabled: ptr(true)}
	must(t, w.service.Replace(ctx, "local", in))
	before := stored(t, w, "local")
	w.service.EdgeRole = true
	if err := w.service.Replace(ctx, "local", in); !errors.Is(err, replication.ErrEdge) {
		t.Fatalf("replace: %v", err)
	}
	if err := w.service.Update(ctx, "local", replication.Input{Enabled: ptr(false)}); !errors.Is(err, replication.ErrEdge) {
		t.Fatalf("update: %v", err)
	}
	if err := w.service.Replace(ctx, "remote", replication.Input{Enabled: ptr(true)}); !errors.Is(err, replication.ErrEdge) {
		t.Fatalf("a new pull replication: %v", err)
	}
	if after := stored(t, w, "local"); after != before {
		t.Fatal("a refused save changed the stored configuration")
	}
	if _, err := w.service.Get(ctx, "local"); err != nil {
		t.Fatalf("an edge still reads what it keeps: %v", err)
	}
}

// On an edge no run is admitted, manually or by a driver, and a run queued
// before the role came on is left as it was.
func TestUnitReplicationEdgeRunsNothing(t *testing.T) {
	for _, direction := range []model.ReplicationDirection{model.ReplicationPush, model.ReplicationPull} {
		t.Run(string(direction), func(t *testing.T) {
			w := newExecutionWorld(t, direction)
			w.worker.Configurations.EdgeRole = true
			must(t, w.worker.Execute(t.Context(), w.item))
			run, err := w.db.Executions().Run(t.Context(), w.run.Reference)
			must(t, err)
			if run.Phase == model.ExecutionComplete || run.Phase == model.ExecutionAborted {
				t.Fatalf("the queued run moved to %s", run.Phase)
			}
			if direction == model.ReplicationPush && len(w.push.targetBodies) != 0 {
				t.Fatal("an edge pushed")
			}
			if direction == model.ReplicationPull && w.pull.fetches != 0 {
				t.Fatal("an edge pulled")
			}
		})
	}

	_, _, coordinator, ctx := coordinatorFixture(t, "local", false)
	coordinator.Configurations.EdgeRole = true
	if _, err := coordinator.Execute(ctx, "local", "selected"); !errors.Is(err, replication.ErrEdge) {
		t.Fatalf("manual run: %v", err)
	}

	p, ctx, _ := newPullWorld(t, false)
	p.driver.Configurations.EdgeRole = true
	target := stored(t, p.world, "remote")
	if _, err := p.driver.Start(ctx, replication.PullRequest{
		ID: "edge-pull", TargetKey: target.Key, TargetRevision: target.Revision, Root: "selected",
	}, nil); !errors.Is(err, replication.ErrEdge) {
		t.Fatalf("pull start: %v", err)
	}

	push := newPushWorld(t)
	push.push.Configurations.EdgeRole = true
	pushTarget := stored(t, push.world, "local")
	if _, err := push.push.Start(ctx, replication.PushRequest{
		ID: "edge-push", TargetKey: pushTarget.Key, TargetRevision: pushTarget.Revision, Root: "selected",
	}, nil); !errors.Is(err, replication.ErrEdge) {
		t.Fatalf("push start: %v", err)
	}
}
