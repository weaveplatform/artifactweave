package sql_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

const (
	cloneOld  = "jfrt@00000000-0000-4000-8000-000000000001"
	cloneNew  = "jfrt@00000000-0000-4000-8000-000000000002"
	clonePeer = "jfrt@00000000-0000-4000-8000-000000000003"
)

// The platform's clone hook moves the module event stream to the clone's
// origin with its consumer's position, and discards every peer stream and
// the peer, replication and distribution work.
func TestAccPrepareClone(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{platsql.Module}, func(db *dialect.Store) *platsql.Store { return platsql.New(db) },
		func(t *testing.T, newStore func(*testing.T) *platsql.Store) {
			s := newStore(t)
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			ev := s.Events()
			for _, key := range []string{"a", "b", "c"} {
				if _, err := ev.AppendEvent(ctx, outbox.Event{Origin: cloneOld, Topic: "artifact.deployed", Key: key, At: now}); err != nil {
					t.Fatal(err)
				}
			}
			pos, err := ev.RegisterConsumer(ctx, cloneOld, "webhooks")
			must(t, err)
			must(t, ev.Ack(ctx, pos, pos.Seq+1))
			ob := s.Outbox()
			_, err = ob.Append(ctx, outbox.OutboxEntry{Origin: cloneOld, Stream: "repo:fed", EventType: "item.put", Time: outbox.HLC{Wall: 1}})
			must(t, err)
			must(t, ob.SetApplied(ctx, outbox.AppliedMarker{Origin: clonePeer, Stream: "repo:fed", LastSeq: 4}))
			must(t, ob.RaiseCursor(ctx, clonePeer, "repo:fed", 1, 1, now))
			_, err = ob.RecordFailedFetch(ctx, outbox.FailedBlobFetch{Stream: "repo:fed", SHA256: strings.Repeat("a", 64)})
			must(t, err)
			q := s.WorkQueue()
			for _, kind := range []string{"federation.peer-probe", "replication:run", "releases.receive-bundle", "workers.run-after"} {
				must(t, q.Enqueue(ctx, kind, "k", nil, now))
			}
			dispatch := events.WorkKind("webhooks")
			must(t, q.Enqueue(ctx, dispatch, cloneOld, nil, now))

			var r instance.CloneReport
			c := instance.Clone{Old: instance.InstanceIdentity{InstanceID: cloneOld}, New: instance.InstanceIdentity{InstanceID: cloneNew}}
			must(t, s.Tx(ctx, func(ctx context.Context) error {
				return s.PrepareClone(ctx, c, []string{"federation.", "replication:", "releases.receive-bundle"}, &r)
			}))

			if _, _, err := ev.Next(ctx, cloneOld, "webhooks", 10); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("the original's origin still has its consumer: %v", err)
			}
			batch, at, err := ev.Next(ctx, cloneNew, "webhooks", 10)
			must(t, err)
			if at.Seq != 1 || len(batch) != 2 || batch[0].Key != "b" || batch[1].Origin != cloneNew {
				t.Fatalf("moved consumer at %+v with %+v", at, batch)
			}
			if _, err := ev.AppendEvent(ctx, outbox.Event{Origin: cloneNew, Topic: "artifact.deployed", Key: "d", At: now}); err != nil {
				t.Fatal(err)
			}
			if head, err := ob.Head(ctx, cloneNew, outbox.ModuleEventStream); err != nil || head.LastSeq != 4 {
				t.Fatalf("module stream after the move continues at %+v %v", head, err)
			}
			if entries, err := ob.Read(ctx, cloneOld, "repo:fed", 0, 10); err != nil || len(entries) != 0 {
				t.Fatalf("peer stream entries left: %+v %v", entries, err)
			}
			if head, err := ob.Head(ctx, cloneOld, "repo:fed"); err != nil || head.LastSeq != 0 || head.StreamID != "" {
				t.Fatalf("peer stream sequence left: %+v %v", head, err)
			}
			if cursors, err := ob.Cursors(ctx, ""); err != nil || len(cursors) != 0 {
				t.Fatalf("peer cursors left: %+v %v", cursors, err)
			}
			if m, err := ob.Applied(ctx, clonePeer, "repo:fed"); err != nil || m.LastSeq != 0 {
				t.Fatalf("applied position left: %+v %v", m, err)
			}
			if f, err := ob.FailedFetches(ctx, ""); err != nil || len(f) != 0 {
				t.Fatalf("failed fetches left: %+v %v", f, err)
			}
			for kind, kept := range map[string]bool{
				"federation.peer-probe": false, "replication:run": false, "releases.receive-bundle": false, "workers.run-after": true,
			} {
				_, err := q.Get(ctx, kind, "k")
				if kept != (err == nil) {
					t.Fatalf("work %s kept %v: %v", kind, kept, err)
				}
			}
			if _, err := q.Get(ctx, dispatch, cloneNew); err != nil {
				t.Fatalf("the consumer's dispatch work under the clone's origin: %v", err)
			}
			if _, err := q.Get(ctx, dispatch, cloneOld); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("the consumer's dispatch work under the original's origin: %v", err)
			}
			for label, want := range map[string]int64{
				"peer stream entries": 1, "peer stream sequences": 1, "peer cursors": 1, "applied peer positions": 1,
				"failed blob fetches": 1, "queued peer, replication and distribution work": 3,
			} {
				if got, ok := r.Counted(instance.CloneDiscarded, label); !ok || got != want {
					t.Fatalf("%s: %d (%v), want %d", label, got, ok, want)
				}
			}
		}, sqltest.WithPostgres())
}

// A failed statement stops the hook with its error.
func TestAccPrepareCloneFails(t *testing.T) {
	c := instance.Clone{Old: instance.InstanceIdentity{InstanceID: cloneOld}, New: instance.InstanceIdentity{InstanceID: cloneNew}}
	for _, f := range []struct{ op, table string }{
		{"INSERT", "outbox_sequences"},
		{"UPDATE", "outbox_consumers"},
		{"UPDATE", "outbox"},
		{"DELETE", "outbox_sequences"},
		{"DELETE", "peer_cursors"},
		{"UPDATE", "work_items"},
		{"DELETE", "work_items"},
	} {
		t.Run(f.op+" "+f.table, func(t *testing.T) {
			s := platsql.New(sqltest.OpenSQLite(t, platsql.Module))
			ctx := t.Context()
			must(t, s.WorkQueue().Enqueue(ctx, "federation.peer-probe", "k", nil, time.Now()))
			must(t, s.WorkQueue().Enqueue(ctx, events.WorkKind("webhooks"), cloneOld, nil, time.Now()))
			// SQLite's triggers fire per row, so every table holds one.
			_, err := s.Events().AppendEvent(ctx, outbox.Event{Origin: cloneOld, Topic: "artifact.deployed", Key: "a", At: time.Now()})
			must(t, err)
			_, err = s.Events().RegisterConsumer(ctx, cloneOld, "webhooks")
			must(t, err)
			must(t, s.Outbox().RaiseCursor(ctx, clonePeer, "repo:fed", 1, 1, time.Now()))
			sqltest.Exec(t, s.DB(), sqltest.FailTrigger(f.op, f.table))
			var r instance.CloneReport
			if err := s.PrepareClone(ctx, c, []string{"federation."}, &r); err == nil {
				t.Fatalf("a failing %s on %s did not stop the hook", f.op, f.table)
			}
		})
	}
	s := platsql.New(sqltest.OpenSQLite(t, platsql.Module))
	must(t, s.Close())
	if _, err := s.LeasedWork(t.Context(), time.Now()); err == nil {
		t.Fatal("LeasedWork on a closed database")
	}
	var r instance.CloneReport
	if err := s.PrepareClone(t.Context(), c, nil, &r); err == nil {
		t.Fatal("PrepareClone on a closed database")
	}
}

// LeasedWork names each work item a process still holds, and not one whose
// lease has ended.
func TestAccLeasedWork(t *testing.T) {
	s := platsql.New(sqltest.OpenSQLite(t, platsql.Module))
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	q := s.WorkQueue()
	must(t, q.Enqueue(ctx, "federation.stream-send", "repo:fed", nil, now.Add(-time.Hour)))
	if _, err := q.Lease(ctx, work.WorkLease{Holder: "node-1", Limit: 1, Until: now.Add(time.Minute), Now: now}); err != nil {
		t.Fatal(err)
	}
	held, err := s.LeasedWork(ctx, now)
	must(t, err)
	want := "work item federation.stream-send repo:fed is leased by node-1 until " + now.Add(time.Minute).Format(time.RFC3339)
	if !slices.Equal(held, []string{want}) {
		t.Fatalf("held %q, want %q", held, want)
	}
	if held, err := s.LeasedWork(ctx, now.Add(2*time.Minute)); err != nil || len(held) != 0 {
		t.Fatalf("an ended lease is held: %q %v", held, err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
