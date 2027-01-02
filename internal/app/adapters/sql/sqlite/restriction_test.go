package sqlite_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// queueTimeout is the busy timeout the queued writers wait out. They must
// still be waiting when the last lookup returns, however slowly a loaded host
// under -race runs the lookups, so it is far above the default 10 s: a writer
// that gave up would hand its connection back, and the lookups would run
// beside fewer writers than the test claims (issue 2294).
const queueTimeout = 10 * time.Minute

// The API restriction lookup runs on every authenticated request under a
// 500 ms deadline, and on a loaded SQLite peer it missed it and answered 503
// (issue 2066). It is a plain read, which WAL lets run beside the writer;
// what it waited for was a connection, because the pool kept two idle ones
// and every burst reopened the rest, one schema parse at a time. The test
// holds the writer, waits until eight more writers hold connections queued
// behind it, and has sixteen callers look restrictions up twenty times each.
//
// It proves the property by order, not by a clock, because a 500 ms bound
// failed under -race on a loaded host (issue 2294): every lookup answers
// while the held writer is still inside its transaction and no queued writer
// has committed, so none waited for the writer; none waited for a pool
// connection; and none needed a connection the pool had closed. A lookup that
// did queue behind the writer could not return before release, so the test
// would hang to its timeout with that lookup in the goroutine dump.
func TestAccAPIRestrictionLookupBesideTheWriter(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "aw.db"), sqlite.Options{BusyTimeout: queueTimeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	w := holdWriter(t, s)
	defer w.release()

	var readers sync.WaitGroup
	for i := range 16 {
		readers.Go(func() {
			for range 20 {
				_, err := s.APIRestrictions().Get(ctx, fmt.Sprintf("user-%d", i))
				if !errors.Is(err, kernel.ErrNotFound) {
					t.Errorf("restriction lookup beside the writer: %v; want not found", err)
					return
				}
			}
		})
	}
	readers.Wait()
	stats := s.DB().Stats()
	if n := w.committed.Load(); n != 0 {
		t.Errorf("%d queued writers committed before the lookups returned; want none, with the writer held throughout", n)
	}
	if stats.WaitCount != 0 {
		t.Errorf("lookups waited %d times for a pool connection; want none", stats.WaitCount)
	}
	if stats.MaxIdleClosed != 0 {
		t.Errorf("the pool closed %d connections past its idle limit during the lookups; want none", stats.MaxIdleClosed)
	}
}
