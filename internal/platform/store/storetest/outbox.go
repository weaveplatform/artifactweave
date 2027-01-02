package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runOutbox covers the outbox, peer cursors, applied markers and failed blob
// fetches (decision 0021).
func runOutbox(t *testing.T, newStore func(*testing.T) Store) {
	t.Run("Outbox", func(t *testing.T) { testOutbox(t, newStore(t)) })
	t.Run("OutboxConcurrent", func(t *testing.T) { testOutboxConcurrent(t, newStore(t)) })
	t.Run("CursorWritesAreFieldWise", func(t *testing.T) { testCursorWritesAreFieldWise(t, newStore(t)) })
	t.Run("PeerCursors", func(t *testing.T) { testPeerCursors(t, newStore(t)) })
	t.Run("AppliedMarkers", func(t *testing.T) { testAppliedMarkers(t, newStore(t)) })
	t.Run("AppliedMarkersLocked", func(t *testing.T) { testAppliedMarkersLocked(t, newStore(t)) })
	t.Run("FailedFetches", func(t *testing.T) { testFailedFetches(t, newStore(t)) })
	t.Run("StoredErrorTexts", func(t *testing.T) { testStoredErrorTexts(t, newStore(t)) })
	t.Run("Withhold", func(t *testing.T) { testWithhold(t, newStore(t)) })
	t.Run("DeleteStream", func(t *testing.T) { testDeleteStream(t, newStore(t)) })
}

// repoStream and accessStream are the names the federation module gives a
// federated repository's stream and the Access stream. The outbox stores
// any stream name, and the platform may not import the module, so the
// suite spells them out.
func repoStream(repoKey string) string { return "repo:" + repoKey }

const accessStream = "access"

// entry builds an outbox entry; Seq is left for Append to assign.
func entry(origin, stream string, i int) outbox.OutboxEntry {
	return outbox.OutboxEntry{
		Origin: origin,
		Stream: stream,
		Time: outbox.HLC{
			Wall: storekit.At(i).UnixMilli(),
			//nolint:gosec // fixture indexes are small, so the sum fits
			Logical: 4_000_000_000 + uint32(i),
		},
		EventType:  "deployed",
		Payload:    []byte(fmt.Sprintf(`{"path":"a/%d.jar"}`, i)),
		BlobSHA256: fmt.Sprintf("%064x", i),
		BlobSize:   int64(i * 10),
		Created:    storekit.At(i),
	}
}

// seqs returns the sequence numbers of entries.
func seqs(entries []outbox.OutboxEntry) []int64 {
	out := make([]int64, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Seq)
	}
	return out
}

func testOutbox(t *testing.T, s Store) {
	ctx := context.Background()
	ob := s.Outbox()
	origin, other := peerID(1), peerID(2)
	repoA, repoB := repoStream("a"), repoStream("b")

	if seq := storekit.Get[int64](t)(ob.LastSeq(ctx, origin, repoA)); seq != 0 {
		t.Fatalf("LastSeq of an empty stream = %d", seq)
	}
	e1 := entry(origin, repoA, 1)
	got := storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, e1))
	if len(got.ID) != 32 || got.PrevID != "" {
		t.Fatalf("first entry identity %+v", got)
	}
	e1.Seq, e1.ID = 1, got.ID
	h := storekit.Get[outbox.StreamHead](t)(ob.Head(ctx, origin, repoA))
	if h.LastSeq != 1 || h.LastID != e1.ID || len(h.StreamID) != 32 || h.PreviousStreamID != "" {
		t.Fatalf("first head: %+v", h)
	}
	storekit.Same(t, "Append", e1, got)
	e2 := entry(origin, repoA, 2)
	e2.Payload = nil
	second := storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, e2))
	if got := second; got.Seq != 2 || got.PrevID != e1.ID || len(got.ID) != 32 || got.ID == e1.ID {
		t.Fatalf("second Append seq = %d", got.Seq)
	}
	e2.Seq, e2.ID, e2.PrevID = 2, second.ID, e1.ID
	next := storekit.Get[outbox.StreamHead](t)(ob.Head(ctx, origin, repoA))
	if next.StreamID != h.StreamID || next.LastID != e2.ID {
		t.Fatalf("second head: %+v", next)
	}
	renewed := storekit.Get[outbox.StreamHead](t)(ob.RenewStream(ctx, origin, repoA))
	if renewed.PreviousStreamID != h.StreamID || renewed.StreamID == h.StreamID || renewed.LastID != e2.ID || renewed.LastSeq != 2 {
		t.Fatalf("renewed head: %+v", renewed)
	}
	// Streams number independently, per origin.
	for _, e := range []outbox.OutboxEntry{entry(origin, repoB, 3), entry(other, repoA, 4), entry(origin, accessStream, 5)} {
		if got := storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, e)); got.Seq != 1 {
			t.Fatalf("first Append to %s/%s seq = %d", e.Origin, e.Stream, got.Seq)
		}
	}

	read := storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, repoA, 0, 0))
	storekit.Same(t, "Read", []outbox.OutboxEntry{e1, e2}, read)
	read[0].Payload[0] = 'X'
	storekit.Same(t, "Read after mutating a copy", []outbox.OutboxEntry{e1, e2},
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, repoA, 0, 0)))
	storekit.Same(
		t,
		"Read after 1",
		[]outbox.OutboxEntry{e2},
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, repoA, 1, 0)),
	)
	storekit.Same(
		t,
		"Read limit 1",
		[]outbox.OutboxEntry{e1},
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, repoA, 0, 1)),
	)
	storekit.Same(t, "Read past the end", []outbox.OutboxEntry(nil),
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, repoA, 2, 0)))

	storekit.Same(
		t,
		"Streams",
		[]string{accessStream, repoA, repoB},
		storekit.Get[[]string](t)(ob.Streams(ctx, origin)),
	)
	storekit.Same(
		t,
		"Streams of an unknown origin",
		[]string(nil),
		storekit.Get[[]string](t)(ob.Streams(ctx, peerID(9))),
	)

	// Pruning removes entries but never resets numbering.
	if n := storekit.Get[int64](t)(ob.Prune(ctx, origin, repoA, 1)); n != 1 {
		t.Fatalf("Prune = %d", n)
	}
	storekit.Same(
		t,
		"Read after Prune",
		[]int64{2},
		seqs(storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, repoA, 0, 0))),
	)
	if got := storekit.Get[outbox.OutboxEntry](
		t,
	)(
		ob.Append(ctx, entry(origin, repoA, 6)),
	); got.Seq != 3 {
		t.Fatalf("Append after Prune seq = %d, want 3", got.Seq)
	}
	if n := storekit.Get[int64](t)(ob.Prune(ctx, origin, repoA, 100)); n != 2 {
		t.Fatalf("Prune all = %d", n)
	}
	if seq := storekit.Get[int64](t)(ob.LastSeq(ctx, origin, repoA)); seq != 3 {
		t.Fatalf("LastSeq after pruning everything = %d, want 3", seq)
	}
	storekit.Same(
		t,
		"Streams after pruning",
		[]string{accessStream, repoA, repoB},
		storekit.Get[[]string](t)(ob.Streams(ctx, origin)),
	)

	// An append rolled back with its transaction gives its number back.
	err := s.Tx(ctx, func(ctx context.Context) error {
		got, err := ob.Append(ctx, entry(origin, repoA, 7))
		if err != nil {
			return err //nolint:wrapcheck // WantErr reports any error but errBoom
		}
		if got.Seq != 4 {
			t.Errorf("Append in Tx seq = %d, want 4", got.Seq)
		}
		return errBoom
	})
	storekit.WantErr(t, err, errBoom)
	if seq := storekit.Get[int64](t)(ob.LastSeq(ctx, origin, repoA)); seq != 3 {
		t.Fatalf("LastSeq after rollback = %d, want 3", seq)
	}
	storekit.Same(
		t,
		"Read after rollback",
		[]outbox.OutboxEntry(nil),
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, repoA, 3, 0)),
	)
	if got := storekit.Get[outbox.OutboxEntry](
		t,
	)(
		ob.Append(ctx, entry(origin, repoA, 8)),
	); got.Seq != 4 {
		t.Fatalf("Append after rollback seq = %d, want 4", got.Seq)
	}
	//nolint:wrapcheck // each case checks only that the call fails
	failsCancelled(t, map[string]func(context.Context) error{
		"Append":  func(ctx context.Context) error { _, err := ob.Append(ctx, entry(origin, repoA, 9)); return err },
		"Read":    func(ctx context.Context) error { _, err := ob.Read(ctx, origin, repoA, 0, 0); return err },
		"LastSeq": func(ctx context.Context) error { _, err := ob.LastSeq(ctx, origin, repoA); return err },
		"Streams": func(ctx context.Context) error { _, err := ob.Streams(ctx, origin); return err },
		"Prune":   func(ctx context.Context) error { _, err := ob.Prune(ctx, origin, repoA, 1); return err },
	})
	if seq := storekit.Get[int64](t)(ob.LastSeq(ctx, origin, repoA)); seq != 4 {
		t.Fatalf("LastSeq after cancelled calls = %d, want 4", seq)
	}
}

func testOutboxConcurrent(t *testing.T, s Store) {
	ctx := context.Background()
	const workers, each = 8, 10
	origin, stream := peerID(1), repoStream("hot")
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		got []int64
	)
	for w := range workers {
		wg.Go(func() {
			for i := range each {
				e, err := s.Outbox().Append(ctx, entry(origin, stream, w*each+i))
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				got = append(got, e.Seq)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(got)
	wantSeqs := make([]int64, 0, workers*each)
	for i := range workers * each {
		wantSeqs = append(wantSeqs, int64(i+1))
	}
	storekit.Same(t, "concurrent sequence numbers", wantSeqs, got)
	read := storekit.Get[[]outbox.OutboxEntry](t)(s.Outbox().Read(ctx, origin, stream, 0, 1000))
	storekit.Same(t, "Read after concurrent appends", wantSeqs, seqs(read))
}

func testPeerCursors(t *testing.T, s Store) {
	ctx := context.Background()
	ob := s.Outbox()
	_, err := ob.Cursor(ctx, peerID(1), "repo:a")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	c := func(peer int, stream string, acked int64) outbox.PeerCursor {
		return outbox.PeerCursor{
			PeerInstanceID: peerID(
				peer,
			),
			Stream:   stream,
			AckedSeq: acked,
			// Sent past the acknowledgement, as a batch in flight leaves it.
			SentSeq:  acked + 2,
			LastSent: storekit.At(int(acked)),
		}
	}
	p2a, p1b, p1a := c(2, "repo:a", 4), c(1, "repo:b", 2), c(1, "repo:a", 3)
	for _, v := range []outbox.PeerCursor{p2a, p1b, p1a} {
		storekit.Must(t, ob.RaiseCursor(ctx, v.PeerInstanceID, v.Stream, v.AckedSeq, v.SentSeq, v.LastSent))
	}
	storekit.Same(
		t,
		"Cursor",
		p1a,
		storekit.Get[outbox.PeerCursor](t)(ob.Cursor(ctx, peerID(1), "repo:a")),
	)
	storekit.Same(
		t,
		"Cursors",
		[]outbox.PeerCursor{p1a, p1b, p2a},
		storekit.Get[[]outbox.PeerCursor](t)(ob.Cursors(ctx, "")),
	)
	storekit.Same(
		t,
		"Cursors of one peer",
		[]outbox.PeerCursor{p1a, p1b},
		storekit.Get[[]outbox.PeerCursor](t)(ob.Cursors(ctx, peerID(1))),
	)

	p1a.AckedSeq, p1a.SentSeq, p1a.LastSent, p1a.LastError = 9, 12, storekit.At(9), "connection refused"
	storekit.Must(t, ob.RaiseCursor(ctx, p1a.PeerInstanceID, p1a.Stream, p1a.AckedSeq, p1a.SentSeq, p1a.LastSent))
	storekit.Must(t, ob.FailCursor(ctx, p1a.PeerInstanceID, p1a.Stream, p1a.AckedSeq, p1a.LastError))
	storekit.Same(
		t,
		"Cursor after replace",
		p1a,
		storekit.Get[outbox.PeerCursor](t)(ob.Cursor(ctx, peerID(1), "repo:a")),
	)

	storekit.Must(t, ob.DeleteCursor(ctx, peerID(1), "repo:b"))
	storekit.Same(
		t,
		"Cursors after one is deleted",
		[]outbox.PeerCursor{p1a},
		storekit.Get[[]outbox.PeerCursor](t)(ob.Cursors(ctx, peerID(1))),
	)
	storekit.Must(t, ob.DeleteCursor(ctx, peerID(1), "repo:none"))
	storekit.Must(t, ob.DeleteCursors(ctx, peerID(1)))
	storekit.Same(
		t,
		"Cursors after delete",
		[]outbox.PeerCursor{p2a},
		storekit.Get[[]outbox.PeerCursor](t)(ob.Cursors(ctx, "")),
	)
	storekit.Must(t, ob.DeleteCursors(ctx, peerID(7)))
	storekit.Same(
		t,
		"Cursors of a peer with none",
		[]outbox.PeerCursor(nil),
		storekit.Get[[]outbox.PeerCursor](t)(ob.Cursors(ctx, peerID(7))),
	)
}

func testAppliedMarkers(t *testing.T, s Store) {
	ctx := context.Background()
	ob := s.Outbox()
	origin := peerID(1)
	zero := outbox.AppliedMarker{Origin: origin, Stream: "repo:a"}
	storekit.Same(
		t,
		"Applied before any",
		zero,
		storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, origin, "repo:a")),
	)
	storekit.Same(
		t,
		"LockApplied before any",
		zero,
		storekit.Get[outbox.AppliedMarker](t)(ob.LockApplied(ctx, origin, "repo:a")),
	)
	for _, seq := range []int64{5, 7} {
		m := outbox.AppliedMarker{Origin: origin, Stream: "repo:a", LastSeq: seq}
		storekit.Must(t, ob.SetApplied(ctx, m))
		storekit.Same(
			t,
			"Applied",
			m,
			storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, origin, "repo:a")),
		)
		storekit.Same(
			t,
			"LockApplied",
			m,
			storekit.Get[outbox.AppliedMarker](t)(ob.LockApplied(ctx, origin, "repo:a")),
		)
	}
	other := outbox.AppliedMarker{Origin: peerID(2), Stream: "repo:a", LastSeq: 1}
	storekit.Must(t, ob.SetApplied(ctx, other))
	storekit.Same(
		t,
		"Applied of another origin",
		other,
		storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, peerID(2), "repo:a")),
	)
	if m := storekit.Get[outbox.AppliedMarker](
		t,
	)(
		ob.Applied(ctx, origin, "repo:a"),
	); m.LastSeq != 7 {
		t.Fatalf("Applied after another origin's update = %d", m.LastSeq)
	}
}

// testAppliedMarkersLocked applies one origin's stream from concurrent
// transactions, each reading its position with LockApplied and recording
// the next: every transaction must read the position the one before it
// committed, so no two apply the same entry and none is lost. A rolled-back
// transaction leaves the position as it was.
func testAppliedMarkersLocked(t *testing.T, s Store) {
	ctx := context.Background()
	const workers = 8
	origin, stream := peerID(3), repoStream("locked")
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		read []int64
	)
	for range workers {
		wg.Go(func() {
			err := s.Tx(ctx, func(ctx context.Context) error {
				m, err := s.Outbox().LockApplied(ctx, origin, stream)
				if err != nil {
					return fmt.Errorf("lock applied: %w", err)
				}
				mu.Lock()
				read = append(read, m.LastSeq)
				mu.Unlock()
				m.LastSeq++
				if err := s.Outbox().SetApplied(ctx, m); err != nil {
					return fmt.Errorf("set applied: %w", err)
				}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	slices.Sort(read)
	want := make([]int64, 0, workers)
	for i := range workers {
		want = append(want, int64(i))
	}
	storekit.Same(t, "positions read under LockApplied", want, read)
	storekit.Same(
		t,
		"Applied after concurrent appliers",
		outbox.AppliedMarker{Origin: origin, Stream: stream, LastSeq: workers},
		storekit.Get[outbox.AppliedMarker](t)(s.Outbox().Applied(ctx, origin, stream)),
	)
	// errBoom rolls the transaction back after the position moved.
	err := s.Tx(ctx, func(ctx context.Context) error {
		m, err := s.Outbox().LockApplied(ctx, origin, stream)
		if err != nil {
			return fmt.Errorf("lock applied: %w", err)
		}
		m.LastSeq = 99
		if err := s.Outbox().SetApplied(ctx, m); err != nil {
			return fmt.Errorf("set applied: %w", err)
		}
		return errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("rolled-back apply: %v", err)
	}
	storekit.Same(
		t,
		"Applied after a rolled-back apply",
		outbox.AppliedMarker{Origin: origin, Stream: stream, LastSeq: workers},
		storekit.Get[outbox.AppliedMarker](t)(s.Outbox().Applied(ctx, origin, stream)),
	)
	failsCancelled(t, map[string]func(context.Context) error{
		//nolint:wrapcheck // the case checks only that the call fails
		"LockApplied": func(ctx context.Context) error { _, err := s.Outbox().LockApplied(ctx, origin, stream); return err },
	})
}

func testFailedFetches(t *testing.T, s Store) {
	ctx := context.Background()
	ob := s.Outbox()
	f := outbox.FailedBlobFetch{
		Stream: "repo:b", SHA256: fmt.Sprintf("%064x", 2), SHA1: fmt.Sprintf("%040x", 2),
		RepoKey: "b", FirstFailed: storekit.At(1), Failures: 9, LastError: "timeout",
	}
	got := storekit.Get[outbox.FailedBlobFetch](t)(ob.RecordFailedFetch(ctx, f))
	first := f
	first.Failures = 1
	storekit.Same(t, "first RecordFailedFetch", first, got)

	retry := f
	retry.FirstFailed, retry.LastError, retry.SHA1 = storekit.At(5), "404", "ignored"
	got = storekit.Get[outbox.FailedBlobFetch](t)(ob.RecordFailedFetch(ctx, retry))
	second := first
	second.Failures, second.LastError = 2, "404"
	storekit.Same(t, "second RecordFailedFetch", second, got)
	storekit.Must(t, ob.ResetFailedFetch(ctx, f.Stream, f.SHA256))
	storekit.Must(t, ob.RetryFailedFetch(ctx, f.Stream, f.SHA256, "retry timeout"))
	second.Failures, second.LastError = 1, "retry timeout"

	a := outbox.FailedBlobFetch{
		Stream:      "repo:a",
		SHA256:      fmt.Sprintf("%064x", 9),
		FirstFailed: storekit.At(2),
		LastError:   "x",
	}
	b2 := outbox.FailedBlobFetch{
		Stream:      "repo:b",
		SHA256:      fmt.Sprintf("%064x", 1),
		FirstFailed: storekit.At(3),
	}
	for _, v := range []outbox.FailedBlobFetch{a, b2} {
		storekit.Get[outbox.FailedBlobFetch](t)(ob.RecordFailedFetch(ctx, v))
	}
	a.Failures, b2.Failures = 1, 1
	storekit.Same(t, "FailedFetches", []outbox.FailedBlobFetch{a, b2, second},
		storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, "")))
	storekit.Same(t, "FailedFetches of a stream", []outbox.FailedBlobFetch{b2, second},
		storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, "repo:b")))
	for _, tc := range []struct {
		stream        string
		limit, offset int
		want          []outbox.FailedBlobFetch
		more          bool
	}{
		{"", 1, 0, []outbox.FailedBlobFetch{a}, true},
		{"repo:b", 1, 0, []outbox.FailedBlobFetch{b2}, true},
		{"repo:b", 1, 1, []outbox.FailedBlobFetch{second}, false},
		{"", 99, 1, []outbox.FailedBlobFetch{b2, second}, false},
		{"repo:b", 1, int(^uint(0) >> 1), nil, false},
		{"repo:b", int(^uint(0) >> 1), 0, []outbox.FailedBlobFetch{b2, second}, false},
	} {
		got, more, err := ob.FailedFetchPage(ctx, tc.stream, tc.limit, tc.offset)
		storekit.Must(t, err)
		storekit.Same(t, "failed fetch page", tc.want, got)
		storekit.Same(t, "failed fetch page continuation", tc.more, more)
	}
	for _, tc := range []struct{ limit, offset int }{{0, 0}, {-1, 0}, {1, -1}} {
		_, _, err := ob.FailedFetchPage(ctx, "repo:b", tc.limit, tc.offset)
		storekit.WantErr(t, err, kernel.ErrInvalid)
	}

	storekit.Must(t, ob.ClearFailedFetch(ctx, "repo:b", f.SHA256))
	storekit.WantErr(t, ob.ClearFailedFetch(ctx, "repo:b", f.SHA256), kernel.ErrNotFound)
	storekit.WantErr(t, ob.RetryFailedFetch(ctx, "repo:b", f.SHA256, "too late"), kernel.ErrNotFound)
	storekit.WantErr(t, ob.ResetFailedFetch(ctx, "repo:b", f.SHA256), kernel.ErrNotFound)
	storekit.Same(t, "FailedFetches after clear", []outbox.FailedBlobFetch{b2},
		storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, "repo:b")))
	storekit.WantErr(t, ob.ClearFailedFetches(ctx, ""), kernel.ErrInvalid)
	rollback := errFailedStreamRollback
	err := s.Tx(ctx, func(ctx context.Context) error {
		if err := ob.ClearFailedFetches(ctx, "repo:b"); err != nil {
			return fmt.Errorf("clear failed stream: %w", err)
		}
		return rollback
	})
	storekit.WantErr(t, err, rollback)
	storekit.Same(t, "bulk clear rollback", []outbox.FailedBlobFetch{b2}, storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, "repo:b")))
	storekit.Must(t, ob.ClearFailedFetches(ctx, "repo:b"))
	storekit.Must(t, ob.ClearFailedFetches(ctx, "repo:b"))
	storekit.Same(t, "bulk clear preserves other stream", []outbox.FailedBlobFetch{a}, storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, "")))
	//nolint:wrapcheck // each case checks only that the call fails
	failsCancelled(t, map[string]func(context.Context) error{
		"RecordFailedFetch":  func(ctx context.Context) error { _, err := ob.RecordFailedFetch(ctx, a); return err },
		"FailedFetches":      func(ctx context.Context) error { _, err := ob.FailedFetches(ctx, ""); return err },
		"FailedFetchPage":    func(ctx context.Context) error { _, _, err := ob.FailedFetchPage(ctx, "", 1, 0); return err },
		"ClearFailedFetch":   func(ctx context.Context) error { return ob.ClearFailedFetch(ctx, a.Stream, a.SHA256) },
		"RetryFailedFetch":   func(ctx context.Context) error { return ob.RetryFailedFetch(ctx, a.Stream, a.SHA256, "retry") },
		"ClearFailedFetches": func(ctx context.Context) error { return ob.ClearFailedFetches(ctx, a.Stream) },
		"ResetFailedFetch":   func(ctx context.Context) error { return ob.ResetFailedFetch(ctx, a.Stream, a.SHA256) },
	})
}

// testStoredErrorTexts: each operation that records why an exchange with a
// peer failed stores a text every backend can keep (#2898).
func testStoredErrorTexts(t *testing.T, s Store) {
	ctx := context.Background()
	ob := s.Outbox()
	peer, stream, sha256 := peerID(1), "repo:a", fmt.Sprintf("%064x", 1)
	want := func(what, got string) {
		t.Helper()
		storekit.Same(t, what, storekit.StoredErrorText, got)
	}
	cursor := func() string {
		return storekit.Get[outbox.PeerCursor](t)(ob.Cursor(ctx, peer, stream)).LastError
	}
	storekit.Must(t, ob.FailCursor(ctx, peer, stream, 0, storekit.ErrorText))
	want("FailCursor", cursor())
	storekit.Must(t, ob.FailCursor(ctx, peer, stream, 0, "connection refused"))
	storekit.Same(t, "FailCursor with a plain text", "connection refused", cursor())
	storekit.Get[bool](t)(ob.MarkCursorDiverged(ctx, peer, stream, storekit.At(1), storekit.ErrorText,
		outbox.StreamPosition{StreamID: "stream", Seq: 1}))
	want("MarkCursorDiverged", cursor())
	storekit.Must(t, ob.MarkAppliedDiverged(ctx, peer, stream, storekit.At(1), storekit.ErrorText))
	want("MarkAppliedDiverged", storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, peer, stream)).DivergedMessage)

	failed := func() string {
		t.Helper()
		rows := storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, stream))
		if len(rows) != 1 {
			t.Fatalf("%d failed fetches, want 1", len(rows))
		}
		return rows[0].LastError
	}
	f := outbox.FailedBlobFetch{
		Stream: stream, SHA256: sha256, RepoKey: "a", FirstFailed: storekit.At(1), LastError: storekit.ErrorText,
	}
	want("the first RecordFailedFetch", storekit.Get[outbox.FailedBlobFetch](t)(ob.RecordFailedFetch(ctx, f)).LastError)
	want("the record of it", failed())
	plain := f
	plain.LastError = "timeout"
	storekit.Get[outbox.FailedBlobFetch](t)(ob.RecordFailedFetch(ctx, plain))
	storekit.Same(t, "RecordFailedFetch with a plain text", "timeout", failed())
	storekit.Get[outbox.FailedBlobFetch](t)(ob.RecordFailedFetch(ctx, f))
	want("a repeated RecordFailedFetch", failed())
	storekit.Must(t, ob.ResetFailedFetch(ctx, stream, sha256))
	storekit.Must(t, ob.RetryFailedFetch(ctx, stream, sha256, storekit.ErrorText))
	want("RetryFailedFetch", failed())
}

// RunFailedFetches exercises failed-fetch persistence and paging on a backend.
func RunFailedFetches(t *testing.T, s Store) {
	t.Helper()
	testFailedFetches(t, s)
}

var errFailedStreamRollback = errors.New("reset rolled back")

func testCursorWritesAreFieldWise(t *testing.T, s Store) {
	ctx := t.Context()
	ob := s.Outbox()
	peer, stream := peerID(1), repoStream("history")
	at := storekit.At(7).Truncate(time.Microsecond)
	curs := func() outbox.PeerCursor { return storekit.Get[outbox.PeerCursor](t)(ob.Cursor(ctx, peer, stream)) }
	storekit.Must(t, ob.RaiseCursorSent(ctx, peer, stream, 9))
	if c := curs(); !c.LastSent.IsZero() || c.AckedSeq != 0 || c.SentSeq != 9 {
		t.Fatalf("sent without acknowledgement: %+v", c)
	}
	storekit.Must(t, ob.MoveCursor(ctx, peer, stream, 5, at))
	storekit.Must(t, ob.FailCursor(ctx, peer, stream, 4, "stale"))
	storekit.Must(t, ob.RaiseCursorSent(ctx, peer, stream, 3))
	if c := curs(); c.LastError != "" || c.AckedSeq != 5 || c.SentSeq != 9 || !c.LastSent.Equal(at) {
		t.Fatalf("old write: %+v", c)
	}
	storekit.Must(t, ob.MoveCursor(ctx, peer, stream, 3, at))
	storekit.Must(t, ob.RequestCursorReset(ctx, peer, stream, at, true))
	storekit.Must(t, ob.RaiseCursor(ctx, peer, stream, 2, 7, at))
	if c := curs(); !c.ResetRequestedAt.IsZero() || c.ResetForced || c.AckedSeq != 3 || c.SentSeq != 9 {
		t.Fatalf("healthy pull: %+v", c)
	}
	checkpoint := outbox.StreamPosition{StreamID: "stream", Seq: 2, ID: "entry", Receipt: "receipt"}
	if !storekit.Get[bool](t)(ob.MarkCursorDiverged(ctx, peer, stream, at, "diverged", checkpoint)) ||
		storekit.Get[bool](t)(ob.MarkCursorDiverged(ctx, peer, stream, at, "again", checkpoint)) {
		t.Fatal("expected just one detection")
	}
	storekit.Must(t, ob.RequestCursorReset(ctx, peer, stream, at, true))
	storekit.Must(t, ob.BindSnapshotReceipt(ctx, peer, stream, checkpoint))
	before := curs()
	if !before.ResetForced {
		t.Fatal("operator force mode was lost")
	}
	storekit.Must(t, ob.FailCursor(ctx, peer, stream, 10, "failed"))
	storekit.Must(t, ob.MoveCursor(ctx, peer, stream, 0, at))
	storekit.Must(t, ob.RaiseCursor(ctx, peer, stream, 20, 20, at))
	storekit.Must(t, ob.DeleteCursors(ctx, peer))
	storekit.Must(t, ob.DeleteCursor(ctx, peer, stream))
	storekit.Same(t, "diverged cursor after stale writes and removal", before, curs())
	storekit.Must(t, ob.ConfirmDivergenceNotice(ctx, peer, stream, storekit.At(6)))
	if !curs().NoticePending {
		t.Fatal("stale confirmation cleared notice")
	}
	storekit.Must(t, ob.ConfirmDivergenceNotice(ctx, peer, stream, at))
	if curs().NoticePending {
		t.Fatal("confirmed notice remains pending")
	}
	wrong := checkpoint
	wrong.ID = "another entry"
	if storekit.Get[bool](t)(ob.AcknowledgeSnapshot(ctx, peer, stream, wrong, at)) {
		t.Fatal("receipt accepted for another checkpoint")
	}
	if storekit.Get[bool](t)(ob.AcknowledgeSnapshot(ctx, peer+"other", stream, checkpoint, at)) {
		t.Fatal("receipt accepted for another peer")
	}
	if !storekit.Get[bool](t)(ob.AcknowledgeSnapshot(ctx, peer, stream, checkpoint, at)) || storekit.Get[bool](t)(ob.AcknowledgeSnapshot(ctx, peer, stream, checkpoint, at)) {
		t.Fatal("receipt was not consumed exactly once")
	}
	if c := curs(); !c.DivergedAt.IsZero() || !c.ResetRequestedAt.IsZero() || c.ResetForced || c.AckedSeq != 2 || c.SentSeq != 9 || c.LastError != "" {
		t.Fatalf("receipt acknowledgement: %+v", c)
	}
	m := outbox.AppliedMarker{Origin: peer, Stream: stream, StreamID: "old", LastID: "one", LastSeq: 1}
	storekit.Must(t, ob.SetApplied(ctx, m))
	storekit.Must(t, ob.MarkAppliedDiverged(ctx, peer, stream, at, "diverged"))
	m.LastSeq, m.LastID = 2, "two"
	storekit.Must(t, ob.SetApplied(ctx, m))
	got := storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, peer, stream))
	if got.LastSeq != 2 || got.DivergedMessage != "diverged" || !got.DivergedAt.Equal(at) {
		t.Fatalf("matching entry cleared divergence: %+v", got)
	}
	storekit.Must(t, ob.ClearAppliedDiverged(ctx, peer, stream))
	storekit.Same(t, "cleared marker", m, storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, peer, stream)))
}
