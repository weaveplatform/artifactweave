package distfed_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// The dispatcher checks the peer's position with an empty push once it has
// sent the status. Its acknowledgement already permits pruning and retirement.
type delayedCheck struct {
	streamsync.Remote
	beforeReply func() error
}

func (r delayedCheck) Push(ctx context.Context, p model.Peer, b streamsync.Batch) (outbox.StreamPosition, error) {
	at, err := r.Remote.Push(ctx, p, b)
	if err == nil && len(b.Entries) == 0 && !b.DivergenceNotice {
		err = r.beforeReply()
	}
	return at, err
}

// When verification and cursor movement share a transaction, the first
// possible retirement after reading the head is after that transaction.
type retireAtHead struct {
	store
	afterRead func()
}

func (s *retireAtHead) Outbox() outbox.OutboxStore {
	return retireOutbox{s.store.Outbox(), s}
}

type retireOutbox struct {
	outbox.OutboxStore
	s *retireAtHead
}

func (o retireOutbox) Head(ctx context.Context, origin, stream string) (outbox.StreamHead, error) {
	h, err := o.OutboxStore.Head(ctx, origin, stream)
	if fn := o.s.afterRead; fn != nil {
		o.s.afterRead = nil
		o.s.AfterCommit(ctx, fn)
	}
	return h, err
}

func TestUnitDistributionPositionCheckAfterRetirement(t *testing.T) {
	for _, tc := range []struct {
		name      string
		afterHead bool
		err       error
	}{
		{"answered", false, nil},
		{"verifying", true, nil},
		{"reply lost", false, errDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			w, src, edge := cluster(t)
			stream := src.open(1003, edge, releasesapi.PriorityHigh)
			src.fill(stream, "content")
			if err := src.engine.Dispatch(ctx, edge.id, stream); err != nil {
				t.Fatal(err)
			}
			checkForgotten := func() {
				t.Helper()
				if len(edge.jobs()) != 0 || edge.applier.keeps(src.id, stream) {
					t.Fatal("edge kept the job or receipt")
				}
				if cursors := must(edge.store.Outbox().Cursors(ctx, src.id)); len(cursors) != 0 {
					c := cursors[0]
					t.Errorf("orphan cursor: acked=%d failed=%t diverged=%t", c.AckedSeq, c.LastError != "", !c.DivergedAt.IsZero())
				}
				if slices.Contains(must(edge.store.Outbox().Streams(ctx, edge.id)), stream) {
					t.Error("edge kept the stream identity")
				}
				forgotten(t, stream, edge, src)
			}
			delayed := false
			st := &retireAtHead{store: edge.store}
			edge.engine.Store = st
			retire := func() {
				if c := must(edge.store.Outbox().Cursor(ctx, src.id, stream)); c.AckedSeq != 1 {
					t.Fatal("status not yet acknowledged")
				}
				if err := src.transport.Close(ctx, stream); err != nil {
					t.Fatal(err)
				}
				w.tidy(t)
				checkForgotten()
				delayed = true
			}
			edge.engine.Remote = delayedCheck{edge.engine.Remote, func() error {
				if tc.afterHead {
					st.afterRead = retire
				} else {
					retire()
				}
				return tc.err
			}}
			err := edge.engine.Dispatch(ctx, src.id, stream)
			if !delayed || !errors.Is(err, tc.err) {
				t.Fatalf("delayed=%t dispatch error=%v", delayed, err)
			}
			w.tidy(t)
			checkForgotten()
			if got := src.sink.all(); len(got) != 1 || !reflect.DeepEqual(got[0], received{edge.id, stream, statusOK}) {
				t.Fatal("source did not keep exactly one completed status")
			}
		})
	}
}

type retireBeforeTx struct {
	store
	retire func()
}

func (s *retireBeforeTx) Tx(ctx context.Context, fn func(context.Context) error) error {
	if retire := s.retire; retire != nil {
		s.retire = nil
		retire()
	}
	return s.store.Tx(ctx, fn)
}

func TestUnitDistributionPullAfterRetirement(t *testing.T) {
	ctx := t.Context()
	w, src, edge, stream := delivered(t)
	caller := must(edge.store.Peers().Get(ctx, src.id))
	at := must(src.store.Outbox().Applied(ctx, edge.id, stream)).Position()
	// The pull was admitted before retirement, but its acknowledgement
	// transaction starts after the edge has forgotten the stream.
	edge.engine.Store = &retireBeforeTx{edge.store, func() { w.tidy(t) }}
	_, err := edge.engine.Events(ctx, caller, stream, at, 1)
	if !errors.Is(err, streamsync.ErrNoStream) {
		t.Error("pull was not refused as a retired stream")
	}
	if len(edge.jobs()) != 0 || len(must(edge.store.Outbox().Cursors(ctx, src.id))) != 0 ||
		slices.Contains(must(edge.store.Outbox().Streams(ctx, edge.id)), stream) {
		t.Error("pull left records after retirement")
	}
}
