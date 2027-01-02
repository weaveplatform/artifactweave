package sqlite_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
)

// heldWriter is a transaction that holds SQLite's writer, with eight more
// queued behind it. release lets them all finish and reports what failed; the
// test defers it, because its context must still be live then.
type heldWriter struct {
	release func()
	// committed counts the queued writers that got past the held one.
	committed *atomic.Int32
}

// holdWriter returns once the writer is held and all eight others queue. s
// must wait queueTimeout for a lock.
func holdWriter(t *testing.T, s *appsql.Store) heldWriter {
	t.Helper()
	ctx := t.Context()
	holding, release := make(chan struct{}), make(chan struct{})
	failed := make(chan error, 9)
	var writers sync.WaitGroup
	writers.Go(func() {
		err := s.Tx(ctx, func(ctx context.Context) error {
			if err := s.WorkQueue().Enqueue(ctx, "maven", "held", nil, time.Now()); err != nil {
				return err //nolint:wrapcheck // the test reports it
			}
			close(holding)
			<-release
			return nil
		})
		if err != nil {
			failed <- fmt.Errorf("held writer: %w", err)
		}
	})
	select {
	case <-holding:
	case err := <-failed:
		t.Fatal(err)
	}
	w := heldWriter{committed: &atomic.Int32{}, release: func() {
		close(release)
		writers.Wait()
		close(failed)
		for err := range failed {
			t.Error(err)
		}
	}}
	for i := range 8 {
		writers.Go(func() {
			err := s.Tx(ctx, func(ctx context.Context) error {
				//nolint:wrapcheck // the test reports it
				return s.WorkQueue().Enqueue(ctx, "maven", fmt.Sprintf("queued-%d", i), nil, time.Now())
			})
			if err != nil {
				failed <- fmt.Errorf("queued writer %d: %w", i, err)
				return
			}
			w.committed.Add(1)
		})
	}
	// A queued writer holds its connection while its BEGIN IMMEDIATE waits
	// for the held writer, so nine connections in use means all eight queue.
	for s.DB().Stats().InUse < 9 {
		select {
		case err := <-failed:
			w.release()
			t.Fatal(err)
		case <-time.After(time.Millisecond):
		}
	}
	return w
}
