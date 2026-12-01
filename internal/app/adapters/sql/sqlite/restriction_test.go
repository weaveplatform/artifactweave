package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// restrictionDeadline is the deadline the API restriction middleware gives
// its lookup (accesshttp's CheckAPIRestriction).
const restrictionDeadline = 500 * time.Millisecond

// The API restriction lookup runs on every authenticated request under a
// 500 ms deadline, and on a loaded SQLite peer it missed it and answered 503
// (issue 2066). It is a plain read, which WAL lets run beside the writer;
// what it waited for was a connection, because the pool kept two idle ones
// and every burst reopened the rest, one schema parse at a time. The test
// holds the writer, queues eight more writers behind it, and has sixteen
// callers look restrictions up twenty times each: every lookup must finish
// inside the deadline, and none may need a connection the pool closed.
func TestAccAPIRestrictionLookupBesideTheWriter(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "aw.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	holding, release := make(chan struct{}), make(chan struct{})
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
			t.Errorf("held writer: %v", err)
		}
	})
	<-holding
	for i := range 8 {
		writers.Go(func() {
			err := s.Tx(ctx, func(ctx context.Context) error {
				//nolint:wrapcheck // the test reports it
				return s.WorkQueue().Enqueue(ctx, "maven", fmt.Sprintf("queued-%d", i), nil, time.Now())
			})
			if err != nil {
				t.Errorf("queued writer %d: %v", i, err)
			}
		})
	}

	var readers sync.WaitGroup
	for i := range 16 {
		readers.Go(func() {
			for range 20 {
				lookup, cancel := context.WithTimeout(ctx, restrictionDeadline)
				_, err := s.APIRestrictions().Get(lookup, fmt.Sprintf("user-%d", i))
				cancel()
				if !errors.Is(err, kernel.ErrNotFound) {
					t.Errorf("restriction lookup beside the writer: %v; want not found in time", err)
					return
				}
			}
		})
	}
	readers.Wait()
	closed := s.DB().Stats().MaxIdleClosed
	close(release)
	writers.Wait()
	if closed != 0 {
		t.Errorf("the pool closed %d connections past its idle limit during the lookups; want none", closed)
	}
}
